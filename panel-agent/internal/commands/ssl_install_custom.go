// ssl.install_custom — write an operator-supplied cert + key under
// /etc/letsencrypt/live/<domain>/ so nginx's existing vhost template
// (which reads fullchain.pem + privkey.pem from that path) serves the
// custom cert without any vhost rewrite. Used by the M35 migration
// importer to land apache_tls/<dom>/ pieces from a cpmove tarball.
//
// Skipping certbot/acme.sh entirely is intentional: a custom cert may
// be from a private CA, a paid SAN cert, or a self-signed dev cert
// the operator wants preserved verbatim. The reconciler's auto-LE
// path still applies once the cert expires — nothing else changes.

package commands

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// sslLERoot is the certbot config dir. A var (not const) so tests can point the
// lineage-cleanup arms of removeDomainCertArtifacts / ssl.mail.delete at a temp
// dir — mirrors baseSelfSignDir.
var sslLERoot = "/etc/letsencrypt"

type sslInstallCustomParams struct {
	Domain  string `json:"domain"`
	CertPEM string `json:"cert_pem"` // X509 cert + optional intermediates (concatenated PEM blocks)
	KeyPEM  string `json:"key_pem"`  // RSA / EC private key (PKCS#1 / PKCS#8)
}

type sslInstallCustomResponse struct {
	CertPath string `json:"cert_path"`
	KeyPath  string `json:"key_path"`
}

