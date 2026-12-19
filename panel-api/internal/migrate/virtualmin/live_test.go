package virtualmin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate/cpanel"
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

func TestVirtualminLiveBackup(t *testing.T) {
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
	_ = os.Chmod(secret.Name(), 0600)
	d := New()
	d.AllowPrivate = true
	sess, err := d.Connect(context.Background(), host, "root", migrate.SecretRef{Path: secret.Name(), ExpectedHostKey: hostKey})
	if err != nil {
		t.Fatal("Virtualmin live connection failed")
	}
	defer d.Close(context.Background(), sess)
	remote, err := d.BackupUser(context.Background(), sess, "shop")
	if err != nil {
		t.Fatal("Virtualmin live backup failed")
	}
	archive := filepath.Join(t.TempDir(), "backup.tar.gz")
	if _, err = d.PullFile(context.Background(), sess, remote, archive); err != nil {
		t.Fatal("Virtualmin live archive pull failed")
	}
	if err = d.RemoveRemote(context.Background(), sess, remote); err != nil {
		t.Fatal("Virtualmin live archive removal failed")
	}
	if _, err = d.PullFile(context.Background(), sess, remote, filepath.Join(t.TempDir(), "removed.tar.gz")); err == nil {
		t.Fatal("Virtualmin live archive remained available after removal")
	}
	extract := filepath.Join(t.TempDir(), "extract")
	parsed, err := cpanel.ParseTarball(archive, extract)
	if err != nil {
		t.Fatal("Virtualmin live archive parse failed")
	}
	if parsed.SourceUser != "shop" {
		t.Fatal("Virtualmin live archive source user was unexpected")
	}
	accountRoot := filepath.Join(parsed.ExtractDir, "cpmove-"+parsed.SourceUser)
	bases := map[string]bool{}
	for _, dump := range parsed.MySQLDumps {
		base := strings.TrimSuffix(filepath.Base(dump), ".sql")
		bases[base] = true
	}
	if !bases["vmin_shop"] || !bases["vmin_blog"] {
		t.Fatal("Virtualmin live database dumps were incomplete")
	}
	zones := map[string]bool{}
	for _, zone := range parsed.ZoneFiles {
		zones[filepath.Base(zone)] = true
	}
	if !zones["shop.test.db"] || !zones["blog.test.db"] || zones["shop-alias.test.db"] {
		t.Fatal("Virtualmin live DNS zones were unexpected")
	}
	grants, err := cpanel.ParseMySQLGrants(filepath.Join(accountRoot, "mysql.sql"))
	if err != nil || len(grants) != 1 || grants[0].Name != "shop" || !cpanel.IsNativePasswordHash(grants[0].Hash) {
		t.Fatal("Virtualmin live MySQL grants were invalid")
	}
	for _, g := range grants[0].Grant {
		if !bases[g.SourceDB] {
			t.Fatal("Virtualmin live grant referenced an unknown database")
		}
	}
	combined, err := os.ReadFile(filepath.Join(accountRoot, "apache_tls", "shop.test", "combined"))
	if err != nil || !strings.Contains(string(combined), "-----BEGIN CERTIFICATE-----") || !strings.Contains(string(combined), "-----BEGIN ") || !strings.Contains(string(combined), "PRIVATE KEY-----") {
		t.Fatal("Virtualmin live TLS bundle was incomplete")
	}
	aliases, err := os.ReadFile(filepath.Join(accountRoot, "aliases.txt"))
	if err != nil || !strings.Contains(string(aliases), "shop-alias.test\tshop.test") {
		t.Fatal("Virtualmin live alias was missing")
	}
	forwarders, err := os.ReadFile(filepath.Join(accountRoot, "va", "shop.test"))
	if err != nil || !strings.Contains(string(forwarders), "orders@shop.test: info@shop.test") || strings.Contains(string(forwarders), "postmaster@") {
		t.Fatal("Virtualmin live forwarders were unexpected")
	}
	shadow, err := os.ReadFile(filepath.Join(accountRoot, "mail-shadow", "shop.test", "shadow"))
	if err != nil || !strings.Contains(string(shadow), "info:") || !strings.Contains(string(shadow), "sales:") {
		t.Fatal("Virtualmin live mailbox hashes were incomplete")
	}
	for _, line := range strings.Split(strings.TrimSpace(string(shadow)), "\n") {
		if !strings.HasPrefix(line, "info:") && !strings.HasPrefix(line, "sales:") {
			t.Fatal("Virtualmin live mailbox hash list had an unexpected entry")
		}
	}
	err = filepath.Walk(extract, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() {
			return nil
		}
		data, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		if strings.Contains(string(data), "Password for") || strings.Contains(string(data), "plainpass") {
			return errors.New("secret marker found")
		}
		return nil
	})
	if err != nil {
		t.Fatal("Virtualmin live archive contained a forbidden secret marker")
	}
}
