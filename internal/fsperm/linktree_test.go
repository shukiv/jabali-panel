package fsperm

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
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

// lxattr reads the extended attribute name of path; nil when it has none.
func lxattr(t *testing.T, path, name string) []byte {
	t.Helper()
	n, err := unix.Lgetxattr(path, name, nil)
	if errors.Is(err, unix.ENODATA) {
		return nil
	}
	if err != nil {
		t.Fatalf("getxattr %s %s: %v", path, name, err)
	}
	buf := make([]byte, n)
	if n, err = unix.Lgetxattr(path, name, buf); err != nil {
		t.Fatalf("getxattr %s %s: %v", path, name, err)
	}
	return buf[:n]
}

// A directory's access and default ACLs are copied, as cp -al did, and a
// directory whose source has none ends with none, even when it inherited a
// default ACL from its new parent.
func TestLinkTree_CopiesDirectoryACLs(t *testing.T) {
	setfacl, err := exec.LookPath("setfacl")
	if err != nil {
		t.Skip("setfacl is not installed")
	}
	src, dst := t.TempDir(), t.TempDir()
	withACL, plain := filepath.Join(src, "uploads"), filepath.Join(src, "plain")
	for _, d := range []string{withACL, plain} {
		if err := os.Mkdir(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	uid := strconv.Itoa(os.Getuid())
	if out, err := exec.Command(setfacl, "-m", "u:"+uid+":r-x,d:u:"+uid+":rwx", withACL).CombinedOutput(); err != nil {
		t.Skipf("ACLs are not available here: %v: %s", err, out)
	}
	// dst's top folder has a default ACL, as one inherited from its parent;
	// src's top folder has none.
	if out, err := exec.Command(setfacl, "-d", "-m", "u:"+uid+":rwx", dst).CombinedOutput(); err != nil {
		t.Fatalf("setfacl: %v: %s", err, out)
	}

	if err := LinkTree(context.Background(), openDir(t, src), openDir(t, dst)); err != nil {
		t.Fatal(err)
	}

	for _, name := range aclNames {
		want, got := lxattr(t, withACL, name), lxattr(t, filepath.Join(dst, "uploads"), name)
		if len(want) == 0 || !bytes.Equal(got, want) {
			t.Errorf("uploads %s: got %x, want %x", name, got, want)
		}
		for _, d := range []string{filepath.Join(dst, "plain"), dst} {
			if got := lxattr(t, d, name); got != nil {
				t.Errorf("%s keeps %s %x; its source has none", d, name, got)
			}
		}
	}
	for _, p := range [][2]string{{withACL, filepath.Join(dst, "uploads")}, {plain, filepath.Join(dst, "plain")}} {
		sfi, _ := os.Lstat(p[0])
		dfi, _ := os.Lstat(p[1])
		if sfi.Mode() != dfi.Mode() {
			t.Errorf("%s mode %v, want %v", p[1], dfi.Mode(), sfi.Mode())
		}
	}
}

func TestLinkTree_CopiesLargeDirectoryACL(t *testing.T) {
	setfacl, err := exec.LookPath("setfacl")
	if err != nil {
		t.Skip("setfacl is not installed")
	}
	src, dst := t.TempDir(), t.TempDir()
	withACL := filepath.Join(src, "many-users")
	if err := os.Mkdir(withACL, 0o750); err != nil {
		t.Fatal(err)
	}
	entries := make([]string, 200)
	for i := range entries {
		entries[i] = "u:" + strconv.Itoa(1000001+i) + ":r-x"
	}
	if out, err := exec.Command(setfacl, "-m", strings.Join(entries, ","), withACL).CombinedOutput(); err != nil {
		t.Skipf("ACLs are not available here: %v: %s", err, out)
	}

	if err := LinkTree(context.Background(), openDir(t, src), openDir(t, dst)); err != nil {
		t.Fatal(err)
	}

	copy := filepath.Join(dst, "many-users")
	wantACL, gotACL := lxattr(t, withACL, "system.posix_acl_access"), lxattr(t, copy, "system.posix_acl_access")
	if len(wantACL) == 0 || !bytes.Equal(gotACL, wantACL) {
		t.Errorf("access ACL: got %x, want %x", gotACL, wantACL)
	}
	sfi, err := os.Lstat(withACL)
	if err != nil {
		t.Fatal(err)
	}
	dfi, err := os.Lstat(copy)
	if err != nil {
		t.Fatal(err)
	}
	if sfi.Mode() != dfi.Mode() {
		t.Errorf("mode: got %v, want %v", dfi.Mode(), sfi.Mode())
	}
}
