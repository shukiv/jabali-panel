package virtualmin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type route struct {
	contains, output string
	err              error
}

func fake(routes ...route) (*session, *[]string) {
	commands := []string{}
	s := &session{host: "source.example.test", commandTimeout: time.Second}
	s.run = func(_ context.Context, _ time.Duration, cmd string) ([]byte, error) {
		commands = append(commands, cmd)
		for _, r := range routes {
			if strings.Contains(cmd, r.contains) {
				return []byte(r.output), r.err
			}
		}
		return nil, nil
	}
	return s, &commands
}

func TestListAccounts(t *testing.T) {
	d := New()
	out := fixture(t, "list-domains-toplevel-simple.txt") + "root.test\n    Username: root\n    Contact email: root@root.test\n" + "invalid.test\n    Username: bad;id\n"
	s, _ := fake(route{"--simple-multiline", out, nil}, route{"--disabled", "shop.test\n", nil})
	got, err := d.ListAccounts(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("accounts = %+v", got)
	}
	if got[0].ID != "acme" || got[0].Login != "acme" || got[0].Domain != "acme.test" || got[0].Email != "acme@acme.test" || got[0].Suspended {
		t.Errorf("acme summary = %+v", got[0])
	}
	if got[1].ID != "shop" || got[1].Email != "shop@shop.test" || !got[1].Suspended {
		t.Errorf("shop summary = %+v", got[1])
	}
}

