package commands

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type testKeyKind int

const (
	kindRSA testKeyKind = iota
	kindEC
	kindEd25519
)

// genPair returns a self-signed leaf for dns and its private key as PEM.
func genPair(t *testing.T, kind testKeyKind, dns string) (*x509.Certificate, string, string) {
	t.Helper()
	var pub, priv any
	var blockType string
	var keyDER []byte
	var err error
	switch kind {
	case kindRSA:
		k, e := rsa.GenerateKey(rand.Reader, 2048)
		if e != nil {
			t.Fatal(e)
		}
		pub, priv, blockType, keyDER = &k.PublicKey, k, "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(k)
	case kindEC:
		k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if e != nil {
			t.Fatal(e)
		}
		keyDER, err = x509.MarshalECPrivateKey(k)
		pub, priv, blockType = &k.PublicKey, k, "EC PRIVATE KEY"
	case kindEd25519:
		p, k, e := ed25519.GenerateKey(rand.Reader)
		if e != nil {
			t.Fatal(e)
		}
		keyDER, err = x509.MarshalPKCS8PrivateKey(k)
		pub, priv, blockType = p, k, "PRIVATE KEY"
	}
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: dns},
		DNSNames:     []string{dns},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	return leaf, certPEM, string(pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: keyDER}))
}

func TestValidateKeyMatchesCert(t *testing.T) {
	kinds := map[string]testKeyKind{"rsa": kindRSA, "ec": kindEC, "ed25519": kindEd25519}
	for name, k := range kinds {
		leaf, _, key := genPair(t, k, "a.example.com")
		if err := validateKeyMatchesCert(key, leaf); err != nil {
			t.Errorf("%s: matching pair refused: %v", name, err)
		}
		_, _, otherKey := genPair(t, k, "a.example.com")
		if err := validateKeyMatchesCert(otherKey, leaf); err == nil {
			t.Errorf("%s: unrelated key of the same type accepted", name)
		}
	}
	rsaLeaf, _, _ := genPair(t, kindRSA, "a.example.com")
	_, _, ecKey := genPair(t, kindEC, "a.example.com")
	if err := validateKeyMatchesCert(ecKey, rsaLeaf); err == nil {
		t.Error("RSA cert with an EC key accepted")
	}
	if err := validateKeyMatchesCert("-----BEGIN DSA PRIVATE KEY-----\nAAAA\n-----END DSA PRIVATE KEY-----\n", rsaLeaf); err == nil ||
		!strings.Contains(err.Error(), "unsupported PEM type") {
		t.Errorf("unsupported PEM type not refused: %v", err)
	}
}

// installFixture points the handler at a temp LE root and stubs nginx.
// nginxOK controls `nginx -t`; reloads counts `nginx -s reload` calls.
func installFixture(t *testing.T, nginxOK *bool, reloads *int) string {
	t.Helper()
	root := t.TempDir()
	prevRoot, prevExec := sslLERoot, execCommandContext
	sslLERoot = root
	var mu sync.Mutex
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		mu.Lock()
		defer mu.Unlock()
		if name == "nginx" && len(args) > 0 && args[0] == "-t" && !*nginxOK {
			// Output names this domain's own file and another tenant's vhost.
			script := "echo 'nginx: [emerg] cannot load " + root + "/live/a.example.com/fullchain.pem' >&2; " +
				"echo 'in /etc/nginx/sites-enabled/other-tenant.conf:7' >&2; exit 1"
			return exec.CommandContext(ctx, "sh", "-c", script)
		}
		if name == "nginx" && len(args) > 0 && args[0] == "-s" {
			*reloads++
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { sslLERoot, execCommandContext = prevRoot, prevExec })
	return root
}

