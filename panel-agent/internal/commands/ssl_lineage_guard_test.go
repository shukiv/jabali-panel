package commands

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-agent/internal/certbot"
)

// guardEnv points every lineage path at temp dirs. Every command the code
// under test starts is recorded and replaced by a no-op, so nothing real runs.
type guardEnv struct {
	root     string
	nginxDir string
	cmds     []string
}

func newGuardEnv(t *testing.T, withCertbot bool) *guardEnv {
	t.Helper()
	e := &guardEnv{root: t.TempDir(), nginxDir: t.TempDir()}
	bin := t.TempDir()
	if withCertbot { // present on PATH, so the cleanup helper takes the certbot arm
		if err := os.WriteFile(filepath.Join(bin, "certbot"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	prevExec := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		e.cmds = append(e.cmds, name+" "+strings.Join(args, " "))
		return exec.CommandContext(ctx, "/bin/true")
	}
	t.Cleanup(func() { execCommandContext = prevExec })

	record := filepath.Join(e.root, "panel-mail.lineage")
	prevRoot, prevRec, prevDirs, prevHost, prevSS := sslLERoot, mailServedLineageFile, lineageDeleteNginxDirs, lineageDeleteHostname, baseSelfSignDir
	sslLERoot, mailServedLineageFile, lineageDeleteNginxDirs = e.root, record, []string{e.nginxDir}
	lineageDeleteHostname = func() string { return "panel.example.com" }
	baseSelfSignDir = t.TempDir()
	t.Cleanup(func() {
		sslLERoot, mailServedLineageFile, lineageDeleteNginxDirs, lineageDeleteHostname, baseSelfSignDir = prevRoot, prevRec, prevDirs, prevHost, prevSS
	})
	return e
}

func (e *guardEnv) certbotCalls() string {
	var out []string
	for _, c := range e.cmds {
		if strings.Contains(c, "certbot") {
			out = append(out, c)
		}
	}
	return strings.Join(out, "; ")
}

// plant creates a lineage the way certbot lays it out: live cert with the given
// SANs, an archive file and a renewal conf. It returns every file it wrote.
func (e *guardEnv) plant(t *testing.T, name string, sans ...string) map[string][]byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(7),
		Subject:      pkix.Name{CommonName: sans[0]},
		DNSNames:     sans,
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	files := map[string][]byte{
		"live/" + name + "/cert.pem":      certPEM,
		"live/" + name + "/fullchain.pem": certPEM,
		"archive/" + name + "/cert1.pem":  certPEM,
		"renewal/" + name + ".conf":       []byte("cert = x\n"),
	}
	snapshot := map[string][]byte{}
	for rel, data := range files {
		p := filepath.Join(e.root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		snapshot[p] = data
	}
	return snapshot
}

func assertUntouched(t *testing.T, snapshot map[string][]byte) {
	t.Helper()
	for p, want := range snapshot {
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("%s must still exist: %v", p, err)
		}
		if string(got) != string(want) {
			t.Fatalf("%s changed", p)
		}
	}
}

func assertRefused(t *testing.T, err error) {
	t.Helper()
	var aerr *agentwire.AgentError
	if !errors.As(err, &aerr) || aerr.Code != agentwire.CodeFailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v", err)
	}
	if strings.Contains(aerr.Message, WebrootNotReadyMarker) {
		t.Fatalf("refused for the wrong reason: %v", err)
	}
}

const wildName = "wildcard.x.test"

func TestGuard_DomainDeleteLeavesSharedLineage(t *testing.T) {
	e := newGuardEnv(t, true)
	snap := e.plant(t, wildName, "x.test", "*.x.test")

	removeDomainCertArtifacts(context.Background(), wildName)

	assertUntouched(t, snap)
	if calls := e.certbotCalls(); calls != "" {
		t.Fatalf("certbot must not run, got %q", calls)
	}
}

func TestGuard_DomainDeleteLeavesPanelLineages(t *testing.T) {
	e := newGuardEnv(t, true)
	snapHost := e.plant(t, "panel.example.com", "panel.example.com")
	snapMailHost := e.plant(t, "mail.panel.example.com", "mail.panel.example.com")
	snapRec := e.plant(t, "mail.d.test", "mail.d.test")
	if err := os.WriteFile(mailServedLineageFile, []byte("mail.d.test\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	removeDomainCertArtifacts(context.Background(), "panel.example.com")
	removeDomainCertArtifacts(context.Background(), "d.test") // mail.d.test is the recorded lineage

	assertUntouched(t, snapHost)
	assertUntouched(t, snapMailHost)
	assertUntouched(t, snapRec)
	if calls := e.certbotCalls(); calls != "" {
		t.Fatalf("certbot must not run, got %q", calls)
	}
}

func TestGuard_DomainDeleteStillRemovesOrdinaryLineage(t *testing.T) {
	e := newGuardEnv(t, false) // no certbot: the renewal-conf floor runs
	snap := e.plant(t, "d.test", "d.test", "www.d.test")
	mail := e.plant(t, "mail.d.test", "mail.d.test")

	removeDomainCertArtifacts(context.Background(), "d.test")

	for p := range snap {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s should be removed, stat err = %v", p, err)
		}
	}
	for p := range mail {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s should be removed, stat err = %v", p, err)
		}
	}
}