var sslInstallDomainRegex = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{1,253}$`)

func sslInstallCustomHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p sslInstallCustomParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code: agentwire.CodeInvalidArgument, Message: "parse params: " + err.Error(),
		}
	}
	if !sslInstallDomainRegex.MatchString(p.Domain) {
		return nil, &agentwire.AgentError{
			Code: agentwire.CodeInvalidArgument, Message: "invalid domain: " + p.Domain,
		}
	}
	if reason := perDomainLineageRefusal(sslLERoot, p.Domain); reason != "" {
		return nil, lineageRefusedError(p.Domain, reason)
	}
	if strings.TrimSpace(p.CertPEM) == "" || strings.TrimSpace(p.KeyPEM) == "" {
		return nil, &agentwire.AgentError{
			Code: agentwire.CodeInvalidArgument, Message: "cert_pem + key_pem required",
		}
	}
	// Validate cert + key parse + match.
	leaf, err := parseLeafCert(p.CertPEM)
	if err != nil {
		return nil, &agentwire.AgentError{
			Code: agentwire.CodeInvalidArgument, Message: "cert_pem: " + err.Error(),
		}
	}
	if err := validateKeyMatchesCert(p.KeyPEM, leaf); err != nil {
		return nil, &agentwire.AgentError{
			Code: agentwire.CodeInvalidArgument, Message: err.Error(),
		}
	}

	liveDir := filepath.Join(sslLERoot, "live", p.Domain)
	certPath := filepath.Join(liveDir, "fullchain.pem")
	keyPath := filepath.Join(liveDir, "privkey.pem")

	// The write, the config test and a possible restore are one critical
	// section: another handler's `nginx -t` must never see the new files
	// half-installed, and nobody may test between our write and our restore.
	nginxOpMu.Lock()
	defer nginxOpMu.Unlock()

	// Keep what is serving now (reads follow symlinks, so a certbot lineage is
	// captured too) BEFORE the lineage is moved aside below.
	prevCert, prevCertErr := os.ReadFile(certPath)
	prevKey, prevKeyErr := os.ReadFile(keyPath)

	// Switching a domain to a custom cert must take any certbot-managed
	// lineage out of certbot's sight. Writing regular fullchain.pem/privkey.pem
	// over the LE symlinks while leaving /etc/letsencrypt/renewal/<domain>.conf
	// in place makes `certbot renew` load the lineage, hit the now-non-symlink
	// file, and abort the ENTIRE run with "expected ... cert.pem to be a
	// symlink" — so every domain on the box stops auto-renewing (GH #738).
	// The lineage is MOVED aside, not deleted: if nginx rejects the upload it
	// is moved back as it was, so a rejected upload never costs the domain its
	// renewals. Runs only after cert/key validation above.
	lineage, err := moveLineageAside(ctx, sslLERoot, p.Domain)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: "set certbot lineage aside: " + err.Error()}
	}

	// Without a lineage the previous pair lives only in memory; keep a record
	// on disk so a crash after the write below can still be settled at start.
	var recDir string
	if lineage == nil {
		recDir, err = writeNoLineageRecord(sslLERoot, p.Domain, prevCert, prevCertErr == nil, prevKey, prevKeyErr == nil)
		if err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: "record previous certificate: " + err.Error()}
		}
	}
	dropRecord := func() {
		if recDir != "" {
			_ = os.RemoveAll(recDir)
		}
	}

	if err := os.MkdirAll(liveDir, 0o755); err != nil {
		lineage.rollback()
		dropRecord()
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: "mkdir live: " + err.Error()}
	}

	// restore puts the box back as it was. With a moved-aside lineage that is
	// the exact renames in reverse (symlinks stay symlinks); otherwise the
	// previous regular files are written back, or the new ones removed when
	// there were none.
	restore := func() {
		if lineage != nil {
			_ = os.RemoveAll(liveDir)
			lineage.rollback()
			return
		}
		var e1, e2 error
		if prevCertErr == nil {
			e1 = writeAtomic(certPath, prevCert, 0o644)
		} else {
			e1 = removeIfExists(certPath)
		}
		if prevKeyErr == nil {
			e2 = writeAtomic(keyPath, prevKey, 0o600)
		} else {
			e2 = removeIfExists(keyPath)
		}
		// The record stays when the old files did not come back: the next
		// start settles it.
		if e1 == nil && e2 == nil {
			dropRecord()
		}
	}

	// Atomic write: temp + rename.
	if err := writeAtomic(certPath, []byte(strings.TrimSpace(p.CertPEM)+"\n"), 0o644); err != nil {
		restore()
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: "write cert: " + err.Error()}
	}
	if err := writeAtomic(keyPath, []byte(strings.TrimSpace(p.KeyPEM)+"\n"), 0o600); err != nil {
		restore()
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: "write key: " + err.Error()}
	}

	// nginx loads every vhost's cert, so a rejected pair breaks the whole
	// config, not just this domain. Test, and on failure put the old files back.
	testCmd := execCommandContext(ctx, "nginx", "-t")
	var testOut bytes.Buffer
	testCmd.Stdout = &testOut
	testCmd.Stderr = &testOut
	if err := testCmd.Run(); err != nil {
		restore()
		// Confirm the restore brought nginx back to its earlier state.
		if execCommandContext(ctx, "nginx", "-t").Run() != nil {
			logNginxTestFailure("ssl.install_custom.restore", "nginx -t still fails after restoring the previous certificate files")
		}
		logNginxTestFailure("ssl.install_custom", testOut.String())
		msg := "nginx rejected the certificate, previous files kept"
		if own := ownNginxLines(testOut.String(), liveDir); own != "" {
			msg += ": " + own
		}
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: msg}
	}
	// A reload that fails is treated like a rejected upload: put the old state
	// back. Only a pair nginx both accepted and reloaded drops the old lineage
	// for good (what `certbot delete` did).
	if err := execCommandContext(ctx, "nginx", "-s", "reload").Run(); err != nil {
		restore()
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "nginx reload failed, previous files kept: " + err.Error()}
	}
	lineage.discard()
	dropRecord()

	return sslInstallCustomResponse{CertPath: certPath, KeyPath: keyPath}, nil
}

// lineageBackup holds a certbot lineage moved out of the way. nil means the
// domain had no lineage; every method is a no-op on nil.
type lineageBackup struct {
	dir   string
	moves [][2]string // {original, moved-to}, in the order they were moved
}

// lineagePaths lists a domain's lineage paths under root, paired with their
// fixed names inside the aside dir.
func lineagePaths(root, domain string) [][2]string {
	return [][2]string{
		{filepath.Join(root, "live", domain), "live"},
		{filepath.Join(root, "archive", domain), "archive"},
		{filepath.Join(root, "renewal", domain+".conf"), "renewal.conf"},
	}
}

// asideDir is the per-domain aside directory, inside root so every rename
// stays on one filesystem. certbot only reads renewal/*.conf, so a
// `.jabali-custom-*` dir at the root is not seen by `certbot renew`. The name
// is fixed per domain so a crashed run's leftover can be found again.
func asideDir(root, domain string) string {
	return filepath.Join(root, ".jabali-custom-"+domain)
}

// moveLineageAside renames root/live/<domain>, root/archive/<domain> and
// root/renewal/<domain>.conf (whichever exist) into a fresh 0700 aside dir, so
// symlinks keep their targets. Returns nil when there is no renewal conf (the
// domain was never certbot-managed). A leftover aside dir from a crashed run is
// settled first (recoverLeftoverLineage). Caller holds nginxOpMu.
func moveLineageAside(ctx context.Context, root, domain string) (*lineageBackup, error) {
	if err := recoverLeftoverLineage(ctx, root, domain); err != nil {
		return nil, err
	}
	renewalConf := filepath.Join(root, "renewal", domain+".conf")
	if _, err := os.Stat(renewalConf); err != nil {
		return nil, nil
	}
	dir := asideDir(root, domain)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	b := &lineageBackup{dir: dir}
	for _, p := range lineagePaths(root, domain) {
		if _, err := os.Lstat(p[0]); err != nil {
			continue
		}
		dst := filepath.Join(dir, p[1])
		if err := os.Rename(p[0], dst); err != nil {
			b.rollback()
			return nil, fmt.Errorf("move %s aside: %w", p[0], err)
		}
		b.moves = append(b.moves, [2]string{p[0], dst})
	}
	return b, nil
}

// noLineageMarker names the file that marks an aside dir as the no-lineage
// form: no certbot paths inside, only prev-fullchain.pem / prev-privkey.pem
// (each present only when that file existed before the install). It is written
// last, so its presence means the record is complete.
const noLineageMarker = "no-lineage"

// writeNoLineageRecord creates the aside dir (0700; an existing one is an
// error) and records the pair that is serving now. On any failure the dir is
// removed and nothing live has been touched. Caller holds nginxOpMu.
func writeNoLineageRecord(root, domain string, cert []byte, haveCert bool, key []byte, haveKey bool) (string, error) {
	dir := asideDir(root, domain)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	fail := func(err error) (string, error) {
		_ = os.RemoveAll(dir)
		return "", err
	}
	if haveCert {
		if err := writeAtomic(filepath.Join(dir, "prev-fullchain.pem"), cert, 0o600); err != nil {
			return fail(err)
		}
	}
	if haveKey {
		if err := writeAtomic(filepath.Join(dir, "prev-privkey.pem"), key, 0o600); err != nil {
			return fail(err)
		}
	}
	if err := writeAtomic(filepath.Join(dir, noLineageMarker), nil, 0o600); err != nil {
		return fail(err)
	}
	return dir, nil
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// recoverLeftoverLineage settles an aside dir left by a crashed install. A
// finished install always removes its aside dir, so a leftover means the run
// died part-way. The current live/<domain> is kept only if both files are
// regular files (not links), the pair passes tls's key-pair check AND
// `nginx -t`; a pair written but not yet tested must never win by being newer.
// Otherwise a lineage-form aside dir is put back by rename, never deleted, and
// a no-lineage one gets its recorded files written back (or the live files
// removed when there was none). The leftover is deleted only after that.
func recoverLeftoverLineage(ctx context.Context, root, domain string) error {
	dir := asideDir(root, domain)
	di, err := os.Lstat(dir)
	if err != nil {
		return nil
	}
	if !di.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	live := filepath.Join(root, "live", domain)
	cert, key := filepath.Join(live, "fullchain.pem"), filepath.Join(live, "privkey.pem")
	if regularFile(cert) && regularFile(key) {
		if _, err := tls.LoadX509KeyPair(cert, key); err == nil &&
			execCommandContext(ctx, "nginx", "-t").Run() == nil {
			return os.RemoveAll(dir)
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, noLineageMarker)); err == nil {
		for _, f := range []struct {
			live, prev string
			mode       os.FileMode
		}{
			{cert, filepath.Join(dir, "prev-fullchain.pem"), 0o644},
			{key, filepath.Join(dir, "prev-privkey.pem"), 0o600},
		} {
			b, err := os.ReadFile(f.prev)
			switch {
			case err == nil:
				if err := os.MkdirAll(live, 0o755); err != nil {
					return fmt.Errorf("restore %s: %w", f.live, err)
				}
				if err := writeAtomic(f.live, b, f.mode); err != nil {
					return fmt.Errorf("restore %s: %w", f.live, err)
				}
			case os.IsNotExist(err):
				if err := removeIfExists(f.live); err != nil {
					return fmt.Errorf("remove %s: %w", f.live, err)
				}
			default:
				return fmt.Errorf("read %s: %w", f.prev, err)
			}
		}
		return os.RemoveAll(dir)
	}
	if _, err := os.Lstat(filepath.Join(dir, "live")); err == nil {
		if err := os.RemoveAll(live); err != nil {
			return fmt.Errorf("clear half-written %s: %w", live, err)
		}
	}
	for _, p := range lineagePaths(root, domain) {
		src := filepath.Join(dir, p[1])
		if _, err := os.Lstat(src); err != nil {
			continue
		}
		if _, err := os.Lstat(p[0]); err == nil {
			continue // newer state at that path stays
		}
		if err := os.Rename(src, p[0]); err != nil {
			return fmt.Errorf("restore %s: %w", p[0], err)
		}
	}
	return os.RemoveAll(dir)
}

func regularFile(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular()
}

// RecoverCustomCertInstalls settles the aside dirs that custom-certificate
// installs left when the agent died mid-install, at start instead of at that
// domain's next install. One ReadDir of the LE root; names that do not pass the
// domain check and anything that is not a real directory are left alone.
// Best-effort: errors are logged, never fatal. It does not reload nginx; the
// next reload picks up whatever state the recovery leaves.
func RecoverCustomCertInstalls(ctx context.Context, log *slog.Logger) {
	nginxOpMu.Lock()
	defer nginxOpMu.Unlock()
	entries, err := os.ReadDir(sslLERoot)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Warn("custom cert recovery: list root", "err", err)
		}
		return
	}
	const prefix = ".jabali-custom-"
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		domain := strings.TrimPrefix(name, prefix)
		if !sslInstallDomainRegex.MatchString(domain) {
			log.Warn("custom cert recovery: skipping entry with an invalid name", "name", name)
			continue
		}
		if fi, err := os.Lstat(filepath.Join(sslLERoot, name)); err != nil || !fi.IsDir() {
			log.Warn("custom cert recovery: skipping entry that is not a directory", "domain", domain)
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		err := recoverLeftoverLineage(cctx, sslLERoot, domain)
		cancel()
		if err != nil {
			log.Error("custom cert recovery failed", "domain", domain, "err", err)
			continue
		}
		log.Info("settled an interrupted custom certificate install", "domain", domain)
	}
}

// rollback moves everything back exactly where it was and drops the aside dir.
func (b *lineageBackup) rollback() {
	if b == nil {
		return
	}
	for i := len(b.moves) - 1; i >= 0; i-- {
		_ = os.Rename(b.moves[i][1], b.moves[i][0])
	}
	_ = os.Remove(b.dir)
}

// discard deletes the moved-aside lineage for good.
func (b *lineageBackup) discard() {
	if b == nil {
		return
	}
	_ = os.RemoveAll(b.dir)
}

// cleanupCertbotLineage de-tracks any certbot-managed lineage named `domain`
// under `root` before a custom cert is dropped into root/live/<domain>/. See
// GH #738: an orphaned root/renewal/<domain>.conf pointing at
// non-symlink live files makes `certbot renew` abort box-wide. `certbot delete`
// removes the live symlinks, archive, and renewal conf as a unit; if certbot is
// absent — or the lineage is already half-broken and `certbot delete` itself
// fails (exactly the #738 state) — we remove the renewal conf directly so the
// renew run stops choking on it. No-op when the domain was never certbot-managed.
func cleanupCertbotLineage(ctx context.Context, root, domain string) {
	renewalConf := filepath.Join(root, "renewal", domain+".conf")
	if _, err := os.Stat(renewalConf); err != nil {
		return // no certbot-managed lineage for this name — nothing to clean
	}
	if certbot, err := exec.LookPath("certbot"); err == nil {
		cmd := execCommandContext(ctx, certbot, "delete",
			"--cert-name", domain, "--config-dir", root, "--non-interactive")
		if cmd.Run() == nil {
			return
		}
		// fall through: remove the conf directly as a floor.
	}
	_ = os.Remove(renewalConf)
}

func parseLeafCert(blob string) (*x509.Certificate, error) {
	rest := []byte(blob)
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			return nil, fmt.Errorf("no CERTIFICATE PEM block found")
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse certificate: %w", err)
		}
		return cert, nil
	}
}

// ownNginxLines keeps only the lines of nginx's error text that mention this
// domain's own live directory, trimmed and capped. The full output can name
// other tenants' vhosts, so it goes to the server log only (logNginxTestFailure).
func ownNginxLines(out, liveDir string) string {
	var keep []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" && strings.Contains(l, liveDir) {
			keep = append(keep, l)
		}
		if len(keep) == 3 {
			break
		}
	}
	msg := strings.Join(keep, "\n")
	if len(msg) > 400 {
		msg = msg[:400]
	}
	return msg
}

// validateKeyMatchesCert ensures the supplied key actually pairs with the leaf
// cert for every key type (RSA, ECDSA, Ed25519), so we never write a cert with
// an unrelated key. Only the PEM types the installer has always accepted are
// allowed; the match itself is crypto/tls's own pair check.
func validateKeyMatchesCert(keyPEM string, leaf *x509.Certificate) error {
	block, _ := pem.Decode([]byte(keyPEM))
	if block == nil {
		return fmt.Errorf("key_pem: no PEM block")
	}
	var err error
	switch block.Type {
	case "RSA PRIVATE KEY":
		_, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "EC PRIVATE KEY":
		_, err = x509.ParseECPrivateKey(block.Bytes)
	case "PRIVATE KEY":
		_, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	default:
		return fmt.Errorf("key_pem: unsupported PEM type %q", block.Type)
	}
	if err != nil {
		return fmt.Errorf("key_pem: parse %s: %w", block.Type, err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Raw})
	if _, err := tls.X509KeyPair(certPEM, []byte(keyPEM)); err != nil {
		return fmt.Errorf("key does not match the certificate (%s)", strings.TrimPrefix(err.Error(), "tls: "))
	}
	return nil
}

// writeAtomic writes data to path via a temp file in the SAME directory, so the
// rename is always intra-filesystem. Staging in /tmp instead is the EXDEV trap:
// rename(2) cannot cross devices, and /tmp is a separate tmpfs on any hardened
// host (JAB-222).
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	// WriteFile only applies mode when it CREATES the file. A leftover .tmp
	// from an interrupted run would keep its old, possibly looser permissions —
	// and some callers write secrets (bouncer conf carries a captcha secret
	// key), so set the mode explicitly rather than inheriting whatever is there.
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func init() {
	Default.Register("ssl.install_custom", sslInstallCustomHandler)
}
