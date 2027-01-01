package plesk

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate/cpanel"
)

func TestLooksLikePleskSubscription(t *testing.T) {
	ok := []string{"example-b.co.il", "example.com", "a.b-c_d.net"}
	bad := []string{"", "bad;rm -rf", "a b", "x`whoami`", "'; DROP", "a/b"}
	for _, s := range ok {
		if !looksLikePleskSubscription(s) {
			t.Errorf("expected %q valid", s)
		}
	}
	for _, s := range bad {
		if looksLikePleskSubscription(s) {
			t.Errorf("expected %q rejected", s)
		}
	}
}

func TestPleskSlug(t *testing.T) {
	if got := pleskSlug("Example-B.CO.il"); got != "example_b_co_il" {
		t.Errorf("slug = %q, want example_b_co_il", got)
	}
}

func TestRemoveRemote_Allowlist(t *testing.T) {
	d := New()
	var command string
	s := &session{execFn: func(_ context.Context, _ time.Duration, cmd string) ([]byte, error) { command = cmd; return nil, nil }}
	// Refuses anything not under /tmp/cpmove-*, or with traversal.
	for _, bad := range []string{"/tmp/cpmove-a b", "/tmp/cpmove-$(id)", "/tmp/cpmove-x;id", "/tmp/cpmove-../x", "/tmp/other", "/tmp/cpmove-", "/etc/passwd"} {
		if err := d.RemoveRemote(context.Background(), s, bad); err == nil {
			t.Errorf("RemoveRemote(%q) should be refused", bad)
		}
	}
	if err := d.RemoveRemote(context.Background(), s, "/tmp/cpmove-example_com.tar.gz"); err != nil {
		t.Errorf("valid cpmove path refused: %v", err)
	}
	if command != "rm -f -- '/tmp/cpmove-example_com.tar.gz'" {
		t.Errorf("RemoveRemote command = %q", command)
	}
	if err := d.RemoveRemote(context.Background(), s, "/tmp/cpmove-Ab3xY9kQ2z"); err != nil {
		t.Fatalf("unique cpmove path refused: %v", err)
	}
	if command != "rm -f -- '/tmp/cpmove-Ab3xY9kQ2z'" {
		t.Errorf("unique RemoveRemote command = %q", command)
	}
}

func TestBackupUser_ReturnsLastLinePath(t *testing.T) {
	d := New()
	// The synthesis script echoes the tarball path on its last line; any
	// preceding WARN lines on stdout must be ignored.
	s := fixtureSession(map[string]string{
		"cpmove-": "WARN: mysqldump skipped\n/tmp/cpmove-example_com.tar.gz\n",
	})
	path, err := d.BackupUser(context.Background(), s, "example.com")
	if err != nil {
		t.Fatalf("BackupUser: %v", err)
	}
	if path != "/tmp/cpmove-example_com.tar.gz" {
		t.Errorf("path = %q, want the last-line tarball path", path)
	}
}

func TestBackupUser_RejectsBadSubscription(t *testing.T) {
	d := New()
	s := fixtureSession(map[string]string{})
	if _, err := d.BackupUser(context.Background(), s, "bad; rm -rf /"); err == nil {
		t.Error("BackupUser must reject a shell-unsafe subscription name")
	}
}

func captureBackupScript(t *testing.T, sub string) string {
	t.Helper()
	var captured string
	s := &session{execFn: func(_ context.Context, _ time.Duration, cmd string) ([]byte, error) {
		captured = cmd
		return []byte("/tmp/cpmove-Ab3xY9kQ2z\n"), nil
	}}
	if _, err := New().BackupUser(context.Background(), s, sub); err != nil {
		t.Fatalf("BackupUser: %v", err)
	}
	if b, err := exec.Command("bash", "-n", "-c", captured).CombinedOutput(); err != nil {
		t.Fatalf("bash -n: %v\n%s", err, b)
	}
	return captured
}

