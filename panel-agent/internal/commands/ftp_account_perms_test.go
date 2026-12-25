package commands

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
)

// recordFtpExec swaps execCommandContext for a recorder. getfacl prints aclOut;
// every other command succeeds silently.
func recordFtpExec(t *testing.T, aclOut string) *[]string {
	t.Helper()
	var calls []string
	orig := execCommandContext
	t.Cleanup(func() { execCommandContext = orig })
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if name == "getfacl" {
			return exec.CommandContext(ctx, "printf", "%s", aclOut)
		}
		return exec.CommandContext(ctx, "true")
	}
	return &calls
}

func TestFtpGrantACLDropsOther(t *testing.T) {
	calls := recordFtpExec(t, "")
	if aerr := ftpGrantACL(context.Background(), "/home/bob/ftp/printer", 1000000001, 1001, 1002); aerr != nil {
		t.Fatal(aerr)
	}
	if len(*calls) != 2 {
		t.Fatalf("want 2 setfacl calls, got %v", *calls)
	}
	for i, flag := range []string{"-R", "-dR"} {
		c := (*calls)[i]
		if !strings.Contains(c, " setfacl "+flag+" -m ") || !strings.Contains(c, "o::---") {
			t.Errorf("call %d = %q, want setfacl %s with o::---", i, c, flag)
		}
	}
}

func testScopeTenant(t *testing.T, gid int) (*ftpTenant, string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &ftpTenant{Username: "bob", UID: os.Getuid(), GID: gid, HomeDir: home}, home
}

