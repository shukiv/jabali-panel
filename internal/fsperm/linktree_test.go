package fsperm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func openDir(t *testing.T, p string) *os.File {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func ino(t *testing.T, p string) uint64 {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Sys().(*syscall.Stat_t).Ino
}

// The copy is made of hard links (files and links themselves), with new
// directories that keep the source's mode; a link is never followed.
func TestLinkTree_LinksTheTreeWithoutFollowingLinks(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	write(t, filepath.Join(src, "index.php"))
	write(t, filepath.Join(src, "sub", "page.html"))
	if err := os.Chmod(filepath.Join(src, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	outDir, outFile := outsideTree(t)
	if err := os.Symlink(outDir, filepath.Join(src, "linkdir")); err != nil {
		t.Fatal(err)
	}

	if err := LinkTree(context.Background(), openDir(t, src), openDir(t, dst)); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"index.php", "sub/page.html", "linkdir"} {
		if ino(t, filepath.Join(src, rel)) != ino(t, filepath.Join(dst, rel)) {
			t.Errorf("%s is not a hard link of the source", rel)
		}
	}
	if fi, err := os.Lstat(filepath.Join(dst, "sub")); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o750 {
		t.Errorf("sub: %v %v, want a new directory 0750", fi, err)
	}
	if fi, _ := os.Lstat(filepath.Join(dst, "linkdir")); fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("linkdir %v, want the symlink itself", fi.Mode())
	}
	if ents, _ := os.ReadDir(outDir); len(ents) != 1 || ents[0].Name() != filepath.Base(outFile) {
		t.Errorf("the link's target changed: %d entries", len(ents))
	}
}

// A directory swapped for a link to a folder outside the tree while the walk
// runs is skipped: nothing outside src is linked into dst.
func TestLinkTree_DirectorySwappedForALinkIsSkipped(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	write(t, filepath.Join(src, "uploads", "a.jpg"))
	outDir, outFile := outsideTree(t)
	beforeDescend = func(dfd int, name string) {
		if name != "uploads" {
			return
		}
		p := filepath.Join(src, name)
		if err := os.Rename(p, p+".real"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outDir, p); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { beforeDescend = nil }()

	if err := LinkTree(context.Background(), openDir(t, src), openDir(t, dst)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "uploads", filepath.Base(outFile))); err == nil {
		t.Fatal("a file outside the tree was linked into the copy")
	}
}

// A tree deeper than the bound fails the call instead of holding a pair of
// descriptors per level without end.
func TestLinkTree_TooDeepFails(t *testing.T) {
	prev := linkTreeMaxDepth
	linkTreeMaxDepth = 3
	t.Cleanup(func() { linkTreeMaxDepth = prev })
	src, dst := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "a/b/c"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := LinkTree(context.Background(), openDir(t, src), openDir(t, dst)); err != nil {
		t.Fatalf("3 levels: %v", err)
	}
	src, dst = t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "a/b/c/d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := LinkTree(context.Background(), openDir(t, src), openDir(t, dst)); err == nil || !strings.Contains(err.Error(), "deeper than 3 levels") {
		t.Errorf("4 levels: err %v", err)
	}
}

// The walk stops once the request's context is done.
func TestLinkTree_StopsWhenTheContextIsDone(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "index.php"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := LinkTree(ctx, openDir(t, src), openDir(t, dst)); err != context.Canceled {
		t.Errorf("err %v, want context.Canceled", err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "index.php")); err == nil {
		t.Error("linked after the context was done")
	}
}
