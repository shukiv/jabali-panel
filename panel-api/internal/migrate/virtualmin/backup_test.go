package virtualmin

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate"
)

func fixtureText(t *testing.T, name string) string {
	t.Helper()
	b, e := os.ReadFile(filepath.Join("testdata", name))
	if e != nil {
		t.Fatal("fixture unavailable")
	}
	return string(b)
}

type backupFake struct {
	outputs         []byte
	err             error
	commands        []string
	stdinCmd, stdin string
}

func (f *backupFake) run(_ context.Context, _ time.Duration, cmd string) ([]byte, error) {
	f.commands = append(f.commands, cmd)
	switch {
	case strings.Contains(cmd, "list-domains --user"):
		return []byte(fixtureTextTest("list-domains-user-shop.txt")), nil
	case strings.Contains(cmd, "list-users --domain 'shop.test'"):
		return []byte(fixtureTextTest("list-users-shop.test.txt")), nil
	case strings.Contains(cmd, "list-users --domain 'blog.test'"):
		return []byte(fixtureTextTest("list-users-blog.test.txt")), nil
	case strings.Contains(cmd, "list-databases --domain 'shop.test'"):
		return []byte(fixtureTextTest("list-databases-shop.test.txt")), nil
	case strings.Contains(cmd, "list-databases --domain 'blog.test'"):
		return []byte(fixtureTextTest("list-databases-blog.test.txt")), nil
	case strings.Contains(cmd, "list-aliases --domain 'shop.test'"):
		return []byte(fixtureTextTest("list-aliases-shop.test.txt")), nil
	case strings.Contains(cmd, "list-aliases --domain 'blog.test'"):
		return []byte(fixtureTextTest("list-aliases-blog.test.txt")), nil
	}
	return f.outputs, f.err
}
func fixtureTextTest(n string) string {
	b, _ := os.ReadFile(filepath.Join("testdata", n))
	return string(b)
}
func (f *backupFake) stdinRun(_ context.Context, _ time.Duration, cmd, input string) ([]byte, error) {
	f.stdinCmd, f.stdin = cmd, input
	return f.outputs, f.err
}
func newBackupSession(f *backupFake) *session { return &session{run: f.run, runStdin: f.stdinRun} }

func TestBackupPlanFixtures(t *testing.T) {
	f := &backupFake{}
	p, e := collectBackupPlan(context.Background(), newBackupSession(f), "shop")
	if e != nil {
		t.Fatal("collect plan")
	}
	if len(p.domains) != 2 || p.domains[0].name != "shop.test" || p.domains[1].name != "blog.test" {
		t.Fatalf("unexpected domains")
	}
	if len(p.aliases) != 1 || p.aliases[0].name != "shop-alias.test" || p.aliases[0].real != "shop.test" {
		t.Fatalf("unexpected aliases")
	}
	if p.domains[0].id != "179769594437787" || p.domains[1].id != "179769599239746" {
		t.Fatal("unexpected domain ids")
	}
	if p.domains[0].docroot != "/home/shop/public_html" || p.domains[1].docroot != "/home/shop/domains/blog.test/public_html" {
		t.Fatal("unexpected docroots")
	}
	if p.domains[0].cert == "" || p.domains[0].key == "" || len(p.dbs) != 2 || len(p.shadows) != 2 {
		t.Fatalf("unexpected SSL, database, or mailbox plan")
	}
	if p.shadows[0].unix != "info@shop.test" || p.shadows[0].local != "info" {
		t.Fatal("mailbox identity was not preserved")
	}
	if !p.owners["shop@shop.test"] {
		t.Fatal("owner address missing")
	}
	found := false
	for _, fw := range p.forwarders {
		if fw.address == "orders@shop.test" && strings.Join(fw.targets, ",") == "info@shop.test" {
			found = true
		}
	}
	if !found {
		t.Fatal("forwarder missing")
	}
	for _, fw := range p.forwarders {
		if roleAlias(strings.Split(fw.address, "@")[0]) {
			t.Fatal("role alias kept")
		}
	}
}