func installParams(t *testing.T, domain, certPEM, keyPEM string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(sslInstallCustomParams{Domain: domain, CertPEM: certPEM, KeyPEM: keyPEM})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSSLInstallCustom_NginxRejects_KeepsPreviousFiles(t *testing.T) {
	ok, reloads := true, 0
	root := installFixture(t, &ok, &reloads)
	live := filepath.Join(root, "live", "a.example.com")
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}
	prevCert, prevKey := []byte("old cert bytes\n"), []byte("old key bytes\n")
	if err := os.WriteFile(filepath.Join(live, "fullchain.pem"), prevCert, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(live, "privkey.pem"), prevKey, 0o600); err != nil {
		t.Fatal(err)
	}

	_, certPEM, keyPEM := genPair(t, kindEC, "a.example.com")
	ok = false
	_, err := sslInstallCustomHandler(context.Background(), installParams(t, "a.example.com", certPEM, keyPEM))
	if err == nil {
		t.Fatal("handler returned success though nginx -t failed")
	}
	if !strings.Contains(err.Error(), "fullchain.pem") || strings.Contains(err.Error(), "other-tenant") ||
		strings.Contains(err.Error(), "PRIVATE KEY-----") {
		t.Errorf("unexpected error text: %v", err)
	}
	gotCert, _ := os.ReadFile(filepath.Join(live, "fullchain.pem"))
	gotKey, _ := os.ReadFile(filepath.Join(live, "privkey.pem"))
	if string(gotCert) != string(prevCert) || string(gotKey) != string(prevKey) {
		t.Errorf("previous files not restored byte for byte: %q / %q", gotCert, gotKey)
	}
	if reloads != 0 {
		t.Errorf("nginx reloaded %d times after a failed test", reloads)
	}
}

func TestSSLInstallCustom_NginxRejects_NoPreviousFiles_NewOnesRemoved(t *testing.T) {
	ok, reloads := false, 0
	root := installFixture(t, &ok, &reloads)
	_, certPEM, keyPEM := genPair(t, kindEd25519, "b.example.com")
	if _, err := sslInstallCustomHandler(context.Background(), installParams(t, "b.example.com", certPEM, keyPEM)); err == nil {
		t.Fatal("handler returned success though nginx -t failed")
	}
	for _, f := range []string{"fullchain.pem", "privkey.pem"} {
		if _, err := os.Stat(filepath.Join(root, "live", "b.example.com", f)); !os.IsNotExist(err) {
			t.Errorf("%s left behind (stat err=%v)", f, err)
		}
	}
	if reloads != 0 {
		t.Errorf("nginx reloaded %d times", reloads)
	}
}

func TestSSLInstallCustom_Success_ReloadsOnce(t *testing.T) {
	ok, reloads := true, 0
	root := installFixture(t, &ok, &reloads)
	_, certPEM, keyPEM := genPair(t, kindRSA, "c.example.com")
	if _, err := sslInstallCustomHandler(context.Background(), installParams(t, "c.example.com", certPEM, keyPEM)); err != nil {
		t.Fatalf("install: %v", err)
	}
	if reloads != 1 {
		t.Errorf("reloads = %d, want 1", reloads)
	}
	if _, err := os.Stat(filepath.Join(root, "live", "c.example.com", "privkey.pem")); err != nil {
		t.Errorf("key not written: %v", err)
	}
}

