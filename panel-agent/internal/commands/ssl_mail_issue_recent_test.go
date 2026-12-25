package commands

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-agent/internal/certbot"
)

type countingMailIssuer struct {
	calls *int
	res   *certbot.Result
}

func (c countingMailIssuer) Issue(string, string, string, bool, []string) (*certbot.Result, error) {
	*c.calls++
	return c.res, nil
}

func mailCertPEM(t *testing.T, notBefore, notAfter time.Time, names []string) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: names[0]},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		DNSNames:     names,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// writeMailLineage mimics certbot: live/<name>/cert.pem is a symlink into archive/.
func writeMailLineage(t *testing.T, root, name string, pemBytes []byte) {
	t.Helper()
	arch := filepath.Join(root, "archive", name)
	live := filepath.Join(root, "live", name)
	require.NoError(t, os.MkdirAll(arch, 0o755))
	require.NoError(t, os.MkdirAll(live, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(arch, "cert1.pem"), pemBytes, 0o644))
	require.NoError(t, os.Symlink(filepath.Join("..", "..", "archive", name, "cert1.pem"), filepath.Join(live, "cert.pem")))
}

type mailIssueRun struct {
	issueCalls, hookCalls int
	resp                  sslMailIssueResponse
}

func runMailIssueRecent(t *testing.T, root string, now time.Time) mailIssueRun {
	t.Helper()
	return runMailIssueRecentWith(t, root, now, true)
}

func runMailIssueRecentDNS(t *testing.T, root string, now time.Time) mailIssueRun {
	t.Helper()
	return runMailIssueRecentWith(t, root, now, false)
}

func runMailIssueRecentWith(t *testing.T, root string, now time.Time, skipDNS bool) mailIssueRun {
	t.Helper()
	origRunner, origHook, origRoot, origNow := newMailIssueRunner, runMailDomainDeployHookFn, sslLERoot, mailIssueNow
	t.Cleanup(func() {
		newMailIssueRunner, runMailDomainDeployHookFn, sslLERoot, mailIssueNow = origRunner, origHook, origRoot, origNow
	})
	sslLERoot = root
	mailIssueNow = func() time.Time { return now }
	var r mailIssueRun
	newMailIssueRunner = func() panelCertIssuer {
		return countingMailIssuer{calls: &r.issueCalls, res: &certbot.Result{
			CertPath:  filepath.Join(root, "live/mail.example.test/fullchain.pem"),
			IssuedAt:  now,
			ExpiresAt: now.Add(60 * 24 * time.Hour),
			Skipped:   true,
		}}
	}
	runMailDomainDeployHookFn = func(context.Context, string, string, string) error {
		r.hookCalls++
		return nil
	}
	params, err := json.Marshal(map[string]any{
		"domain": "example.test", "domain_id": "01TESTDOMAINID",
		"email": "admin@example.test", "skip_dns": skipDNS, "public_ip": "203.0.113.9", "webroot": t.TempDir(),
	})
	require.NoError(t, err)
	out, err := sslMailIssueHandler(context.Background(), params)
	require.NoError(t, err)
	resp, ok := out.(sslMailIssueResponse)
	require.True(t, ok)
	r.resp = resp
	return r
}

func TestSSLMailIssue_RecentLineageDifferentSANsRefused(t *testing.T) {
	now := time.Now().UTC()
	root := t.TempDir()
	nb := now.Add(-2 * time.Hour)
	writeMailLineage(t, root, "mail.example.test", mailCertPEM(t, nb, nb.Add(90*24*time.Hour), []string{"mail.example.test"}))
	r := runMailIssueRecent(t, root, now)
	assert.Equal(t, "failed", r.resp.Outcome)
	assert.Equal(t, "a certificate was issued less than a day ago; it is issued again after "+nb.Add(24*time.Hour).UTC().Format(time.RFC3339), r.resp.Detail)
	assert.Zero(t, r.issueCalls)
	assert.Zero(t, r.hookCalls)
}