// A certbot lineage whose certificate cannot be read is refused: nobody can
// tell whether it is shared. Every lineage file stays.
func TestGuard_UnparsableCertIsRefused(t *testing.T) {
	e := newGuardEnv(t, false)
	snap := e.plant(t, "broken.test", "broken.test")
	for p := range snap {
		if strings.HasSuffix(p, "/cert.pem") {
			snap[p] = []byte("not a cert")
			if err := os.WriteFile(p, snap[p], 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := perDomainLineageRefusal(e.root, "broken.test"); got != "certificate could not be read" {
		t.Fatalf("reason = %q", got)
	}
	removeDomainCertArtifacts(context.Background(), "broken.test")
	assertUntouched(t, snap)
	_, certPEM, keyPEM := genPair(t, kindEC, "broken.test")
	_, err := sslInstallCustomHandler(context.Background(), mustJSON(t, sslInstallCustomParams{
		Domain: "broken.test", CertPEM: certPEM, KeyPEM: keyPEM,
	}))
	assertRefused(t, err)
	assertUntouched(t, snap)
}

func TestGuard_UnreadableCertFileIsRefused(t *testing.T) {
	e := newGuardEnv(t, false)
	e.plant(t, "dir.test", "dir.test")
	cert := filepath.Join(e.root, "live", "dir.test", "cert.pem")
	if err := os.Remove(cert); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cert, 0o755); err != nil { // exists, but ReadFile fails
		t.Fatal(err)
	}
	if got := perDomainLineageRefusal(e.root, "dir.test"); got != "certificate could not be read" {
		t.Fatalf("reason = %q", got)
	}
	removeDomainCertArtifacts(context.Background(), "dir.test")
	if _, err := os.Stat(filepath.Join(e.root, "renewal", "dir.test.conf")); err != nil {
		t.Fatalf("renewal conf must stay: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.root, "archive", "dir.test", "cert1.pem")); err != nil {
		t.Fatalf("archive must stay: %v", err)
	}
}

// A delete that stopped half way (live files gone, conf left) must be able to
// finish on a retry.
func TestGuard_NoLiveFilesIsCleanable(t *testing.T) {
	e := newGuardEnv(t, false)
	e.plant(t, "half.test", "half.test")
	if err := os.RemoveAll(filepath.Join(e.root, "live", "half.test")); err != nil {
		t.Fatal(err)
	}
	if got := perDomainLineageRefusal(e.root, "half.test"); got != "" {
		t.Fatalf("must not be refused, got %q", got)
	}
	removeDomainCertArtifacts(context.Background(), "half.test")
	if _, err := os.Stat(filepath.Join(e.root, "renewal", "half.test.conf")); !os.IsNotExist(err) {
		t.Fatalf("renewal conf should be removed, stat err = %v", err)
	}
}

func TestGuard_InstallCustomRefusesSharedLineage(t *testing.T) {
	e := newGuardEnv(t, false)
	snap := e.plant(t, wildName, "x.test", "*.x.test")
	_, certPEM, keyPEM := genPair(t, kindEC, wildName)

	_, err := sslInstallCustomHandler(context.Background(), mustJSON(t, sslInstallCustomParams{
		Domain: wildName, CertPEM: certPEM, KeyPEM: keyPEM,
	}))

	assertRefused(t, err)
	assertUntouched(t, snap)
}

func TestGuard_IssueRefusesSharedLineage(t *testing.T) {
	e := newGuardEnv(t, false)
	e.plant(t, wildName, "x.test", "*.x.test")
	called := false
	prev := issueHTTP01
	issueHTTP01 = func(string, string, string, bool, []string) (*certbot.Result, error) {
		called = true
		return nil, errors.New("must not run")
	}
	t.Cleanup(func() { issueHTTP01 = prev })

	_, err := sslIssueHandler(context.Background(), mustJSON(t, sslIssueParams{
		Domain: wildName, Webroot: "/var/www/none", Email: "admin@example.com",
	}))

	assertRefused(t, err)
	if called {
		t.Fatal("certbot must not run")
	}
}

func TestGuard_IssueDNS01(t *testing.T) {
	e := newGuardEnv(t, false)
	e.plant(t, wildName, "x.test", "*.x.test")
	var got [][]string
	prev := issueDNS01
	issueDNS01 = func(_ string, sans []string, _ string, _ bool, _, _ string) (*certbot.Result, error) {
		got = append(got, sans)
		return &certbot.Result{Skipped: true, IssuedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}, nil
	}
	t.Cleanup(func() { issueDNS01 = prev })

	call := func(sans ...string) error {
		_, err := sslIssueDNS01Handler(context.Background(), mustJSON(t, sslIssueDNS01Params{
			CertName: wildName, SANs: sans, Email: "admin@example.com",
		}))
		return err
	}
	assertRefused(t, call(wildName))
	if len(got) != 0 {
		t.Fatal("certbot must not run for a per-domain request")
	}
	// A shared certificate's own issue sends its wildcard and keeps working.
	if err := call("x.test", "*.x.test"); err != nil {
		t.Fatalf("shared request refused: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("shared request should reach certbot, calls = %d", len(got))
	}
}

func TestGuard_Revoke(t *testing.T) {
	e := newGuardEnv(t, false)
	e.plant(t, wildName, "x.test", "*.x.test")

	_, err := sslRevokeHandler(context.Background(), mustJSON(t, map[string]any{"domain": wildName}))
	assertRefused(t, err)

	if _, err := sslRevokeHandler(context.Background(), mustJSON(t, map[string]any{"domain": wildName, "shared": true})); err != nil {
		t.Fatalf("shared revoke refused: %v", err)
	}

	// Rules b and c still apply to a shared caller.
	_, err = sslRevokeHandler(context.Background(), mustJSON(t, map[string]any{"domain": "panel.example.com", "shared": true}))
	assertRefused(t, err)
}

func TestGuard_MailIssueRefusesPanelHostParent(t *testing.T) {
	newGuardEnv(t, false)
	// mail.panel.example.com is the panel's mail host: a tenant that holds
	// panel.example.com would target exactly that lineage.
	raw := mustJSON(t, sslMailIssueParams{Domain: "panel.example.com", Email: "admin@example.com", SkipDNS: true})
	_, err := sslMailIssueHandler(context.Background(), raw)
	assertRefused(t, err)
}

func TestGuard_MailDelete(t *testing.T) {
	t.Run("recorded panel lineage is kept", func(t *testing.T) {
		e := newGuardEnv(t, false)
		snap := e.plant(t, "mail.d.test", "mail.d.test")
		if err := os.WriteFile(mailServedLineageFile, []byte("mail.d.test\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		resp, err := callSSLMailDelete(t, sslMailDeleteParams{Domain: "d.test"})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Reason == "" {
			t.Fatalf("want a reason, got %+v", resp)
		}
		assertUntouched(t, snap)
	})
	t.Run("lineage referenced by another domain is kept", func(t *testing.T) {
		e := newGuardEnv(t, false)
		snap := e.plant(t, "mail.d.test", "mail.d.test")
		other := filepath.Join(e.nginxDir, "other.test-mail.conf")
		if err := os.WriteFile(other, []byte("ssl_certificate /etc/letsencrypt/live/mail.d.test/fullchain.pem;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		resp, err := callSSLMailDelete(t, sslMailDeleteParams{Domain: "d.test"})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Reason == "" {
			t.Fatalf("want a reason, got %+v", resp)
		}
		assertUntouched(t, snap)
	})
	t.Run("bad lineage_path base is rejected", func(t *testing.T) {
		newGuardEnv(t, false)
		for _, lp := range []string{"/etc/letsencrypt/live/bad name", "/etc/letsencrypt/live/..", "/x/live/a;b"} {
			_, err := sslMailDeleteHandler(context.Background(), mustJSON(t, sslMailDeleteParams{Domain: "d.test", LineagePath: lp}))
			var aerr *agentwire.AgentError
			if !errors.As(err, &aerr) || aerr.Code != agentwire.CodeInvalidArgument {
				t.Fatalf("%q: want InvalidArgument, got %v", lp, err)
			}
		}
	})
	t.Run("normal purge deletes the lineage even if its own vhost lingers", func(t *testing.T) {
		e := newGuardEnv(t, false)
		snap := e.plant(t, "mail.d.test", "mail.d.test")
		own := filepath.Join(e.nginxDir, "d.test-mail.conf")
		if err := os.WriteFile(own, []byte("ssl_certificate /etc/letsencrypt/live/mail.d.test/fullchain.pem;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		resp, err := callSSLMailDelete(t, sslMailDeleteParams{Domain: "d.test"})
		if err != nil {
			t.Fatal(err)
		}
		if !resp.Ok || resp.Reason != "" {
			t.Fatalf("want a plain delete, got %+v", resp)
		}
		if _, err := os.Stat(filepath.Join(e.root, "renewal", "mail.d.test.conf")); !os.IsNotExist(err) {
			t.Fatalf("renewal conf should be gone, stat err = %v", err)
		}
		_ = snap
	})
	t.Run("wildcard lineage_path is kept", func(t *testing.T) {
		e := newGuardEnv(t, false)
		snap := e.plant(t, wildName, "x.test", "*.x.test")
		resp, err := callSSLMailDelete(t, sslMailDeleteParams{Domain: "x.test", LineagePath: "/etc/letsencrypt/live/" + wildName})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Reason == "" {
			t.Fatalf("want a reason, got %+v", resp)
		}
		assertUntouched(t, snap)
	})
}

// A tenant certificate may carry www.<domain> and a foreign-zone alias: no
// wildcard SAN, so it is an ordinary per-domain lineage.
func TestGuard_AliasSANLineageIsNotRefused(t *testing.T) {
	t.Run("domain delete removes it", func(t *testing.T) {
		e := newGuardEnv(t, false)
		snap := e.plant(t, "d.test", "d.test", "www.d.test", "other.example")
		removeDomainCertArtifacts(context.Background(), "d.test")
		for p := range snap {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("%s should be removed, stat err = %v", p, err)
			}
		}
	})
	t.Run("install_custom replaces it", func(t *testing.T) {
		e := newGuardEnv(t, false)
		e.plant(t, "d.test", "d.test", "www.d.test", "other.example")
		_, certPEM, keyPEM := genPair(t, kindEC, "d.test")
		if _, err := sslInstallCustomHandler(context.Background(), mustJSON(t, sslInstallCustomParams{
			Domain: "d.test", CertPEM: certPEM, KeyPEM: keyPEM,
		})); err != nil {
			t.Fatalf("install refused: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(e.root, "live", "d.test", "fullchain.pem"))
		if err != nil || !strings.Contains(string(got), strings.TrimSpace(certPEM)) {
			t.Fatalf("uploaded certificate not installed: %v", err)
		}
	})
}

// ssl.revoke with shared:true reaches certbot for a wildcard lineage.
func TestGuard_SharedRevokeInvokesCertbot(t *testing.T) {
	e := newGuardEnv(t, true)
	e.plant(t, wildName, "x.test", "*.x.test")
	var revoked []string
	prev := revokeLineage
	revokeLineage = func(domain, _ string) (*certbot.Result, error) {
		revoked = append(revoked, domain)
		return &certbot.Result{}, nil
	}
	t.Cleanup(func() { revokeLineage = prev })
	defer func() {
		if len(revoked) != 1 || revoked[0] != wildName {
			t.Fatalf("certbot revoke calls = %v", revoked)
		}
	}()
	if _, err := sslRevokeHandler(context.Background(), mustJSON(t, map[string]any{"domain": wildName, "shared": true})); err != nil {
		t.Fatalf("shared revoke refused: %v", err)
	}
}

// A wildcard certificate an owner uploaded has no renewal conf: it is the
// owner's own, so it can be replaced and goes with the domain.
func TestGuard_UploadedWildcardStaysManageable(t *testing.T) {
	setup := func(t *testing.T) (*guardEnv, map[string][]byte) {
		e := newGuardEnv(t, false)
		snap := e.plant(t, "d.test", "d.test", "*.d.test")
		if err := os.Remove(filepath.Join(e.root, "renewal", "d.test.conf")); err != nil {
			t.Fatal(err)
		}
		return e, snap
	}
	t.Run("install_custom replaces it", func(t *testing.T) {
		_, _ = setup(t)
		_, certPEM, keyPEM := genPair(t, kindEC, "d.test")
		if _, err := sslInstallCustomHandler(context.Background(), mustJSON(t, sslInstallCustomParams{
			Domain: "d.test", CertPEM: certPEM, KeyPEM: keyPEM,
		})); err != nil {
			t.Fatalf("install refused: %v", err)
		}
	})
	t.Run("domain delete removes it", func(t *testing.T) {
		e, _ := setup(t)
		removeDomainCertArtifacts(context.Background(), "d.test")
		if _, err := os.Stat(filepath.Join(e.root, "live", "d.test")); !os.IsNotExist(err) {
			t.Fatalf("live dir should be removed, stat err = %v", err)
		}
	})
}