func TestSSLInstallCustom_MismatchedECPair_Refused(t *testing.T) {
	ok, reloads := true, 0
	root := installFixture(t, &ok, &reloads)
	_, certPEM, _ := genPair(t, kindEC, "d.example.com")
	_, _, otherKey := genPair(t, kindEC, "d.example.com")
	if _, err := sslInstallCustomHandler(context.Background(), installParams(t, "d.example.com", certPEM, otherKey)); err == nil {
		t.Fatal("mismatched EC pair accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "live", "d.example.com")); !os.IsNotExist(err) {
		t.Errorf("files written for a refused pair (stat err=%v)", err)
	}
}

// leFixture builds a certbot lineage for domain d under root: archive
// files, live symlinks into archive, and a renewal conf. The certificate is a
// real non-wildcard leaf (as in a real lineage); the key is a placeholder. It
// returns the certificate PEM it wrote.
func leFixture(t *testing.T, root, d string) string {
	t.Helper()
	_, certPEM, _ := genPair(t, kindEC, d)
	arch := filepath.Join(root, "archive", d)
	live := filepath.Join(root, "live", d)
	for _, dir := range []string{arch, live, filepath.Join(root, "renewal")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for src, dst := range map[string]string{"cert1.pem": "cert.pem", "fullchain1.pem": "fullchain.pem", "privkey1.pem": "privkey.pem"} {
		data := "le " + src + "\n"
		if src != "privkey1.pem" {
			data = certPEM
		}
		if err := os.WriteFile(filepath.Join(arch, src), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../../archive/"+d+"/"+src, filepath.Join(live, dst)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "renewal", d+".conf"), []byte("# lineage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return certPEM
}

func noBackupDirs(t *testing.T, root string) {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(root, ".jabali-custom-*"))
	if len(m) != 0 {
		t.Errorf("backup dir left behind: %v", m)
	}
}

func TestSSLInstallCustom_NginxRejects_KeepsLetsEncryptLineage(t *testing.T) {
	ok, reloads := false, 0
	root := installFixture(t, &ok, &reloads)
	const d = "a.example.com"
	leCert := leFixture(t, root, d)
	_, certPEM, keyPEM := genPair(t, kindEC, d)
	_, err := sslInstallCustomHandler(context.Background(), installParams(t, d, certPEM, keyPEM))
	if err == nil {
		t.Fatal("handler returned success though nginx -t failed")
	}
	// It must fail because nginx -t failed, not because the lineage guard refused.
	if strings.Contains(err.Error(), "not managed per domain") {
		t.Fatalf("refused by the lineage guard, not by nginx -t: %v", err)
	}
	for src, dst := range map[string]string{"fullchain1.pem": "fullchain.pem", "privkey1.pem": "privkey.pem"} {
		link := filepath.Join(root, "live", d, dst)
		got, err := os.Readlink(link)
		if err != nil || got != "../../archive/"+d+"/"+src {
			t.Errorf("%s: symlink lost or retargeted (%q, %v)", dst, got, err)
		}
		want := "le " + src + "\n"
		if src == "fullchain1.pem" {
			want = leCert
		}
		if b, _ := os.ReadFile(filepath.Join(root, "archive", d, src)); string(b) != want {
			t.Errorf("archive %s changed: %q", src, b)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(root, "renewal", d+".conf")); string(b) != "# lineage\n" {
		t.Errorf("renewal conf changed: %q", b)
	}
	noBackupDirs(t, root)
}

func TestSSLInstallCustom_Success_DropsLetsEncryptLineage(t *testing.T) {
	ok, reloads := true, 0
	root := installFixture(t, &ok, &reloads)
	const d = "a.example.com"
	leFixture(t, root, d)
	_, certPEM, keyPEM := genPair(t, kindEC, d)
	if _, err := sslInstallCustomHandler(context.Background(), installParams(t, d, certPEM, keyPEM)); err != nil {
		t.Fatalf("install: %v", err)
	}
	for _, f := range []string{"fullchain.pem", "privkey.pem"} {
		fi, err := os.Lstat(filepath.Join(root, "live", d, f))
		if err != nil || !fi.Mode().IsRegular() {
			t.Errorf("%s is not a regular file (%v)", f, err)
		}
	}
	for _, p := range []string{filepath.Join("renewal", d+".conf"), filepath.Join("archive", d)} {
		if _, err := os.Lstat(filepath.Join(root, p)); !os.IsNotExist(err) {
			t.Errorf("%s still there (err=%v)", p, err)
		}
	}
	noBackupDirs(t, root)
}

func TestSSLInstallCustom_LeftoverAside_RestoredBeforeInstall(t *testing.T) {
	ok, reloads := false, 0
	root := installFixture(t, &ok, &reloads)
	const d = "a.example.com"
	leFixture(t, root, d)
	// Simulate a crash after the lineage was set aside: live/archive/renewal
	// sit in the aside dir and nothing is at the original paths.
	if _, err := moveLineageAside(context.Background(), root, d); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "live", d)); !os.IsNotExist(err) {
		t.Fatalf("setup: live still there (%v)", err)
	}
	_, certPEM, keyPEM := genPair(t, kindEC, d)
	// nginx rejects, so the lineage must be back after: restored first, then
	// moved aside again and rolled back by the failed install.
	if _, err := sslInstallCustomHandler(context.Background(), installParams(t, d, certPEM, keyPEM)); err == nil {
		t.Fatal("handler returned success though nginx -t failed")
	}
	if got, err := os.Readlink(filepath.Join(root, "live", d, "fullchain.pem")); err != nil || got != "../../archive/"+d+"/fullchain1.pem" {
		t.Errorf("lineage not restored (%q, %v)", got, err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "renewal", d+".conf")); string(b) != "# lineage\n" {
		t.Errorf("renewal conf not restored: %q", b)
	}
	noBackupDirs(t, root)
}

func TestSSLInstallCustom_ReloadFails_RestoresLineage(t *testing.T) {
	ok, reloads := true, 0
	root := installFixture(t, &ok, &reloads)
	inner := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "nginx" && len(args) > 0 && args[0] == "-s" {
			return exec.CommandContext(ctx, "false")
		}
		return inner(ctx, name, args...)
	}
	const d = "a.example.com"
	leFixture(t, root, d)
	_, certPEM, keyPEM := genPair(t, kindEC, d)
	if _, err := sslInstallCustomHandler(context.Background(), installParams(t, d, certPEM, keyPEM)); err == nil {
		t.Fatal("handler returned success though reload failed")
	}
	if _, err := os.Readlink(filepath.Join(root, "live", d, "privkey.pem")); err != nil {
		t.Errorf("symlink not restored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "renewal", d+".conf")); err != nil {
		t.Errorf("renewal conf not restored: %v", err)
	}
	noBackupDirs(t, root)
}

// crashFixture leaves a lineage in the aside dir and a current pair in live/<d>.
func crashFixture(t *testing.T, root, d string, certPEM, keyPEM string) {
	t.Helper()
	leFixture(t, root, d)
	if _, err := moveLineageAside(context.Background(), root, d); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(root, "live", d)
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(live, "fullchain.pem"), []byte(certPEM), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(live, "privkey.pem"), []byte(keyPEM), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverLeftoverLineage_MismatchedCurrentPair_Restored(t *testing.T) {
	ok, reloads := true, 0
	root := installFixture(t, &ok, &reloads)
	const d = "a.example.com"
	_, certPEM, _ := genPair(t, kindEC, d)
	_, _, otherKey := genPair(t, kindEC, d)
	crashFixture(t, root, d, certPEM, otherKey)
	if err := recoverLeftoverLineage(context.Background(), root, d); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(filepath.Join(root, "live", d, "fullchain.pem")); err != nil || got != "../../archive/"+d+"/fullchain1.pem" {
		t.Errorf("lineage not restored (%q, %v)", got, err)
	}
	if _, err := os.Stat(filepath.Join(root, "renewal", d+".conf")); err != nil {
		t.Errorf("renewal conf not restored: %v", err)
	}
	noBackupDirs(t, root)
}

func TestRecoverLeftoverLineage_ValidPairButNginxRejects_Restored(t *testing.T) {
	ok, reloads := false, 0
	root := installFixture(t, &ok, &reloads)
	const d = "a.example.com"
	_, certPEM, keyPEM := genPair(t, kindEC, d)
	crashFixture(t, root, d, certPEM, keyPEM)
	if err := recoverLeftoverLineage(context.Background(), root, d); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Readlink(filepath.Join(root, "live", d, "privkey.pem")); err != nil {
		t.Errorf("lineage not restored: %v", err)
	}
	noBackupDirs(t, root)
}

func TestRecoverLeftoverLineage_ValidPairNginxOK_KeptAsideDeleted(t *testing.T) {
	ok, reloads := true, 0
	root := installFixture(t, &ok, &reloads)
	const d = "a.example.com"
	_, certPEM, keyPEM := genPair(t, kindEC, d)
	crashFixture(t, root, d, certPEM, keyPEM)
	if err := recoverLeftoverLineage(context.Background(), root, d); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "live", d, "fullchain.pem")); string(b) != certPEM {
		t.Error("current pair not kept")
	}
	if _, err := os.Stat(filepath.Join(root, "renewal", d+".conf")); !os.IsNotExist(err) {
		t.Errorf("renewal conf came back (%v)", err)
	}
	noBackupDirs(t, root)
}
