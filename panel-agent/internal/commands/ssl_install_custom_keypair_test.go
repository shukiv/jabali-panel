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