// The synthesis script, run for real against a stub `plesk` CLI: the cpmove
// carries the owner's contact email under cp/<slug>, and each domain's PHP
// version as cPanel userdata/<domain> `phpversion: X.Y`, read from the
// plesk-phpXY-* handler id. A domain on an OS-vendor handler (fpm) gets no
// file, and being the LAST domain must not abort the script under set -e.
func TestBackupUser_ScriptCarriesContactEmailAndPHPVersion(t *testing.T) {
	for _, tool := range []string{"bash", "tar", "sed"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available", tool)
		}
	}
	sub := fmt.Sprintf("jt%d.example", time.Now().UnixNano()%1_000_000_000)
	slug := pleskSlug(sub)
	oldWork := "/tmp/jabali-migrate-plesk-" + slug
	if err := os.Mkdir(oldWork, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(oldWork) })

	captured := captureBackupScript(t, sub)
	bin := t.TempDir()
	docroot := t.TempDir()
	realTar, err := exec.LookPath("tar")
	if err != nil {
		t.Skipf("tar not available: %v", err)
	}
	tarLog := filepath.Join(bin, "tar-args.log")
	tarWrapper := `#!/bin/sh
printf '%s\n' "$@" >> "$TAR_ARGS_LOG"
exec "$REAL_TAR" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "tar"), []byte(tarWrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	stub := `#!/bin/sh
q="$3"
case "$q" in
  *c.email*) echo "owner@example.net" ;;
  *"SELECT name FROM domains"*) echo "$SUB_A"; echo "shop.$SUB_A" ;;
  *www_root*) echo "$DOCROOT" ;;
  *php_handler_id*) case "$q" in *"'shop."*) echo "fpm" ;; *) echo "plesk-php83-fpm" ;; esac ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "plesk"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", captured)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "SUB_A="+sub, "DOCROOT="+docroot, "REAL_TAR="+realTar, "TAR_ARGS_LOG="+tarLog)
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, b)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	out := lines[len(lines)-1]
	if !strings.HasPrefix(out, "/tmp/cpmove-") {
		t.Fatalf("unexpected output path %q", out)
	}
	t.Cleanup(func() { _ = os.Remove(out) })
	workDir, outputFile := loggedTarPaths(t, tarLog)
	if workDir == oldWork {
		t.Fatalf("tar work folder %q is the seeded fixed folder", workDir)
	}
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Fatalf("logged work folder still exists: %q (err %v)", workDir, err)
	}
	if _, err := os.Stat(oldWork); err != nil {
		t.Fatalf("seeded old fixed folder no longer exists: %v", err)
	}
	if entries, err := os.ReadDir(oldWork); err != nil || len(entries) != 0 {
		t.Fatalf("seeded folder changed: entries=%v err=%v", entries, err)
	}
	if out != outputFile {
		t.Fatalf("echoed output path = %q, logged output file = %q", out, outputFile)
	}
	info, err := os.Stat(outputFile)
	if err != nil {
		t.Fatalf("stat output: %v", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("output mode = %v, want regular 0600", info.Mode())
	}

	x := t.TempDir()
	if err := migrate.ExtractTarGz(out, x); err != nil {
		t.Fatalf("ExtractTarGz: %v", err)
	}
	parsed, err := cpanel.ParseTarball(out, t.TempDir())
	if err != nil {
		t.Fatalf("ParseTarball: %v", err)
	}
	if parsed.SourceUser != slug {
		t.Errorf("parsed SourceUser = %q, want %q", parsed.SourceUser, slug)
	}
	root := filepath.Join(x, "cpmove-"+slug)
	if b, _ := os.ReadFile(filepath.Join(root, "cp", slug)); !strings.Contains(string(b), "CONTACTEMAIL=owner@example.net") {
		t.Errorf("cp/%s = %q, want the owner's CONTACTEMAIL", slug, b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "userdata", sub)); string(b) != "phpversion: 8.3\n" {
		t.Errorf("userdata/%s = %q, want \"phpversion: 8.3\\n\"", sub, b)
	}
	if _, err := os.Stat(filepath.Join(root, "userdata", "shop."+sub)); err == nil {
		t.Error("a domain on the OS-vendor handler got a userdata PHP version")
	}
}

