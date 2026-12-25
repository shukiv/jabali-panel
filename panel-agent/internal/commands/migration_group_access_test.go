package commands

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The import and rsync handlers both give an imported tree its group bits
// through addImportedGroupAccess: no find/chmod runs, the tree gains g+rx on
// directories and g+r on files, and a link in the tree is not followed.
func TestAddImportedGroupAccess_NoFindAndNoLinkFollowing(t *testing.T) {
	old := execCommandContext
	t.Cleanup(func() { execCommandContext = old })
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		t.Errorf("unexpected command run: %s %v", name, args)
		return exec.CommandContext(ctx, "true")
	}

	home := t.TempDir()
	tree := filepath.Join(home, "domains", "a.test", "public_html")
	file := filepath.Join(tree, "sub", "index.php")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(tree, "link")); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{tree, filepath.Dir(file)} {
		if err := os.Chmod(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	addImportedGroupAccess(home, tree)

	for p, want := range map[string]os.FileMode{tree: 0o750, filepath.Dir(file): 0o750, file: 0o640, outside: 0o600} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s: mode %o, want %o", p, got, want)
		}
	}
}
