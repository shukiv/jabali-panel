package commands

import (
	"context"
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
	if aerr := ftpGrantACL(context.Background(), "/jail/data", 1000000001, 1001); aerr != nil {
		t.Fatal(aerr)
	}
	if len(*calls) != 2 {
		t.Fatalf("want 2 setfacl calls, got %v", *calls)
	}
	for i, flag := range []string{"-R", "-dR"} {
		c := (*calls)[i]
		if !strings.HasPrefix(c, "setfacl "+flag+" -m ") || !strings.Contains(c, "o::---") {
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

func TestFtpConvergeACLOrder(t *testing.T) {
	mp := t.TempDir()
	cases := []struct {
		name     string
		docroot  bool
		wantCmds []string
		wantMode os.FileMode
	}{
		{"setgid parent", true, []string{
			"chgrp -R -h -P www-data " + mp,
			"find " + mp + " -xdev -type d -exec chmod g+s {} +",
			"setfacl -R -P -m o::--- " + mp,
			"setfacl -dR -P -m o::--- " + mp,
		}, os.ModeDir | os.ModeSetgid | 0o750},
		{"plain", false, []string{
			"setfacl -R -P -m o::--- " + mp,
			"setfacl -dR -P -m o::--- " + mp,
		}, os.ModeDir | 0o750},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := recordFtpExec(t, "")
			if err := ftpConvergeACL(context.Background(), mp, tc.docroot); err != nil {
				t.Fatal(err)
			}
			if strings.Join(*calls, "\n") != strings.Join(tc.wantCmds, "\n") {
				t.Fatalf("commands:\n%s\nwant:\n%s", strings.Join(*calls, "\n"), strings.Join(tc.wantCmds, "\n"))
			}
			if fi, _ := os.Stat(mp); fi.Mode() != tc.wantMode {
				t.Fatalf("top mode = %v, want %v", fi.Mode(), tc.wantMode)
			}
		})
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
	if !strings.Contains(joined, "setfacl -R -P -m o::--- "+mp) || !strings.Contains(joined, "setfacl -dR -P -m o::--- "+mp) {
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
