package commands

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestAssertSafeInstallRoot covers the symlinked-install-root guard (GH #457):
// a planted symlink or non-directory must be refused before any root-side
// chown/rm, while a real directory or a not-yet-existing path is allowed.
func TestAssertSafeInstallRoot(t *testing.T) {
	base := t.TempDir()

	realDir := filepath.Join(base, "site")
	if err := os.Mkdir(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := assertSafeInstallRoot(realDir); err != nil {
		t.Errorf("real dir should be allowed, got %v", err)
	}

	if err := assertSafeInstallRoot(filepath.Join(base, "does-not-exist")); err != nil {
		t.Errorf("missing path should be allowed (created later), got %v", err)
	}

	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "evil")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := assertSafeInstallRoot(link); err == nil {
		t.Error("symlinked install root must be refused")
	}

	file := filepath.Join(base, "afile")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := assertSafeInstallRoot(file); err == nil {
		t.Error("non-directory install root must be refused")
	}
}

// installTreeHome points the tenant homes at a temporary tree, makes the test
// user the owner an install tree gets, and records every command run. It
// returns the home of the account "alice" and the recorded commands.
func installTreeHome(t *testing.T) (home string, ran *[]string) {
	t.Helper()
	home = useTenantHomeRoot(t, "alice")
	prevIDs, prevExec := installOwnerIDs, execCommandContext
	installOwnerIDs = func(string) (int, int, error) { return os.Getuid(), os.Getgid(), nil }
	cmds := []string{}
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		cmds = append(cmds, strings.Join(append([]string{name}, args...), " "))
		return prevExec(ctx, name, args...)
	}
	t.Cleanup(func() { installOwnerIDs, execCommandContext = prevIDs, prevExec })
	return home, &cmds
}

// linkedOutside makes ~/domains/linked a link to a directory outside the home
// and returns an install root reached through it, and the real directory.
func linkedOutside(t *testing.T, home string) (through, real string) {
	t.Helper()
	real = filepath.Join(t.TempDir(), "site")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(real), filepath.Join(home, "domains", "linked")); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(home, "domains", "linked", "site"), real
}

func writeMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func modeBits(t *testing.T, path string) uint32 {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		t.Fatal(err)
	}
	return st.Mode & 0o7777
}

func TestNormalizePerms_SetsModesInTheInstallTree(t *testing.T) {
	home, ran := installTreeHome(t)
	root := filepath.Join(home, "domains", "example.com", "public_html")
	sub := filepath.Join(root, "wp-content")
	writeMode(t, filepath.Join(root, "index.php"), 0o644)
	writeMode(t, filepath.Join(root, "wp-config.php"), 0o644)
	writeMode(t, filepath.Join(sub, "style.css"), 0o600)
	outside := filepath.Join(t.TempDir(), "other.php")
	writeMode(t, outside, 0o600)
	if err := os.Symlink(outside, filepath.Join(root, "other.php")); err != nil {
		t.Fatal(err)
	}

	if err := normalizePermsToWwwData(context.Background(), root, "alice"); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]uint32{
		root:                                 0o2750,
		sub:                                  0o2750,
		filepath.Join(root, "index.php"):     0o640,
		filepath.Join(sub, "style.css"):      0o640,
		filepath.Join(root, "wp-config.php"): 0o600,
		outside:                              0o600,
	} {
		if got := modeBits(t, p); got != want {
			t.Errorf("%s: mode %o, want %o", p, got, want)
		}
	}
	if len(*ran) > 0 {
		t.Errorf("commands run by path as root: %q", *ran)
	}
}

// A link between the home and the install root must fail the call and change
// nothing outside the home.
func TestNormalizePerms_RefusesALinkAboveTheInstallRoot(t *testing.T) {
	home, ran := installTreeHome(t)
	installPath, real := linkedOutside(t, home)
	writeMode(t, filepath.Join(real, "index.php"), 0o644)
	writeMode(t, filepath.Join(real, "wp-config.php"), 0o644)

	if err := normalizePermsToWwwData(context.Background(), installPath, "alice"); err == nil {
		t.Error("an install root reached through a link was accepted")
	}
	for p, want := range map[string]uint32{
		real:                                 0o700,
		filepath.Join(real, "index.php"):     0o644,
		filepath.Join(real, "wp-config.php"): 0o644,
	} {
		if got := modeBits(t, p); got != want {
			t.Errorf("%s outside the home was changed: mode %o, want %o", p, got, want)
		}
	}
	if len(*ran) > 0 {
		t.Errorf("commands run by path as root: %q", *ran)
	}
}

func TestNormalizePerms_InstallRootMustBeInTheAccountsHome(t *testing.T) {
	home, _ := installTreeHome(t)
	root := filepath.Join(home, "domains", "example.com", "public_html")
	for _, tc := range []struct{ path, user string }{
		{root, "bob"},
		{home, "alice"},
		{t.TempDir(), "alice"},
	} {
		if err := normalizePermsToWwwData(context.Background(), tc.path, tc.user); err == nil {
			t.Errorf("%s for %s was accepted", tc.path, tc.user)
		}
	}
}

