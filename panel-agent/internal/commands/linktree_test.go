package commands

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func openTestDir(t *testing.T, p string) int {
	t.Helper()
	fd, err := unix.Open(p, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	return fd
}

func inodeOf(t *testing.T, p string) (ino uint64, nlink uint64) {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Lstat(p, &st); err != nil {
		t.Fatal(err)
	}
	return st.Ino, uint64(st.Nlink)
}

func linkTreeOf(t *testing.T, src, dst string) error {
	t.Helper()
	return linkTree(context.Background(), openTestDir(t, src), openTestDir(t, dst))
}

func TestLinkTree_HardLinksFilesAndKeepsLinksAndModes(t *testing.T) {
	root := t.TempDir()
	src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
	for _, d := range []string{filepath.Join(src, "a", "b"), dst} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(src, "a", "b"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(src, "a"), 0o711); err != nil {
		t.Fatal(err)
	}
	for p, body := range map[string]string{"index.php": "x", "a/one": "1", "a/b/two": "2"} {
		if err := os.WriteFile(filepath.Join(src, p), []byte(body), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("index.php", filepath.Join(src, "rel")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hostname", filepath.Join(src, "a", "abs")); err != nil {
		t.Fatal(err)
	}
	if err := linkTreeOf(t, src, dst); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"index.php", "a/one", "a/b/two"} {
		si, _ := inodeOf(t, filepath.Join(src, f))
		di, _ := inodeOf(t, filepath.Join(dst, f))
		if si != di {
			t.Errorf("%s is not a hard link", f)
		}
	}
	for f, want := range map[string]string{"rel": "index.php", "a/abs": "/etc/hostname"} {
		got, err := os.Readlink(filepath.Join(dst, f))
		if err != nil || got != want {
			t.Errorf("%s: link %q %v, want %q", f, got, err, want)
		}
	}
	for d, want := range map[string]os.FileMode{"a": 0o711, "a/b": 0o750} {
		fi, err := os.Lstat(filepath.Join(dst, d))
		if err != nil || !fi.IsDir() || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want dir %v", d, fi, err, want)
		}
		sfi, _ := os.Lstat(filepath.Join(src, d))
		if !fi.ModTime().Equal(sfi.ModTime()) {
			t.Errorf("%s: mtime %v, want %v", d, fi.ModTime(), sfi.ModTime())
		}
		if fi.Sys().(*syscall.Stat_t).Ino == sfi.Sys().(*syscall.Stat_t).Ino {
			t.Errorf("%s: directory must be new, not shared", d)
		}
	}
}

// A directory swapped for a link to a folder outside, after it was listed and
// before it is opened, is linked as the link and never entered.
func TestLinkTree_ASwappedDirectoryIsNotEntered(t *testing.T) {
	root := t.TempDir()
	src, dst, outside := filepath.Join(root, "src"), filepath.Join(root, "dst"), filepath.Join(root, "outside")
	for _, d := range []string{filepath.Join(src, "sub"), dst, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(outside, "secret")
	if err := os.WriteFile(secret, []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	beforeLinkDescend = func(dfd int, name string) {
		if name != "sub" {
			return
		}
		if err := unix.Unlinkat(dfd, name, unix.AT_REMOVEDIR); err != nil {
			t.Fatal(err)
		}
		if err := unix.Symlinkat(outside, dfd, name); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { beforeLinkDescend = nil })
	if err := linkTreeOf(t, src, dst); err != nil {
		t.Fatal(err)
	}
	if _, n := inodeOf(t, secret); n != 1 {
		t.Fatalf("the outside file was linked: %d links", n)
	}
	if got, err := os.Readlink(filepath.Join(dst, "sub")); err != nil || got != outside {
		t.Fatalf("the swapped entry must be a link to %q, got %q %v", outside, got, err)
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 1 {
		t.Fatalf("outside folder changed: %d entries", len(ents))
	}
}

func TestLinkTree_AVanishedEntryIsSkipped(t *testing.T) {
	root := t.TempDir()
	src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
	for _, d := range []string{filepath.Join(src, "gone"), filepath.Join(src, "keep"), dst} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	beforeLinkDescend = func(dfd int, name string) {
		if name == "gone" {
			if err := unix.Unlinkat(dfd, name, unix.AT_REMOVEDIR); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(func() { beforeLinkDescend = nil })
	if err := linkTreeOf(t, src, dst); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "keep")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "gone")); !os.IsNotExist(err) {
		t.Fatalf("a vanished entry must be skipped: %v", err)
	}
}

func TestLinkTree_ACancelledContextStops(t *testing.T) {
	root := t.TempDir()
	src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
	for _, d := range []string{src, dst} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := linkTree(ctx, openTestDir(t, src), openTestDir(t, dst))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func countFDs(t *testing.T) int {
	t.Helper()
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(ents)
}

// chain makes n nested folders under the held dir by fd, closing each parent.
func chain(t *testing.T, fd, n int) {
	t.Helper()
	cur := fd
	for i := 0; i < n; i++ {
		if err := unix.Mkdirat(cur, "d", 0o755); err != nil {
			t.Fatal(err)
		}
		next, err := unix.Openat(cur, "d", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		if cur != fd {
			unix.Close(cur)
		}
		cur = next
	}
	unix.Close(cur)
}

func TestLinkTree_ADeepTreeIsRefusedWithoutLeakingDescriptors(t *testing.T) {
	root := t.TempDir()
	src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
	for _, d := range []string{src, dst} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sfd, dfd := openTestDir(t, src), openTestDir(t, dst)
	chain(t, sfd, maxLinkTreeDepth+6)
	before := countFDs(t)
	err := linkTree(context.Background(), sfd, dfd)
	if err == nil || !strings.Contains(err.Error(), "docroot nested deeper than 1024 folders") {
		t.Fatalf("want the depth error, got %v", err)
	}
	if after := countFDs(t); after != before {
		t.Fatalf("descriptors leaked: %d before, %d after", before, after)
	}
}
