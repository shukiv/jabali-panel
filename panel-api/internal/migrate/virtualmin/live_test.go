package virtualmin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate"
)

func TestVirtualminLive(t *testing.T) {
	host, keyPath, hostKey := os.Getenv("VIRTUALMIN_LIVE_HOST"), os.Getenv("VIRTUALMIN_LIVE_KEY"), os.Getenv("VIRTUALMIN_LIVE_HOSTKEY")
	if host == "" || keyPath == "" || hostKey == "" {
		t.Skip("set VIRTUALMIN_LIVE_HOST, VIRTUALMIN_LIVE_KEY, and VIRTUALMIN_LIVE_HOSTKEY to run")
	}
	privateKey, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal("could not read configured live key")
	}
	secret, err := os.CreateTemp(t.TempDir(), "virtualmin-secret-*")
	if err != nil {
		t.Fatal("could not prepare live SSH credentials")
	}
	if _, err := secret.WriteString("SSH_PRIVATE_KEY_B64=" + base64.StdEncoding.EncodeToString(privateKey) + "\n"); err != nil {
		t.Fatal("could not prepare live SSH credentials")
	}
	if err := secret.Close(); err != nil {
		t.Fatal("could not prepare live SSH credentials")
	}
	_ = os.Chmod(filepath.Clean(secret.Name()), 0600)
	d := New()
	d.AllowPrivate = true
	sess, err := d.Connect(context.Background(), host, "root", migrate.SecretRef{Path: secret.Name(), ExpectedHostKey: hostKey})
	if err != nil {
		t.Fatal("Virtualmin live connection failed")
	}
	defer d.Close(context.Background(), sess)
	accounts, err := d.ListAccounts(context.Background(), sess)
	if err != nil {
		t.Fatal("Virtualmin live account listing failed")
	}
	if len(accounts) == 0 {
		t.Fatal("Virtualmin live server has no top-level accounts")
	}
	manifest, err := d.DescribeAccount(context.Background(), sess, accounts[0].ID)
	if err != nil {
		t.Fatal("Virtualmin live account description failed")
	}
	b, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal("could not encode live manifest")
	}
	// No crypt or MySQL hash anywhere, warnings included.
	if strings.Contains(string(b), "$y$") || strings.Contains(string(b), "$6$") || regexp.MustCompile(`\*[0-9A-F]{40}`).Match(b) {
		t.Fatal("live manifest contains a password hash")
	}
	// The data itself never carries a password field; the mail_password_reset
	// warning legitimately says "passwords", so warnings are left out here.
	data := *manifest
	data.Warnings = nil
	db, err := json.Marshal(data)
	if err != nil {
		t.Fatal("could not encode live manifest data")
	}
	if strings.Contains(strings.ToLower(string(db)), "assword") {
		t.Fatal("live manifest data contains a password marker")
	}
	t.Logf("live: %d accounts; %s: %d domains, %d mailboxes, %d databases, %d warnings",
		len(accounts), manifest.Source.User, len(manifest.Domains), len(manifest.Mailboxes), len(manifest.Databases), len(manifest.Warnings))
}