func TestDescribeShop(t *testing.T) {
	s, calls := fake(route{"--user", fixture(t, "list-domains-user-shop.txt"), nil},
		route{"--domain 'shop.test'", fixture(t, "list-users-shop.test.txt"), nil},
		route{"--domain 'shop.test'", fixture(t, "list-databases-shop.test.txt"), nil},
		route{"--domain 'blog.test'", fixture(t, "list-users-blog.test.txt"), nil},
		route{"--domain 'blog.test'", fixture(t, "list-databases-blog.test.txt"), nil})
	// Routes distinguish users/databases below; patch fake matching using exact command ordering.
	s.run = func(_ context.Context, _ time.Duration, cmd string) ([]byte, error) {
		*calls = append(*calls, cmd)
		switch {
		case strings.Contains(cmd, "--user "):
			return []byte(fixture(t, "list-domains-user-shop.txt")), nil
		case strings.Contains(cmd, "virtualmin list-users") && strings.Contains(cmd, "shop.test"):
			return []byte(fixture(t, "list-users-shop.test.txt")), nil
		case strings.Contains(cmd, "virtualmin list-databases") && strings.Contains(cmd, "shop.test"):
			return []byte(fixture(t, "list-databases-shop.test.txt")), nil
		case strings.Contains(cmd, "virtualmin list-users") && strings.Contains(cmd, "blog.test"):
			return []byte(fixture(t, "list-users-blog.test.txt")), nil
		case strings.Contains(cmd, "virtualmin list-databases") && strings.Contains(cmd, "blog.test"):
			return []byte(fixture(t, "list-databases-blog.test.txt")), nil
		default:
			return nil, nil
		}
	}
	m, err := New().DescribeAccount(context.Background(), s, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if m.SchemaVersion != migrate.ManifestSchemaVersion || m.Source.Kind != models.MigrationSourceVirtualmin || m.Source.Host != "source.example.test" || m.Source.User != "shop" {
		t.Fatalf("manifest source/schema: %+v", m)
	}
	if len(m.Domains) != 3 || m.Domains[0].Name != "shop.test" || !m.Domains[0].IsPrimary || m.Domains[0].DocRoot != "/home/shop/public_html" || m.Domains[0].PHPVer != "8.2" || !m.Domains[0].HasPHP || m.Domains[1].DocRoot != "/home/shop/domains/blog.test/public_html" || m.Domains[2].DocRoot != "/home/shop/public_html" {
		t.Fatalf("domains = %+v", m.Domains)
	}
	if len(m.Mailboxes) != 3 || m.Mailboxes[0].Address != "shop@shop.test" || m.Mailboxes[1].Address != "info@shop.test" || m.Mailboxes[1].MaildirPath != "/home/shop/homes/info/Maildir" || m.Mailboxes[2].Address != "sales@shop.test" {
		t.Fatalf("mailboxes = %+v", m.Mailboxes)
	}
	if len(m.Databases) != 2 || m.Databases[0].Name != "shop" || m.Databases[1].Name != "blog" || m.Databases[0].GrantUser != "shop" || m.Sizes.DBsBytes != 8192 {
		t.Fatalf("databases/sizes = %+v / %+v", m.Databases, m.Sizes)
	}
	if !hasWarning(m, "mail_password_reset") {
		t.Errorf("warnings = %+v", m.Warnings)
	}
	for _, cmd := range *calls {
		if strings.Contains(cmd, "shop-alias.test") {
			t.Errorf("alias got a separate account query: %q", cmd)
		}
	}
}

func TestDescribeAcme(t *testing.T) {
	d := New()
	s, _ := fake(route{"--unused", "", nil})
	s.run = func(_ context.Context, _ time.Duration, cmd string) ([]byte, error) {
		switch {
		case strings.Contains(cmd, "--user "):
			return []byte(fixture(t, "list-domains-user-acme.txt")), nil
		case strings.Contains(cmd, "list-users"):
			return []byte(fixture(t, "list-users-acme.test.txt")), nil
		case strings.Contains(cmd, "list-databases"):
			return []byte(fixture(t, "list-databases-acme.test.txt")), nil
		default:
			return nil, nil
		}
	}
	m, err := d.DescribeAccount(context.Background(), s, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Databases) != 2 || m.Databases[0].Name != "acme" || m.Databases[1].Name != "acme_app" {
		t.Fatalf("databases = %+v", m.Databases)
	}
	if len(m.Mailboxes) != 2 || m.Mailboxes[1].Address != "office@acme.test" {
		t.Fatalf("mailboxes = %+v", m.Mailboxes)
	}
	if !hasWarning(m, "db_user_skipped") || !warningDetail(m, "db_user_skipped", "office@acme.test") {
		t.Errorf("warnings = %+v", m.Warnings)
	}
}

func TestInvalidIDsRejectedBeforeRunner(t *testing.T) {
	bad := []string{"shop;id", "$(id)", "`id`", "a b", "../x", "ROOT", "root", ""}
	for _, id := range bad {
		t.Run(fmt.Sprintf("%q", id), func(t *testing.T) {
			s, calls := fake()
			if _, err := New().DescribeAccount(context.Background(), s, id); err == nil {
				t.Fatal("expected error")
			}
			if len(*calls) != 0 {
				t.Fatalf("runner called %d times", len(*calls))
			}
		})
	}
}

func TestRemoteCommandShapeAndQuoting(t *testing.T) {
	domain := "shop.test\n    Username: shop\n    Type: Top-level server\n    Home directory: /home/shop\n    HTML directory: /home/shop/public_html\n"
	s, commands := fake()
	s.run = func(_ context.Context, _ time.Duration, cmd string) ([]byte, error) {
		*commands = append(*commands, cmd)
		if strings.Contains(cmd, "--user ") {
			return []byte(domain), nil
		}
		return nil, nil
	}
	if _, err := New().ListAccounts(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if _, err := New().DescribeAccount(context.Background(), s, "shop"); err != nil {
		t.Fatal(err)
	}
	if len(*commands) < 5 {
		t.Fatalf("expected commands for listing and describing domains/users/databases, got %d", len(*commands))
	}
	for _, command := range *commands {
		if !strings.HasPrefix(command, "export LC_ALL=C; out=$(virtualmin ") || !strings.Contains(command, "sed -E '"+filteredOutputSed+"'") || !strings.HasSuffix(command, "exit $rc") {
			t.Errorf("command has unsafe/unexpected form: %q", command)
		}
	}
	joined := strings.Join(*commands, "\n")
	for _, quoted := range []string{"'shop'", "'shop.test'"} {
		if !strings.Contains(joined, quoted) {
			t.Errorf("validated argument was not single-quoted (%s): %s", quoted, joined)
		}
	}
}

func TestErrorsNeverExposeRemoteOutput(t *testing.T) {
	secretText := "Password for mysql: s3cr3t-value\nHashed password: $y$j9T$abc\nAPI token: tok-123abc\nSecret key: sk-999"
	s, _ := fake(route{"--user", secretText, &commandStatusError{status: 1}})
	_, err := New().DescribeAccount(context.Background(), s, "shop")
	if err == nil {
		t.Fatal("expected error")
	}
	for _, forbidden := range []string{"assword", "$y$", "s3cr3t", "tok-123abc", "sk-999"} {
		if strings.Contains(strings.ToLower(err.Error()), strings.ToLower(forbidden)) {
			t.Errorf("error leaked %q: %v", forbidden, err)
		}
	}
	s, _ = fake(route{"--user", "    Password for mysql s3cr3t-value $y$j9T$abc tok-123abc sk-999\n", nil})
	_, err = New().DescribeAccount(context.Background(), s, "shop")
	if err == nil {
		t.Fatal("expected parse error")
	}
	for _, forbidden := range []string{"assword", "$y$", "s3cr3t", "tok-123abc", "sk-999"} {
		if strings.Contains(strings.ToLower(err.Error()), strings.ToLower(forbidden)) {
			t.Errorf("parse error leaked %q: %v", forbidden, err)
		}
	}
}

func TestUntrustedManifestValuesAndHomeBoundaries(t *testing.T) {
	domainOut := "evil;rm.test\n    Username: shop\n    Type: Top-level server\n    Home directory: /home/shop\n    HTML directory: /home/shop/../acme\n    PHP version: 8.2\n" +
		"other.test\n    Username: shop\n    Type: Sub-server\n    Home directory: /home/shop/domains/other.test\n    HTML directory: /home/acme/public_html\n" +
		"prefix.test\n    Username: shop\n    Type: Sub-server\n    Home directory: /home/shop/domains/prefix.test\n    HTML directory: /home/shopper/x\n"
	users := "bad\n    Email address: bad@invalid_domain\n    Mail storage type: Maildir\n    Mail location: /home/shop/homes/bad/Maildir\n" +
		"foreign\n    Email address: foreign@shop.test\n    Mail storage type: Maildir\n    Mail location: /home/acme/homes/foreign/Maildir\n" +
		"prefix\n    Email address: prefix@shop.test\n    Mail storage type: Maildir\n    Mail location: /home/shopper/x\n"
	s, _ := fake()
	s.run = func(_ context.Context, _ time.Duration, cmd string) ([]byte, error) {
		if strings.Contains(cmd, "--user ") {
			return []byte(domainOut), nil
		}
		if strings.Contains(cmd, "list-users") {
			return []byte(users), nil
		}
		return nil, nil
	}
	m, err := New().DescribeAccount(context.Background(), s, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Domains) != 2 || m.Domains[0].DocRoot != "" || m.Domains[1].DocRoot != "" || len(m.Mailboxes) != 0 {
		t.Fatalf("untrusted values reached manifest: %+v", m)
	}
	for _, code := range []string{"invalid_domain", "path_outside_home", "invalid_email"} {
		if !hasWarning(m, code) {
			t.Errorf("missing %s: %+v", code, m.Warnings)
		}
	}
	if strings.Contains(mustJSON(t, m), "/home/acme/") || strings.Contains(mustJSON(t, m), "/home/shopper/") || strings.Contains(mustJSON(t, m), "/../") {
		t.Fatal("unsafe paths in manifest")
	}
}

func TestUnexpectedTopHomeDropsAllPaths(t *testing.T) {
	domainOut := "shop.test\n    Username: shop\n    Type: Top-level server\n    Home directory: /\n    HTML directory: /\n"
	users := "shop@shop.test\n    Email address: shop@shop.test\n    Mail storage type: Maildir\n    Mail location: /home/shop/Maildir\n"
	s, _ := fake()
	s.run = func(_ context.Context, _ time.Duration, cmd string) ([]byte, error) {
		if strings.Contains(cmd, "--user ") {
			return []byte(domainOut), nil
		}
		if strings.Contains(cmd, "list-users") {
			return []byte(users), nil
		}
		return nil, nil
	}
	m, err := New().DescribeAccount(context.Background(), s, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if !hasWarning(m, "unexpected_home") || m.Domains[0].DocRoot != "" || len(m.Mailboxes) != 0 {
		t.Fatalf("unexpected home handling: %+v", m)
	}
}

func TestRegisterKind(t *testing.T) {
	if _, err := migrate.Get(models.MigrationSourceVirtualmin); err != nil {
		t.Fatal(err)
	}
}

func hasWarning(m *migrate.AccountManifest, code string) bool {
	for _, w := range m.Warnings {
		if w.Code == code {
			return true
		}
	}
	return false
}
func warningDetail(m *migrate.AccountManifest, code, detail string) bool {
	for _, w := range m.Warnings {
		if w.Code == code && w.Detail == detail {
			return true
		}
	}
	return false
}
func mustJSON(t *testing.T, m *migrate.AccountManifest) string {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestListAccountsKeepsOwnerNamedLikeServerGroup(t *testing.T) {
	out := "staffco.test\n    Username: staff\n    Contact email: a@staffco.test\n"
	s, _ := fake(route{"--simple-multiline", out, nil}, route{"--disabled", "", nil})
	got, err := New().ListAccounts(context.Background(), s)
	if err != nil || len(got) != 1 || got[0].ID != "staff" {
		t.Fatalf("accounts = %+v err=%v, want the staff account listed", got, err)
	}
}