func TestBackupScriptShape(t *testing.T) {
	f := &backupFake{}
	p, e := collectBackupPlan(context.Background(), newBackupSession(f), "shop")
	if e != nil {
		t.Fatal("collect plan")
	}
	script := renderBackupScript(p)
	for _, s := range []string{"umask 077\nTMP=\"\"; OUT=\"\"", "trap cleanup EXIT", "main </dev/null", "echo \"$OUT\"", "runuser -u \"$U\" -- head -c", "/etc/shadow"} {
		if !strings.Contains(script, s) {
			t.Errorf("script missing expected section %q", s)
		}
	}
	if !strings.Contains(script, `|| rm -f "$ROOT/homedir/.ssh/authorized_keys"`) || !strings.Contains(script, `[ -s "$ROOT/homedir/.ssh/authorized_keys" ] || rm -f`) || !strings.Contains(script, `rmdir "$ROOT/homedir/.ssh"`) {
		t.Fatal("authorized_keys cleanup is incomplete")
	}
	for _, s := range []string{`stat -c %u`, `& 022`, `[ ! -L "$D" ]`, `timeout 30 head -c 1048576 -- "$P"`, `printf 'db_user_hash_unavailable\t%s\n'`} {
		if !strings.Contains(script, s) {
			t.Errorf("script missing expected section %q", s)
		}
	}
	if strings.Count(script, "/tmp/") != 2 || strings.Contains(script, "virtualmin ") || strings.Contains(script, "plainpass") || strings.Contains(script, "/etc/webmin") || strings.Contains(script, "/var/webmin") {
		t.Fatal("script contains a forbidden path or command")
	}
	if i := strings.Index(script, "echo \"$OUT\""); i < 0 || strings.TrimSpace(script[i+len("echo \"$OUT\""):]) != "}\nmain </dev/null" {
		t.Fatal("archive output is not the final command")
	}
	bash, e := exec.LookPath("bash")
	if e != nil {
		t.Skip("bash unavailable")
	}
	cmd := exec.Command(bash, "-n")
	cmd.Stdin = bytes.NewBufferString(script)
	if out, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("bash syntax check failed: %s", string(out))
	}
}

func TestBackupScriptVariablesResolveToPlanValues(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	f := &backupFake{}
	p, err := collectBackupPlan(context.Background(), newBackupSession(f), "shop")
	if err != nil {
		t.Fatal("collect plan")
	}
	var lines []string
	decl := regexp.MustCompile(`^V[0-9]+=`)
	for _, line := range strings.Split(renderBackupScript(p), "\n") {
		if decl.MatchString(line) || strings.HasPrefix(line, "U=") {
			lines = append(lines, line)
		}
	}
	lines = append(lines, `printf "%s %s" "$U" "$PRIMARY"`)
	cmd := exec.Command(bash, "-c", strings.Join(lines, "\n"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal("could not evaluate script variables")
	}
	if string(out) != "shop shop.test" {
		t.Fatalf("script variables resolved to %q", string(out))
	}
}

func TestRenderSSLGuardedReads(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	for _, tc := range []struct {
		name       string
		keySymlink bool
		keyMissing bool
		denyRoot   string
		wantSSL    bool
	}{
		{name: "complete pair", wantSSL: true},
		{name: "symlink key", keySymlink: true},
		{name: "missing key", keyMissing: true},
		{name: "untrusted uid", denyRoot: "uid"},
		{name: "group writable domain", denyRoot: "mode"},
		{name: "symlink domain", denyRoot: "symlink"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, "root")
			if err := os.MkdirAll(root, 0700); err != nil {
				t.Fatal("create test root")
			}
			sslBase := filepath.Join(base, "ssl")
			if err := os.Mkdir(sslBase, 0700); err != nil {
				t.Fatal("create SSL base")
			}
			idDir := filepath.Join(sslBase, "id")
			if err := os.Mkdir(idDir, 0700); err != nil {
				t.Fatal("create SSL id dir")
			}
			cert := filepath.Join(idDir, "ssl.cert")
			key := filepath.Join(idDir, "ssl.key")
			certPEM := "-----BEGIN " + "CERTIFICATE-----\nCERT\n-----END " + "CERTIFICATE-----"
			if err := os.WriteFile(cert, []byte(certPEM), 0600); err != nil {
				t.Fatal("write test certificate")
			}
			if !tc.keyMissing {
				keyPEM := "-----BEGIN " + "PRIVATE KEY-----\nKEY\n-----END " + "PRIVATE KEY-----"
				if err := os.WriteFile(key, []byte(keyPEM), 0600); err != nil {
					t.Fatal("write test key")
				}
			}
			if tc.keySymlink {
				link := filepath.Join(base, "key-link.pem")
				if err := os.Symlink(key, link); err != nil {
					t.Fatal("create test symlink")
				}
				key = link
			}
			trustedUID := strconv.Itoa(os.Getuid())
			if tc.denyRoot == "uid" {
				trustedUID = "4294967294"
			}
			if tc.denyRoot == "mode" {
				if err := os.Chmod(idDir, 0770); err != nil {
					t.Fatal("make SSL id dir group writable")
				}
			}
			if tc.denyRoot == "symlink" {
				realDir := filepath.Join(sslBase, "real-id")
				if err := os.Rename(idDir, realDir); err != nil {
					t.Fatal("move SSL id dir")
				}
				idDir = filepath.Join(sslBase, "id")
				if err := os.Symlink(realDir, idDir); err != nil {
					t.Fatal("symlink SSL id dir")
				}
				cert = filepath.Join(idDir, "ssl.cert")
				key = filepath.Join(idDir, "ssl.key")
			}
			prefix := "set -e\nROOT=" + shellSingleQuote(root) + "\nU='shop'\nDOMAIN='shop.test'\nCERT=" + shellSingleQuote(cert) + "\nKEY=" + shellSingleQuote(key) + "\n"
			cmd := exec.Command(bash, "-c", prefix+renderSSL("DOMAIN", "CERT", "KEY", "", true, true, true, sslBase, trustedUID))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("SSL render failed: %s", string(out))
			}
			tlsDir := filepath.Join(root, "apache_tls", "shop.test")
			if tc.wantSSL {
				combined, err := os.ReadFile(filepath.Join(tlsDir, "combined"))
				if err != nil || !strings.Contains(string(combined), "-----BEGIN "+"CERTIFICATE-----") || !strings.Contains(string(combined), "-----BEGIN "+"PRIVATE KEY-----") {
					t.Fatal("combined TLS file was incomplete")
				}
			} else {
				if _, err := os.Stat(tlsDir); !os.IsNotExist(err) {
					t.Fatal("incomplete TLS directory remained")
				}
				notes, err := os.ReadFile(filepath.Join(root, "notes.txt"))
				if err != nil || string(notes) != "ssl_skipped\tshop.test\n" {
					t.Fatal("SSL skip note was missing")
				}
			}
		})
	}
}

