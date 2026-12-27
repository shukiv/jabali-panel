package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Gitea #430 interim: secret files must be stamped 0600, never the default
// group-readable mode.
func TestSensitiveFileMode(t *testing.T) {
	cases := map[string]os.FileMode{
		"/home/u/site/wp-config.php": 0o600,
		"/home/u/app/.env":           0o600,
		"/home/u/site/index.php":     0o640,
		"/home/u/site/style.css":     0o640,
	}
	for p, want := range cases {
		if got := sensitiveFileMode(p, 0o640); got != want {
			t.Errorf("sensitiveFileMode(%q) = %o, want %o", p, got, want)
		}
	}
}

// hardenSensitiveFilesInScope tightens docroot wp-config.php / .env to 0600,
// leaves ordinary files alone, and refuses to follow a symlink (so a tenant
// can't redirect the root-side chmod onto a victim file).
func TestHardenSensitiveFilesInScope(t *testing.T) {
	dir := t.TempDir()
	wp := filepath.Join(dir, "wp-config.php")
	env := filepath.Join(dir, ".env")
	normal := filepath.Join(dir, "index.php")
	for _, f := range []string{wp, env, normal} {
		if err := os.WriteFile(f, []byte("x"), 0o640); err != nil {
			t.Fatal(err)
		}
	}

	hardenSensitiveFilesInScope("u", dir)

	if fi, _ := os.Stat(wp); fi.Mode().Perm() != 0o600 {
		t.Errorf("wp-config.php = %o, want 600", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(env); fi.Mode().Perm() != 0o600 {
		t.Errorf(".env = %o, want 600", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(normal); fi.Mode().Perm() != 0o640 {
		t.Errorf("index.php = %o, want 640 (unchanged)", fi.Mode().Perm())
	}
}

func TestHardenSensitiveFiles_RefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Tenant plants wp-config.php as a symlink to a victim file.
	if err := os.Symlink(victim, filepath.Join(dir, "wp-config.php")); err != nil {
		t.Fatal(err)
	}

	hardenSensitiveFilesInScope("u", dir)

	if fi, _ := os.Lstat(victim); fi.Mode().Perm() != 0o644 {
		t.Errorf("victim perms changed to %o — symlink was followed!", fi.Mode().Perm())
	}
}

// The tree-wide chmod passes (app install perms, home import) set secret files
// to 0600 instead of the tree's mode, at any depth, in the same find(1) walk.
func TestChmodFilesFindArgs(t *testing.T) {
	if _, err := exec.LookPath("find"); err != nil {
		t.Skip("find(1) not available")
	}
	for _, mode := range []string{"0640", "g+r"} {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "sub"), 0o750); err != nil {
			t.Fatal(err)
		}
		want := map[string]os.FileMode{
			filepath.Join(root, "wp-config.php"):        0o600,
			filepath.Join(root, "sub", ".env"):          0o600,
			filepath.Join(root, "sub", "wp-config.php"): 0o600,
			filepath.Join(root, "index.php"):            0o640,
			filepath.Join(root, "sub", "app.env"):       0o640,
		}
		for f := range want {
			if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(f, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if mode == "g+r" { // g+r adds to the existing bits: start ordinary files at 0600
			for f, m := range want {
				if m != 0o600 {
					_ = os.Chmod(f, 0o600)
				}
			}
		}
		if out, err := exec.Command("find", chmodFilesFindArgs(root, mode)...).CombinedOutput(); err != nil {
			t.Fatalf("find %s: %v: %s", mode, err, out)
		}
		for f, m := range want {
			fi, err := os.Stat(f)
			if err != nil {
				t.Fatal(err)
			}
			if got := fi.Mode().Perm(); got != m {
				t.Errorf("mode %s: %s = %o, want %o", mode, f, got, m)
			}
		}
	}
}

// The per-reconcile pass also tightens the secret files of the domain's
// subfolder installs, resolved beneath the account's home: a subfolder that is
// a link out of the home (to another account's tree) is not followed, and an
// unsafe subfolder name is skipped.
func TestHardenSensitiveFilesInScope_Subdirs(t *testing.T) {
	home := useTenantHomeRoot(t, "tu")
	docroot := filepath.Join(home, "domains", "example.com", "public_html")
	outside := filepath.Join(filepath.Dir(home), "other", "domains", "x.example", "public_html")
	for _, d := range []string{filepath.Join(docroot, "shop"), filepath.Join(docroot, "a", "b"), outside} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]os.FileMode{
		filepath.Join(docroot, "shop", "wp-config.php"): 0o600,
		filepath.Join(docroot, "a", "b", ".env"):        0o600,
		filepath.Join(docroot, "shop", "index.php"):     0o640,
		filepath.Join(outside, "wp-config.php"):         0o640,
	}
	for f := range files {
		if err := os.WriteFile(f, []byte("x"), 0o640); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(f, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(docroot, "abs")); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(docroot, outside)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rel, filepath.Join(docroot, "rel")); err != nil {
		t.Fatal(err)
	}

	hardenSensitiveFilesInScope("tu", docroot, "/shop", "a/b", "/abs", "/rel", "../../../../other")

	for f, want := range files {
		fi, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s: mode = %o, want %o", f, got, want)
		}
	}
}