func TestCleanupWordPressFiles_RemovesTheCoreFiles(t *testing.T) {
	home, ran := installTreeHome(t)
	root := filepath.Join(home, "domains", "example.com", "public_html")
	writeMode(t, filepath.Join(root, "wp-config.php"), 0o640)
	writeMode(t, filepath.Join(root, "wp-admin", "index.php"), 0o640)
	writeMode(t, filepath.Join(root, "keep.txt"), 0o640)

	_ = cleanupWordPressFiles(context.Background(), root)
	for _, p := range []string{"wp-config.php", "wp-admin"} {
		if _, err := os.Lstat(filepath.Join(root, p)); !os.IsNotExist(err) {
			t.Errorf("%s was not removed (%v)", p, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(root, "keep.txt")); err != nil {
		t.Errorf("keep.txt: %v", err)
	}
	if len(*ran) > 0 {
		t.Errorf("commands run by path as root: %q", *ran)
	}
}

// A docroot reached through a link to another directory: nothing there is
// removed.
func TestCleanupWordPressFiles_StaysInTheHome(t *testing.T) {
	home, ran := installTreeHome(t)
	installPath, real := linkedOutside(t, home)
	writeMode(t, filepath.Join(real, "wp-config.php"), 0o640)
	writeMode(t, filepath.Join(real, "wp-admin", "index.php"), 0o640)

	_ = cleanupWordPressFiles(context.Background(), installPath)
	for _, p := range []string{"wp-config.php", filepath.Join("wp-admin", "index.php")} {
		if _, err := os.Lstat(filepath.Join(real, p)); err != nil {
			t.Errorf("%s outside the home was removed (%v)", p, err)
		}
	}
	if len(*ran) > 0 {
		t.Errorf("commands run by path as root: %q", *ran)
	}
}

func TestRemovePlaceholderIndex_StaysInTheHome(t *testing.T) {
	home, ran := installTreeHome(t)
	root := filepath.Join(home, "domains", "example.com", "public_html")
	writeMode(t, filepath.Join(root, "index.html"), 0o640)
	installPath, real := linkedOutside(t, home)
	writeMode(t, filepath.Join(real, "index.html"), 0o640)

	removePlaceholderIndex(context.Background(), root)
	removePlaceholderIndex(context.Background(), installPath)
	if _, err := os.Lstat(filepath.Join(root, "index.html")); !os.IsNotExist(err) {
		t.Errorf("the placeholder was not removed (%v)", err)
	}
	if _, err := os.Lstat(filepath.Join(real, "index.html")); err != nil {
		t.Errorf("index.html outside the home was removed (%v)", err)
	}
	if len(*ran) > 0 {
		t.Errorf("commands run by path as root: %q", *ran)
	}
}

// The inner stage sits in a stage the account owns, so it is made as the
// account: root never works on a path the account controls.
func TestExtractPrestaShopZip_InnerStageIsMadeAsTheAccount(t *testing.T) {
	_, ran := installTreeHome(t)
	stage := t.TempDir()
	writeMode(t, filepath.Join(stage, "prestashop.zip"), 0o644)

	_ = extractPrestaShopZip(context.Background(), "alice", filepath.Join(stage, "outer.zip"), t.TempDir(), stage)
	for _, c := range *ran {
		if !strings.HasPrefix(c, "systemd-run ") {
			t.Errorf("run as root: %q", c)
		}
	}
}

// The docroot-level secrets are tightened inside the home only: a docroot
// reached through a link to another directory changes nothing there.
func TestHardenSensitiveFiles_StaysInTheHome(t *testing.T) {
	home, _ := installTreeHome(t)
	installPath, real := linkedOutside(t, home)
	writeMode(t, filepath.Join(real, "wp-config.php"), 0o644)

	hardenSensitiveFilesInScope("alice", installPath)
	if got := modeBits(t, filepath.Join(real, "wp-config.php")); got != 0o644 {
		t.Errorf("wp-config.php outside the home was changed: mode %o, want 644", got)
	}
}

// twig.php that is a link to a file outside the home is not read as root.
func TestPatchOpenCartOpenBasedir_StaysInTheHome(t *testing.T) {
	home, ran := installTreeHome(t)
	root := filepath.Join(home, "domains", "example.com", "public_html")
	outside := filepath.Join(t.TempDir(), "twig.php")
	writeMode(t, outside, 0o600)
	if err := os.WriteFile(outside, []byte(`new \Twig\Loader\FilesystemLoader('/', $this->root)`), 0o600); err != nil {
		t.Fatal(err)
	}
	twig := filepath.Join(root, "system", "library", "template", "twig.php")
	if err := os.MkdirAll(filepath.Dir(twig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, twig); err != nil {
		t.Fatal(err)
	}

	if err := patchOpenCartOpenBasedir(context.Background(), "alice", root); err == nil {
		t.Error("twig.php reached through a link was read")
	}
	if len(*ran) > 0 {
		t.Errorf("commands run on it: %q", *ran)
	}
}