func TestPostgresSkippedDetailsAreValidated(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"valid_db", "valid_db"},
		{"bad\tdb", ""},
		{"bad\ndb", ""},
	} {
		if got := postgresSkippedDetail(tc.name); got != tc.want {
			t.Errorf("postgresSkippedDetail(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestBackupInvalidAccountDoesNotRun(t *testing.T) {
	for _, name := range []string{"root", "../x", "a b"} {
		f := &backupFake{}
		if _, e := New().BackupUser(context.Background(), newBackupSession(f), name); e == nil || len(f.commands) != 0 {
			t.Fatalf("invalid account %q was run", name)
		}
	}
}

func TestBackupUserOutputAndExitCodes(t *testing.T) {
	for _, tc := range []struct {
		out  string
		err  error
		want string
	}{{"prefix\n/tmp/cpmove-AbCdEf1234\n", nil, "/tmp/cpmove-AbCdEf1234"}, {"secret garbage\n", nil, "the source returned no archive path"}, {"", &commandStatusError{21}, "the source database server refused root access over its socket"}, {"", &commandStatusError{22}, "a database dump failed on the source"}, {"", errors.New("failure"), "the export on the source failed (exit 1)"}} {
		f := &backupFake{outputs: []byte(tc.out), err: tc.err}
		got, e := New().BackupUser(context.Background(), newBackupSession(f), "shop")
		if tc.want == "/tmp/cpmove-AbCdEf1234" {
			if e != nil || got != tc.want {
				t.Fatalf("valid archive path rejected")
			}
		} else if e == nil || e.Error() != tc.want || strings.Contains(e.Error(), "secret garbage") {
			t.Fatalf("unexpected backup error")
		}
		if f.stdinCmd != "/bin/bash -s" || !strings.Contains(f.stdin, "main </dev/null") {
			t.Fatal("script was not sent on stdin")
		}
	}
}

func TestBackupRemotePathAllowlist(t *testing.T) {
	for _, p := range []string{"/tmp/cpmove-AbCdEf1234", "/tmp/cpmove-../x", "/tmp/cpmove-a b", "/etc/passwd", "/tmp/cpmove-", "/tmp/cpmove-abc"} {
		f := &backupFake{}
		err := New().RemoveRemote(context.Background(), newBackupSession(f), p)
		accepted := p == "/tmp/cpmove-AbCdEf1234"
		if accepted != (err == nil) {
			t.Errorf("RemoveRemote allowlist mismatch for %q", p)
		}
		f = &backupFake{}
		_, err = New().PullFile(context.Background(), newBackupSession(f), p, "/tmp/local")
		if accepted && err != nil && strings.Contains(err.Error(), "invalid remote path") {
			t.Errorf("PullFile refused allowed path %q", p)
		}
		if !accepted && (err == nil || !strings.Contains(err.Error(), "invalid remote path")) {
			t.Errorf("PullFile accepted invalid path %q", p)
		}
	}
}

var _ migrate.Session = (*session)(nil)
