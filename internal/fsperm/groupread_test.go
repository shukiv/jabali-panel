package fsperm

import (
	"os"
	"path/filepath"
	"testing"
)

func permOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode() & (os.ModePerm | os.ModeSetgid)
}

func TestGroupReadTree_AddsGroupReadWithoutFollowingLinks(t *testing.T) {
	home := t.TempDir()
	docroot := filepath.Join(home, "domains", "a.test", "public_html")
	file := filepath.Join(docroot, "index.php")
	write(t, file)
	for _, p := range []string{filepath.Join(home, "domains"), filepath.Join(home, "domains", "a.test"), docroot} {
		if err := os.Chmod(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(docroot, 0o700|os.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	outDir, outFile := outsideTree(t)
	if err := os.Chmod(outFile, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outFile, filepath.Join(docroot, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outDir, filepath.Join(docroot, "linkdir")); err != nil {
		t.Fatal(err)
	}

	if err := GroupReadTree(home, filepath.Join(home, "domains")); err != nil {
		t.Fatal(err)
	}
	if got := permOf(t, docroot); got != 0o750|os.ModeSetgid {
		t.Errorf("docroot %v, want g+rx added and setgid kept", got)
	}
	if got := permOf(t, file); got != 0o640 {
		t.Errorf("file %v, want 0640", got)
	}
	if got := permOf(t, outFile); got != 0o600 {
		t.Errorf("a link's target outside the tree was changed to %v", got)
	}
	if got := permOf(t, outDir); got != 0o750 {
		t.Errorf("a linked directory outside the tree was changed to %v", got)
	}
}

// SECURITY: a directory or a file the tenant swaps for a link after the walk
// saw it is skipped, never changed through the link.
func TestGroupReadTree_EntrySwappedForALinkIsNotFollowed(t *testing.T) {
	home := t.TempDir()
	sub := filepath.Join(home, "uploads")
	file := filepath.Join(home, "notes.txt")
	write(t, filepath.Join(sub, "img.jpg"))
	write(t, file)
	outDir, outFile := outsideTree(t)
	if err := os.Chmod(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outFile, 0o600); err != nil {
		t.Fatal(err)
	}
	beforeDescend = func(_ int, name string) {
		target := map[string]string{"uploads": outDir, "notes.txt": outFile}[name]
		if target == "" {
			return
		}
		p := filepath.Join(home, name)
		if err := os.Rename(p, p+".old"); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(target, p); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { beforeDescend = nil })

	if err := GroupReadTree(home, home); err != nil {
		t.Fatal(err)
	}
	if got := permOf(t, outDir); got != 0o700 {
		t.Errorf("directory outside the home changed through the swapped link: %v", got)
	}
	if got := permOf(t, outFile); got != 0o600 {
		t.Errorf("file outside the home changed through the swapped link: %v", got)
	}
}

func TestGroupReadTree_RootMustBeUnderTheAnchor(t *testing.T) {
	home, other := t.TempDir(), t.TempDir()
	if err := GroupReadTree(home, other); err == nil {
		t.Error("a root outside the anchor was accepted")
	}
	link := filepath.Join(home, "domains")
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	if err := GroupReadTree(home, link); err == nil {
		t.Error("a root that is a link was followed")
	}
}

// A secret file keeps, or gets, owner-only 0600: the pass never widens it.
func TestGroupReadTree_OwnerOnlyFilesStayOwnerOnly(t *testing.T) {
	home := t.TempDir()
	docroot := filepath.Join(home, "public_html")
	wpConfig := filepath.Join(docroot, "wp-config.php")
	env := filepath.Join(docroot, "app", ".env")
	page := filepath.Join(docroot, "index.php")
	for path, mode := range map[string]os.FileMode{wpConfig: 0o600, env: 0o644, page: 0o600} {
		write(t, path)
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}

	if err := GroupReadTree(home, home, "wp-config.php", ".env"); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{wpConfig: 0o600, env: 0o600, page: 0o640} {
		if got := permOf(t, path); got != want {
			t.Errorf("%s %v, want %v", filepath.Base(path), got, want)
		}
	}
}