func TestBackupUser_MaildirsAcrossSubscriptionDomains(t *testing.T) {
	const sub = "main.example"
	root := t.TempDir()
	oldRoot := pleskMailnamesRoot
	pleskMailnamesRoot = root
	t.Cleanup(func() { pleskMailnamesRoot = oldRoot })

	for _, path := range []string{
		sub + "/info", "second.example/sales", "second.example/old",
		// Give invalid names real directories so the existence check alone
		// can't filter them out (../x resolves to <root>/x).
		"x", sub + "/a/b", sub + `/a\b`, sub + "/a..b", sub,
	} {
		if err := os.MkdirAll(filepath.Join(root, path, "Maildir"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	script := captureBackupScript(t, sub)
	bin := t.TempDir()
	stub := `#!/bin/sh
case "$3" in
  *"SELECT name FROM domains"*"webspace_id="*) printf '%s\n' "$SUB_A" second.example ;;
  "SELECT m.mail_name FROM mail m JOIN domains d ON m.dom_id=d.id WHERE d.name="*)
    case "$3" in
      *"'$SUB_A'") printf '%s\n' info ../x a/b 'a\b' a..b '' ;;
      *"'second.example'") printf '%s\n' sales ghost ;;
    esac ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "plesk"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "SUB_A="+sub)
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, b)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	out := lines[len(lines)-1]
	if !remoteCpmovePath.MatchString(out) {
		t.Fatalf("unexpected output path %q", out)
	}
	t.Cleanup(func() { _ = os.Remove(out) })
	x := t.TempDir()
	if err := migrate.ExtractTarGz(out, x); err != nil {
		t.Fatalf("ExtractTarGz: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(x, "cpmove-"+pleskSlug(sub), "mail-paths.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := "info@" + sub + "\t" + root + "/" + sub + "/info/Maildir\n" +
		"sales@second.example\t" + root + "/second.example/sales/Maildir\n"
	if string(got) != want {
		t.Errorf("mail-paths.txt = %q, want %q", got, want)
	}
}

// pullCaller is the method set migrate_pull_cmd.go's pullPlesk relies on.
// This compile-time assertion catches a signature drift in BackupUser /
// PullFile / RemoveRemote before it breaks the pull command's build.
type pullCaller interface {
	BackupUser(ctx context.Context, raw interface{}, account string) (string, error)
	PullFile(ctx context.Context, raw interface{}, remotePath, localPath string) (int64, error)
	RemoveRemote(ctx context.Context, raw interface{}, path string) error
}

var _ pullCaller = (*Discoverer)(nil)

// GH #429 follow-up: the synthesis script must bundle the subscription
// sysuser's crontab as a TOP-LEVEL `cron` file (cPanel full-backup-wizard
// layout — that's what cpanel.ParseTarball classifies into CronFiles), and
// must drop the file again when the crontab is empty so the import stage
// never sees a zero-byte cron area.
func TestBackupUser_ScriptBundlesSysuserCrontab(t *testing.T) {
	d := New()
	var captured string
	s := &session{execFn: func(_ context.Context, _ time.Duration, cmd string) ([]byte, error) {
		captured = cmd
		return []byte("/tmp/cpmove-example_com.tar.gz\n"), nil
	}}
	if _, err := d.BackupUser(context.Background(), s, "example.com"); err != nil {
		t.Fatalf("BackupUser: %v", err)
	}
	for _, want := range []string{
		"umask 077", `trap cleanup EXIT`, `mktemp -d /tmp/jabali-migrate-plesk-XXXXXXXXXX`, `mktemp /tmp/cpmove-XXXXXXXXXX`,
		"sys_users",                       // sysuser resolved from psa, not guessed
		`crontab -l -u "$SYSUSER"`,        // real crontab read
		`"$TMP/cpmove-$SLUG/cron"`,        // top-level cron FILE inside the cpmove
		`[ -s "$TMP/cpmove-$SLUG/cron" ]`, // empty crontab -> file removed
	} {
		if !strings.Contains(captured, want) {
			t.Errorf("synthesis script missing %q", want)
		}
	}
	// The cron section must run BEFORE the tar step, or the file never
	// lands in the bundle.
	if strings.Index(captured, `crontab -l`) > strings.Index(captured, `tar -czf`) {
		t.Error("cron section must precede the tar step")
	}
}

func TestBackupUser_FailedCommandCleansPrivatePaths(t *testing.T) {
	for _, tool := range []string{"bash", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available", tool)
		}
	}
	realTar, err := exec.LookPath("tar")
	if err != nil {
		t.Skipf("tar not available: %v", err)
	}
	var script string
	s := &session{execFn: func(_ context.Context, _ time.Duration, cmd string) ([]byte, error) {
		script = cmd
		return []byte("/tmp/cpmove-Ab3xY9kQ2z\n"), nil
	}}
	if _, err := New().BackupUser(context.Background(), s, "cleanup.example"); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	tarLog := filepath.Join(bin, "tar-args.log")
	tarWrapper := `#!/bin/sh
printf '%s\n' "$@" >> "$TAR_ARGS_LOG"
exit 1
`
	if err := os.WriteFile(filepath.Join(bin, "tar"), []byte(tarWrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "plesk"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "REAL_TAR="+realTar, "TAR_ARGS_LOG="+tarLog)
	if b, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("expected tar failure, output %s", b)
	}
	workDir, outputFile := loggedTarPaths(t, tarLog)
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Fatalf("logged work folder leaked: %q (err %v)", workDir, err)
	}
	if _, err := os.Stat(outputFile); !os.IsNotExist(err) {
		t.Fatalf("logged output file leaked: %q (err %v)", outputFile, err)
	}
}

func loggedTarPaths(t *testing.T, logPath string) (workDir, outputFile string) {
	t.Helper()
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read tar argument log: %v", err)
	}
	args := strings.Split(strings.TrimSpace(string(b)), "\n")
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "-C":
			workDir = args[i+1]
		case "-czf":
			outputFile = args[i+1]
		}
	}
	if workDir == "" || outputFile == "" {
		t.Fatalf("tar argument log missing -C or -czf values: %q", args)
	}
	return workDir, outputFile
}
