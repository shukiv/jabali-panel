package commands

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// cloneConfigExec stubs execCommandContext for the clone's wp-config.php write.
// A systemd-run command runs here, as the test user, without the wrapper; a
// root-side chown or chmod is recorded and skipped. It returns the recorded
// calls.
func cloneConfigExec(t *testing.T) func() []string {
	t.Helper()
	var calls []string
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "systemd-run" {
			for i, a := range args {
				if strings.HasPrefix(a, "--description=") && i+1 < len(args) {
					return exec.CommandContext(ctx, args[i+1], args[i+2:]...)
				}
			}
			t.Fatalf("systemd-run without a command: %v", args)
		}
		calls = append(calls, name+" "+strings.Join(args, " "))
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { execCommandContext = prev })
	return func() []string { return calls }
}

// cloneTestAccount returns the test user's name, which the tenant tree is laid
// out under: the owner lookup needs a real account.
func cloneTestAccount(t *testing.T) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Skipf("current user: %v", err)
	}
	if !usernameRegex.MatchString(u.Username) {
		t.Skipf("test user %q is not a valid account name", u.Username)
	}
	if _, err := user.LookupGroup("www-data"); err != nil {
		t.Skip("no www-data group on this host")
	}
	return u.Username
}

// wp-config.php in the clone's docroot is the account's file. When it is a link
// to a file outside the account's home, the write must refuse it: the link
// target keeps its content, mode and owner, and nothing runs a root chown or
// chmod on the path.
func TestWriteClonedWPConfig_RefusesLinkOutOfHome(t *testing.T) {
	account := cloneTestAccount(t)
	calls := cloneConfigExec(t)
	home := useTenantHomeRoot(t, account)

	target := filepath.Join(t.TempDir(), "outside.conf")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(home, "domains", "example.com", "public_html", "wp-config.php")
	if err := os.Symlink(target, configPath); err != nil {
		t.Fatal(err)
	}

	if err := writeClonedWPConfig(account, configPath, "<?php // clone\n"); err == nil {
		t.Error("writeClonedWPConfig wrote through a link to a file outside the home")
	}

	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Errorf("link target content changed: %q", b)
	}
	after, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if after.Mode() != before.Mode() {
		t.Errorf("link target mode changed: %v -> %v", before.Mode(), after.Mode())
	}
	bs, as := before.Sys().(*syscall.Stat_t), after.Sys().(*syscall.Stat_t)
	if bs.Uid != as.Uid || bs.Gid != as.Gid {
		t.Errorf("link target owner changed: %d:%d -> %d:%d", bs.Uid, bs.Gid, as.Uid, as.Gid)
	}
	for _, c := range calls() {
		if strings.HasPrefix(c, "chown ") || strings.HasPrefix(c, "chmod ") {
			t.Errorf("root-side %q by path", c)
		}
	}
}

// The write lands as the installer leaves wp-config.php: owner the account,
// group www-data, mode 0600 (the file holds the database password). Needs root
// to chown to www-data.
func TestWriteClonedWPConfig_WritesOwnerOnly(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to chown the file to www-data")
	}
	account := cloneTestAccount(t)
	cloneConfigExec(t)
	home := useTenantHomeRoot(t, account)
	configPath := filepath.Join(home, "domains", "example.com", "public_html", "wp-config.php")
	if err := os.WriteFile(configPath, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	const content = "<?php define( 'DB_PASSWORD', 'x' );\n"
	if err := writeClonedWPConfig(account, configPath, content); err != nil {
		t.Fatalf("writeClonedWPConfig: %v", err)
	}

	b, err := os.ReadFile(configPath)
	if err != nil || string(b) != content {
		t.Fatalf("content %q, %v", b, err)
	}
	fi, err := os.Lstat(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode() != 0o600 {
		t.Errorf("mode %v, want -rw-------", fi.Mode())
	}
	uid, gid, err := lookupOwnerIDs(account, "www-data")
	if err != nil {
		t.Fatal(err)
	}
	if st := fi.Sys().(*syscall.Stat_t); int(st.Uid) != uid || int(st.Gid) != gid {
		t.Errorf("owner %d:%d, want %d:%d", st.Uid, st.Gid, uid, gid)
	}
}
