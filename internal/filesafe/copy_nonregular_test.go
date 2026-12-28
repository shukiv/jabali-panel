package filesafe

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func openDirFd(t *testing.T, dir string) int {
	t.Helper()
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	return fd
}

// copyRegularAt runs after a stat said "regular". If the leaf was swapped to a
// FIFO in between, the open must not block and nothing may be copied.
func TestCopyRegularAt_SkipsFIFOWithoutBlocking(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(src, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	sfd, dfd := openDirFd(t, src), openDirFd(t, dst)

	type res struct {
		n   int64
		err error
	}
	ch := make(chan res, 1)
	go func() {
		n, err := copyRegularAt(sfd, dfd, "pipe", 0o600, os.Getuid(), os.Getgid(), nil)
		ch <- res{n, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil || r.n != 0 {
			t.Fatalf("FIFO: n=%d err=%v, want 0, nil", r.n, r.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("copyRegularAt blocked on a FIFO")
	}
	if _, err := os.Lstat(filepath.Join(dst, "pipe")); err == nil {
		t.Fatal("a destination was created for a FIFO source")
	}
}

func TestCopyRegularAt_RegularUnchanged(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "f"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	n, err := copyRegularAt(openDirFd(t, src), openDirFd(t, dst), "f", 0o644, os.Getuid(), os.Getgid(), nil)
	if err != nil || n != 5 {
		t.Fatalf("regular: n=%d err=%v", n, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "f")); string(b) != "hello" {
		t.Fatalf("copied body = %q", b)
	}
}
