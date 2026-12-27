package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func TestDomainWebTeardown_InvalidDomain(t *testing.T) {
	t.Parallel()
	for _, d := range []string{"Example.COM", "-example.com", "example-.com", "localhost", "example", ""} {
		params, _ := json.Marshal(domainWebTeardownParams{Domain: d})
		_, err := domainWebTeardownHandler(context.Background(), params)
		require.NotNil(t, err, "domain %q must be rejected", d)
		var aerr *agentwire.AgentError
		require.ErrorAs(t, err, &aerr)
		assert.Equal(t, agentwire.CodeInvalidArgument, aerr.Code)
	}
}

// The web teardown removes the WEB TLS material for the exact name while leaving
// the mail.<domain> lineage intact — that facet separation is the whole point of
// GH #1603 (delete the Web Domain, keep the Mail Domain). Assert on the
// self-signed dirs, which are removed by a deterministic os.RemoveAll (the
// certbot lineage path depends on certbot being on PATH, so it is not asserted).
func TestDomainWebTeardown_RemovesWebCertKeepsMail(t *testing.T) {
	selfDir := t.TempDir()
	leRoot := t.TempDir()
	prevSelf, prevLE := baseSelfSignDir, sslLERoot
	baseSelfSignDir, sslLERoot = selfDir, leRoot
	t.Cleanup(func() { baseSelfSignDir, sslLERoot = prevSelf, prevLE })

	const dom = "example.com"
	webCert := filepath.Join(selfDir, dom)
	mailCert := filepath.Join(selfDir, "mail."+dom)
	require.NoError(t, os.MkdirAll(webCert, 0o755))
	require.NoError(t, os.MkdirAll(mailCert, 0o755))

	params, _ := json.Marshal(domainWebTeardownParams{Domain: dom})
	out, err := domainWebTeardownHandler(context.Background(), params)
	require.NoError(t, err)
	resp, ok := out.(domainWebTeardownResponse)
	require.True(t, ok)
	assert.True(t, resp.TornDown)
	assert.Equal(t, dom, resp.Domain)

	assert.NoDirExists(t, webCert, "web self-signed cert must be removed")
	assert.DirExists(t, mailCert, "mail self-signed cert must be KEPT (facet-preserving)")
}

// Web teardown keeps the domain but turns web off, so an aside dir left by an
// interrupted certificate install must go too: the start-up recovery would
// otherwise put a lineage back for a name whose web is off. The mail.<domain>
// aside dir belongs to the mail facet and stays. The handler holds nginxOpMu,
// so a deadlock here shows up as a test timeout.
func TestDomainWebTeardown_RemovesInstallAsideDirKeepsMail(t *testing.T) {
	ok, reloads := true, 0
	root := installFixture(t, &ok, &reloads)
	origSS := baseSelfSignDir
	baseSelfSignDir = t.TempDir()
	defer func() { baseSelfSignDir = origSS }()

	write := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const noLin, lin = "nolin.example.com", "lin.example.com"
	write(filepath.Join(asideDir(root, noLin), noLineageMarker), "")
	write(filepath.Join(asideDir(root, noLin), "prev-privkey.pem"), "old key")
	write(filepath.Join(asideDir(root, lin), "renewal.conf"), "# conf")
	write(filepath.Join(asideDir(root, lin), "live", "privkey.pem"), "old key")
	write(filepath.Join(asideDir(root, "mail."+noLin), noLineageMarker), "")

	for _, d := range []string{noLin, lin} {
		params, _ := json.Marshal(domainWebTeardownParams{Domain: d})
		if _, err := domainWebTeardownHandler(context.Background(), params); err != nil {
			t.Fatalf("teardown %s: %v", d, err)
		}
		if _, err := os.Lstat(asideDir(root, d)); !os.IsNotExist(err) {
			t.Errorf("aside dir for %s left behind (%v)", d, err)
		}
	}
	if _, err := os.Lstat(asideDir(root, "mail."+noLin)); err != nil {
		t.Errorf("mail aside dir must stay: %v", err)
	}

	RecoverCustomCertInstalls(context.Background(), certLog())
	for _, d := range []string{noLin, lin} {
		for _, p := range []string{
			filepath.Join(root, "live", d),
			filepath.Join(root, "archive", d),
			filepath.Join(root, "renewal", d+".conf"),
		} {
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				t.Errorf("recovery created %s for a web-off domain (%v)", p, err)
			}
		}
	}
}