func mustScope(t *testing.T, tenant *ftpTenant) *filesafe.Scope {
	t.Helper()
	s, err := filesafe.NewScope(tenant.Username, tenant.Username, []string{tenant.HomeDir})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestEnsureTenantOwnedDirPlainParentIs0750(t *testing.T) {
	tenant, home := testScopeTenant(t, os.Getgid())
	dir := filepath.Join(home, "files", "share")
	if aerr := ensureTenantOwnedDir(tenant, dir); aerr != nil {
		t.Fatal(aerr)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode(); got != os.ModeDir|0o750 {
		t.Fatalf("mode = %v, want drwxr-x---", got)
	}
}

// Under a setgid parent the new folder keeps the parent's group and setgid.
// The tenant gid is deliberately NOT the process gid, so only the parent's gid
// can be chowned to without root: no root-gated sub-test is needed.
func TestEnsureTenantOwnedDirSetgidParentKeepsGroup(t *testing.T) {
	tenant, home := testScopeTenant(t, os.Getgid()+4242)
	docroot := filepath.Join(home, "public_html")
	if err := os.Mkdir(docroot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(docroot, os.ModeSetgid|0o750); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(docroot, "uploads", "ftp")
	if aerr := ensureTenantOwnedDir(tenant, dir); aerr != nil {
		t.Fatal(aerr)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode(); got != os.ModeDir|os.ModeSetgid|0o750 {
		t.Fatalf("mode = %v, want 02750", got)
	}
	gid, _, ok := ftpScopeDirGroup(mustScope(t, tenant), dir)
	if !ok || gid != os.Getgid() {
		t.Fatalf("gid = %d ok=%v, want the parent's gid %d", gid, ok, os.Getgid())
	}
}

func TestEnsureTenantOwnedDirExistingFolderKeepsMode(t *testing.T) {
	tenant, home := testScopeTenant(t, os.Getgid())
	dir := filepath.Join(home, "old")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if aerr := ensureTenantOwnedDir(tenant, dir); aerr != nil {
		t.Fatal(aerr)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o755 {
		t.Fatalf("existing folder mode changed to %v", fi.Mode())
	}
}

// recordFtpFchown swaps the fchown seam for a recorder (no root needed).
func recordFtpFchown(t *testing.T) *[]int {
	t.Helper()
	var gids []int
	orig := ftpFchown
	t.Cleanup(func() { ftpFchown = orig })
	ftpFchown = func(fd, uid, gid int) error {
		if uid != -1 {
			t.Errorf("fchown uid = %d, want -1", uid)
		}
		gids = append(gids, gid)
		return nil
	}
	return &gids
}

func TestFtpConvergeACLTopFolderOnly(t *testing.T) {
	cases := []struct {
		name     string
		docroot  bool
		wantMode os.FileMode
		wantGIDs []int
	}{
		{"docroot", true, os.ModeDir | os.ModeSetgid | 0o750, []int{33}},
		{"plain", false, os.ModeDir | 0o750, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mp := t.TempDir()
			if err := os.Chmod(mp, 0o755); err != nil {
				t.Fatal(err)
			}
			calls := recordFtpExec(t, "other::r-x\n")
			gids := recordFtpFchown(t)
			if err := ftpConvergeACL(context.Background(), mp, 33, tc.docroot); err != nil {
				t.Fatal(err)
			}
			want := []string{
				"setfacl -m o::--- " + mp,
				"setfacl -d -m o::--- " + mp,
			}
			if strings.Join(*calls, "\n") != strings.Join(want, "\n") {
				t.Fatalf("commands:\n%s\nwant:\n%s", strings.Join(*calls, "\n"), strings.Join(want, "\n"))
			}
			for _, c := range *calls {
				for _, bad := range []string{" -R", " -dR", "find ", "chgrp "} {
					if strings.Contains(" "+c, bad) {
						t.Fatalf("recursive/path-walking command %q", c)
					}
				}
			}
			if fi, _ := os.Stat(mp); fi.Mode() != tc.wantMode {
				t.Fatalf("top mode = %v, want %v", fi.Mode(), tc.wantMode)
			}
			if fmt.Sprint(*gids) != fmt.Sprint(tc.wantGIDs) {
				t.Fatalf("fchown gids = %v, want %v", *gids, tc.wantGIDs)
			}
		})
	}
}

// A child directory that is a symlink to a file outside the tree must be left
// alone: the converge never reaches below the top folder.
func TestFtpConvergeACLIgnoresChildSymlink(t *testing.T) {
	mp := t.TempDir()
	outside := filepath.Join(t.TempDir(), "root-binary")
	if err := os.WriteFile(outside, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(mp, "sub")); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(outside)
	recordFtpExec(t, "other::r-x\n")
	recordFtpFchown(t)
	if err := ftpConvergeACL(context.Background(), mp, 33, true); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(outside)
	if after.Mode() != before.Mode() {
		t.Fatalf("outside file mode %v -> %v", before.Mode(), after.Mode())
	}
}

func TestFtpConvergeACLRefusesSymlinkMountpoint(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "mp")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	calls := recordFtpExec(t, "other::r-x\n")
	if err := ftpConvergeACL(context.Background(), link, 33, false); err == nil {
		t.Fatal("symlinked mountpoint must be refused")
	}
	if len(*calls) != 0 {
		t.Fatalf("commands ran on a symlink: %v", *calls)
	}
}

func TestFtpConvergeACLSkipAndReconverge(t *testing.T) {
	mp := t.TempDir()
	if err := os.Chmod(mp, 0o750); err != nil {
		t.Fatal(err)
	}
	// Converged: no other bits, default ACL has other::---.
	calls := recordFtpExec(t, "other::---\n")
	recordFtpFchown(t)
	if err := ftpConvergeACL(context.Background(), mp, 33, false); err != nil {
		t.Fatal(err)
	}
	for _, c := range *calls {
		if !strings.HasPrefix(c, "getfacl ") {
			t.Fatalf("converged folder ran %q", c)
		}
	}
	// Tenant removed the default ACL: exactly the two non-recursive setfacl calls.
	calls = recordFtpExec(t, "")
	if err := ftpConvergeACL(context.Background(), mp, 33, false); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"getfacl -d --omit-header " + mp,
		"setfacl -m o::--- " + mp,
		"setfacl -d -m o::--- " + mp,
	}
	if strings.Join(*calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("commands:\n%s", strings.Join(*calls, "\n"))
	}
}

// Under a docroot the skip also needs the web group and setgid.
func TestFtpConvergeACLDocrootSkipNeedsWebGroup(t *testing.T) {
	mp := t.TempDir()
	if err := os.Chmod(mp, 0o750); err != nil { // no setgid
		t.Fatal(err)
	}
	calls := recordFtpExec(t, "other::---\n")
	gids := recordFtpFchown(t)
	if err := ftpConvergeACL(context.Background(), mp, 33, true); err != nil {
		t.Fatal(err)
	}
	if len(*gids) != 1 || len(*calls) != 2 {
		t.Fatalf("not re-converged: gids=%v calls=%v", *gids, *calls)
	}
	if fi, _ := os.Stat(mp); fi.Mode() != os.ModeDir|os.ModeSetgid|0o750 {
		t.Fatalf("mode = %v", fi.Mode())
	}
}

func TestFtpDefaultACLHasNoOther(t *testing.T) {
	recordFtpExec(t, "user::rwx\nother::r-x\n")
	if ftpDefaultACLHasNoOther(context.Background(), "/x") {
		t.Fatal("other::r-x must not count as converged")
	}
	recordFtpExec(t, "user::rwx\nmask::rwx\nother::---\n")
	if !ftpDefaultACLHasNoOther(context.Background(), "/x") {
		t.Fatal("other::--- must count as converged")
	}
}

// A mounted jail still gets the jail modes and the converge; a converged one
// issues nothing but the read-only getfacl probe.
func TestIsolatedEnsureJailConvergesWhenMounted(t *testing.T) {
	origMounted, origChown := ftpIsPathMounted, ftpJailChown
	t.Cleanup(func() { ftpIsPathMounted, ftpJailChown = origMounted, origChown })
	ftpIsPathMounted = func(string) (bool, error) { return true, nil }
	type chownCall struct {
		path     string
		uid, gid int
	}
	var chowns []chownCall
	ftpJailChown = func(p string, uid, gid int) error {
		chowns = append(chowns, chownCall{p, uid, gid})
		return nil
	}

	root := t.TempDir()
	jail := filepath.Join(root, "bob", "bob_x")
	mp := filepath.Join(jail, ftpJailMountpoint)
	if err := os.MkdirAll(mp, 0o755); err != nil {
		t.Fatal(err)
	}
	tenant, home := testScopeTenant(t, os.Getgid())

	calls := recordFtpExec(t, "other::r-x\n")
	if _, err := ensureIsolatedJail(context.Background(), tenant, home, jail, 4321); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(*calls, "\n")
	if !strings.Contains(joined, "setfacl -m o::--- "+mp) || !strings.Contains(joined, "setfacl -d -m o::--- "+mp) {
		t.Fatalf("mounted jail not converged:\n%s", joined)
	}
	for path, want := range map[string]os.FileMode{root: 0o711, filepath.Dir(jail): 0o711, jail: 0o750} {
		if fi, _ := os.Stat(path); fi.Mode().Perm() != want {
			t.Errorf("%s mode = %v, want %v", path, fi.Mode().Perm(), want)
		}
	}
	wantChowns := []chownCall{{root, 0, 0}, {filepath.Dir(jail), 0, 0}, {jail, 0, 4321}}
	if len(chowns) != len(wantChowns) {
		t.Fatalf("chowns = %v, want %v", chowns, wantChowns)
	}
	for i := range wantChowns {
		if chowns[i] != wantChowns[i] {
			t.Errorf("chown %d = %v, want %v", i, chowns[i], wantChowns[i])
		}
	}

	// Second call: default ACL already has other::---, so no mutation at all.
	calls = recordFtpExec(t, "other::---\n")
	if _, err := ensureIsolatedJail(context.Background(), tenant, home, jail, 4321); err != nil {
		t.Fatal(err)
	}
	for _, c := range *calls {
		if !strings.HasPrefix(c, "getfacl ") {
			t.Fatalf("converged jail ran %q", c)
		}
	}
}

func TestFtpACLSpecIsNumeric(t *testing.T) {
	if got, want := ftpACLSpec(1000000001, 1001), "u:"+strconv.Itoa(1000000001)+":rwX,u:1001:rwX,o::---"; got != want {
		t.Fatalf("spec = %q, want %q", got, want)
	}
}

// recordFtpGrant swaps execCommandContext for a recorder that runs the command
// run returns.
func recordFtpGrant(t *testing.T, run func(ctx context.Context) *exec.Cmd) *[]string {
	t.Helper()
	var calls []string
	orig := execCommandContext
	t.Cleanup(func() { execCommandContext = orig })
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return run(ctx)
	}
	return &calls
}

func TestFtpGrantACLRunsAsTenant(t *testing.T) {
	var cmds []*exec.Cmd
	calls := recordFtpGrant(t, func(ctx context.Context) *exec.Cmd {
		c := exec.CommandContext(ctx, "true")
		cmds = append(cmds, c)
		return c
	})
	if aerr := ftpGrantACL(context.Background(), "/home/bob/ftp/printer", 1000000001, 1001, 1002); aerr != nil {
		t.Fatal(aerr)
	}
	if len(*calls) != 2 {
		t.Fatalf("want 2 calls, got %v", *calls)
	}
	for i, flag := range []string{"-R", "-dR"} {
		c := (*calls)[i]
		if !strings.HasPrefix(c, "setpriv --reuid=1001 --regid=1002 --clear-groups -- setfacl "+flag+" -m ") {
			t.Errorf("call %d = %q, want setpriv as tenant uid/gid with --clear-groups", i, c)
		}
		if !strings.HasSuffix(c, " -- /home/bob/ftp/printer") {
			t.Errorf("call %d = %q, want -- then the tenant-side path", i, c)
		}
		if strings.HasPrefix(c, "setfacl ") {
			t.Errorf("call %d runs setfacl directly", i)
		}
		env := cmds[i].Env
		if len(env) != 2 || env[0] != "PATH=/usr/sbin:/usr/bin:/sbin:/bin" || env[1] != "LC_ALL=C" {
			t.Errorf("call %d env = %v, want only PATH and LC_ALL", i, env)
		}
	}
}

func TestFtpGrantACLNonZeroExitIsWarning(t *testing.T) {
	var logs strings.Builder
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	recordFtpGrant(t, func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", "echo 'setfacl: x: Operation not permitted' >&2; exit 1")
	})
	if aerr := ftpGrantACL(context.Background(), "/home/bob/ftp/printer", 1000000001, 1001, 1002); aerr != nil {
		t.Fatalf("non-zero exit must not fail the create: %v", aerr)
	}
	if n := strings.Count(logs.String(), "level=WARN"); n != 2 {
		t.Errorf("want one warning per setfacl call (2), got %d: %s", n, logs.String())
	}
	if !strings.Contains(logs.String(), "Operation not permitted") {
		t.Errorf("warning lacks stderr: %s", logs.String())
	}
}

func TestFtpGrantACLExecFailureIsError(t *testing.T) {
	recordFtpGrant(t, func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, "/nonexistent/setpriv-missing")
	})
	if aerr := ftpGrantACL(context.Background(), "/home/bob/ftp/printer", 1000000001, 1001, 1002); aerr == nil {
		t.Fatal("exec failure must fail the grant")
	}
}