func TestSSLMailIssue_RecentLineageSameSANsIssues(t *testing.T) {
	now := time.Now().UTC()
	root := t.TempDir()
	nb := now.Add(-2 * time.Hour)
	// different order and case; skip_dns keeps all four SANs
	names := []string{"MTA-STS.example.test", "mail.example.test", "autodiscover.example.test", "Autoconfig.example.test"}
	writeMailLineage(t, root, "mail.example.test", mailCertPEM(t, nb, nb.Add(90*24*time.Hour), names))
	r := runMailIssueRecent(t, root, now)
	assert.Equal(t, 1, r.issueCalls)
	assert.Equal(t, "issued", r.resp.Outcome)
}

func TestSSLMailIssue_RecentLineageEffectiveSetEqualsCertIssues(t *testing.T) {
	// allSANs is larger than the cert's names (autoconfig dropped by the DNS
	// scan), but the effective set equals the cert's: compare effective, not all.
	now := time.Now().UTC()
	root := t.TempDir()
	nb := now.Add(-2 * time.Hour)
	writeMailLineage(t, root, "mail.example.test", mailCertPEM(t, nb, nb.Add(90*24*time.Hour),
		[]string{"mail.example.test", "autodiscover.example.test", "mta-sts.example.test"}))
	origLookup := mailSANPublicLookup
	t.Cleanup(func() { mailSANPublicLookup = origLookup })
	mailSANPublicLookup = func(_ context.Context, host string) ([]string, bool) {
		if host == "autoconfig.example.test" {
			return nil, true
		}
		return []string{"203.0.113.9"}, true
	}
	r := runMailIssueRecentDNS(t, root, now)
	assert.Equal(t, 1, r.issueCalls)
	assert.Equal(t, "issued", r.resp.Outcome)
}

func TestSSLMailIssue_OldLineageDifferentSANsIssues(t *testing.T) {
	now := time.Now().UTC()
	root := t.TempDir()
	nb := now.Add(-25 * time.Hour)
	writeMailLineage(t, root, "mail.example.test", mailCertPEM(t, nb, nb.Add(90*24*time.Hour), []string{"mail.example.test"}))
	r := runMailIssueRecent(t, root, now)
	assert.Equal(t, 1, r.issueCalls)
	assert.Equal(t, "issued", r.resp.Outcome)
}

func TestSSLMailIssue_NoLineageIssues(t *testing.T) {
	r := runMailIssueRecent(t, t.TempDir(), time.Now().UTC())
	assert.Equal(t, 1, r.issueCalls)
	assert.Equal(t, "issued", r.resp.Outcome)
}

func TestSSLMailIssue_RecentLineageInsideRenewWindowIssues(t *testing.T) {
	now := time.Now().UTC()
	root := t.TempDir()
	nb := now.Add(-2 * time.Hour)
	writeMailLineage(t, root, "mail.example.test", mailCertPEM(t, nb, now.Add(10*24*time.Hour), []string{"mail.example.test"}))
	r := runMailIssueRecent(t, root, now)
	assert.Equal(t, 1, r.issueCalls)
	assert.Equal(t, "issued", r.resp.Outcome)
}

func TestSSLMailIssue_LineageSymlinkOutsideTreeIgnored(t *testing.T) {
	now := time.Now().UTC()
	root := t.TempDir()
	outside := t.TempDir()
	nb := now.Add(-2 * time.Hour)
	target := filepath.Join(outside, "cert.pem")
	require.NoError(t, os.WriteFile(target, mailCertPEM(t, nb, nb.Add(90*24*time.Hour), []string{"mail.example.test"}), 0o644))
	live := filepath.Join(root, "live", "mail.example.test")
	require.NoError(t, os.MkdirAll(live, 0o755))
	require.NoError(t, os.Symlink(target, filepath.Join(live, "cert.pem")))
	r := runMailIssueRecent(t, root, now)
	assert.Equal(t, 1, r.issueCalls, "an unreadable lineage never blocks an issue")
	assert.Equal(t, "issued", r.resp.Outcome)
}
