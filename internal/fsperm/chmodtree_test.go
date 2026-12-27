package fsperm

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func modeOf(t *testing.T, path string) uint32 {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		t.Fatal(err)
	}
	return st.Mode & 0o7777
}

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestChmodTree_SetsModesWithoutFollowingLinks(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "domains", "a.test")
	file := filepath.Join(root, "public_html", "index.php")
	write(t, file)
	chmod(t, file, 0o600)
	fifo := filepath.Join(root, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	outDir, outFile := outsideTree(t)
	chmod(t, outDir, 0o700)
	chmod(t, outFile, 0o600)
	for _, l := range []struct{ target, link string }{
		{outDir, filepath.Join(root, "dir-link")},
		{outFile, filepath.Join(root, "public_html", "file-link")},
	} {
		if err := os.Symlink(l.target, l.link); err != nil {
			t.Fatal(err)
		}
	}

	if err := ChmodTree(home, root, 0o2750, 0o640); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{root, filepath.Dir(file)} {
		if got := modeOf(t, d); got != 0o2750 {
			t.Errorf("%s: mode %o, want 2750", d, got)
		}
	}
	if got := modeOf(t, file); got != 0o640 {
		t.Errorf("%s: mode %o, want 640", file, got)
	}
	if got := modeOf(t, fifo); got != 0o600 {
		t.Errorf("a FIFO was changed: mode %o, want 600", got)
	}
	if got := modeOf(t, filepath.Join(home, "domains")); got == 0o2750 {
		t.Error("a directory above root was changed")
	}
	for p, want := range map[string]uint32{outDir: 0o700, outFile: 0o600} {
		if got := modeOf(t, p); got != want {
			t.Errorf("%s outside the tree was changed through a link: mode %o, want %o", p, got, want)
		}
	}
}

func TestChmodTree_RefusesALinkBetweenTheHomeAndRoot(t *testing.T) {
	home := t.TempDir()
	outDir, outFile := outsideTree(t)
	chmod(t, outDir, 0o700)
	chmod(t, outFile, 0o600)
	// ~/domains is a link: the walk of ~/domains/secret must not follow it.
	if err := os.Symlink(filepath.Dir(outDir), filepath.Join(home, "domains")); err != nil {
		t.Fatal(err)
	}

	if err := ChmodTree(home, filepath.Join(home, "domains", "secret"), 0o2750, 0o640); err == nil {
		t.Error("a link between the home and root was followed")
	}
	for p, want := range map[string]uint32{outDir: 0o700, outFile: 0o600} {
		if got := modeOf(t, p); got != want {
			t.Errorf("%s outside the home was changed: mode %o, want %o", p, got, want)
		}
	}
}

func TestChmodTree_DirectorySwappedForALinkMidWalk(t *testing.T) {
	home := t.TempDir()
	sub := filepath.Join(home, "uploads")
	write(t, filepath.Join(sub, "img.jpg"))
	outDir, outFile := outsideTree(t)
	chmod(t, outDir, 0o700)
	chmod(t, outFile, 0o600)
	// ~/uploads becomes a link after the walk saw a directory.
	beforeDescend = func(_ int, name string) {
		if name != "uploads" {
			return
		}
		if err := os.Rename(sub, sub+".old"); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(outDir, sub); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { beforeDescend = nil })

	if err := ChmodTree(home, home, 0o2750, 0o640); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]uint32{outDir: 0o700, outFile: 0o600} {
		if got := modeOf(t, p); got != want {
			t.Errorf("%s outside the home was changed through the link: mode %o, want %o", p, got, want)
		}
	}
}

func TestChmodTree_RootMustBeUnderTheAnchor(t *testing.T) {
	home, other := t.TempDir(), t.TempDir()
	if err := ChmodTree(home, other, 0o2750, 0o640); err == nil {
		t.Error("a root outside the anchor was accepted")
	}
}

// Files named in ownerOnly get 0600 at any depth in the same walk; other files
// get fileMode, and a directory with such a name is still a directory.
func TestChmodTree_OwnerOnlyNames(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "domains", "a.test", "public_html")
	want := map[string]uint32{
		filepath.Join(root, "wp-config.php"):        0o600,
		filepath.Join(root, "sub", "deep", ".env"):  0o600,
		filepath.Join(root, "index.php"):            0o640,
		filepath.Join(root, "sub", "app.env"):       0o640,
		filepath.Join(root, ".env", "notes.txt"):    0o640,
		filepath.Join(root, "sub", "wp-config.bak"): 0o640,
	}
	for f := range want {
		write(t, f)
		chmod(t, f, 0o644)
	}

	if err := ChmodTree(home, root, 0o2750, 0o640, "wp-config.php", ".env"); err != nil {
		t.Fatal(err)
	}
	for f, m := range want {
		if got := modeOf(t, f); got != m {
			t.Errorf("%s: mode %o, want %o", f, got, m)
		}
	}
	if got := modeOf(t, filepath.Join(root, ".env")); got != 0o2750 {
		t.Errorf("directory named .env: mode %o, want 2750", got)
	}
}

func TestAddModeTree_OrsBitsWithoutFollowingLinks(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "site")
	file := filepath.Join(root, "sub", "a.txt")
	write(t, file)
	chmod(t, root, 0o700)
	chmod(t, filepath.Dir(file), 0o700)
	chmod(t, file, 0o600)
	fifo := filepath.Join(root, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	outDir, outFile := outsideTree(t)
	chmod(t, outDir, 0o700)
	chmod(t, outFile, 0o600)
	for _, l := range []struct{ target, link string }{
		{outDir, filepath.Join(root, "dir-link")},
		{outFile, filepath.Join(root, "sub", "file-link")},
	} {
		if err := os.Symlink(l.target, l.link); err != nil {
			t.Fatal(err)
		}
	}

	done := make(chan error, 1)
	go func() { done <- AddModeTree(home, root, 0o050, 0o040) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("AddModeTree hung")
	}
	for _, d := range []string{root, filepath.Dir(file)} {
		if got := modeOf(t, d); got != 0o750 {
			t.Errorf("%s: mode %o, want 750", d, got)
		}
	}
	if got := modeOf(t, file); got != 0o640 {
		t.Errorf("%s: mode %o, want 640", file, got)
	}
	if got := modeOf(t, fifo); got != 0o600 {
		t.Errorf("a FIFO was changed: mode %o, want 600", got)
	}
	for p, want := range map[string]uint32{outDir: 0o700, outFile: 0o600} {
		if got := modeOf(t, p); got != want {
			t.Errorf("%s outside the tree was changed through a link: mode %o, want %o", p, got, want)
		}
	}
}
