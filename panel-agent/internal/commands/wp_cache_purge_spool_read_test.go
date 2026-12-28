package commands

import (
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

const wpPurgeTestRequest = `{"host":"example.com","paths":["/a"]}`

// collectWithTimeout runs collectWpPurgeFile in a goroutine so a blocking read
// fails the test instead of hanging the run.
func collectWithTimeout(t *testing.T, path string, limit time.Duration) (*wpPurgeItem, bool) {
	t.Helper()
	ch := make(chan *wpPurgeItem, 1)
	go func() { ch <- collectWpPurgeFile(path, slog.Default()) }()
	select {
	case it := <-ch:
		return it, true
	case <-time.After(limit):
		return nil, false
	}
}

func TestWpPurgeCollect_SymlinkToValidRequestRefused(t *testing.T) {
	spool, other := t.TempDir(), t.TempDir()
	target := filepath.Join(other, "real.json")
	if err := os.WriteFile(target, []byte(wpPurgeTestRequest), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(spool, "req.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if it := collectWpPurgeFile(link, slog.Default()); it != nil {
		t.Fatalf("symlink entry accepted: %+v", it)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("link target must be left alone: %v", err)
	}
}

func TestWpPurgeCollect_SymlinkToHugeSparseFileRefusedFast(t *testing.T) {
	spool, other := t.TempDir(), t.TempDir()
	target := filepath.Join(other, "huge")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(target, 1<<30); err != nil {
		t.Fatalf("sparse file: %v", err)
	}
	link := filepath.Join(spool, "req.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	it, done := collectWithTimeout(t, link, 5*time.Second)
	if !done {
		t.Fatal("collect did not return")
	}
	if it != nil {
		t.Fatalf("symlink to huge file accepted: %+v", it)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("took %v, want under 1s", d)
	}
}

func TestWpPurgeCollect_FIFORefusedWithoutBlocking(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "req.json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	it, done := collectWithTimeout(t, fifo, 2*time.Second)
	if !done {
		t.Fatal("collect blocked on a FIFO")
	}
	if it != nil {
		t.Fatalf("FIFO accepted: %+v", it)
	}
}

func TestWpPurgeCollect_OversizeRefusedAndRemoved(t *testing.T) {
	p := filepath.Join(t.TempDir(), "req.json")
	if err := os.WriteFile(p, make([]byte, wpPurgeMaxFileBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if it := collectWpPurgeFile(p, slog.Default()); it != nil {
		t.Fatalf("oversize accepted: %+v", it)
	}
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Fatalf("oversize file not removed: %v", err)
	}
}

func TestWpPurgeCollect_ValidRequestUnchanged(t *testing.T) {
	p := filepath.Join(t.TempDir(), "req.json")
	if err := os.WriteFile(p, []byte(wpPurgeTestRequest), 0o600); err != nil {
		t.Fatal(err)
	}
	it := collectWpPurgeFile(p, slog.Default())
	if it == nil {
		t.Fatal("valid request refused")
	}
	if it.uid != uint64(os.Getuid()) || it.host != "example.com" || len(it.paths) != 1 || it.path != p {
		t.Fatalf("unexpected item: %+v", it)
	}
	if _, err := os.Lstat(p); err != nil {
		t.Fatalf("valid request must stay for the coalescing pass: %v", err)
	}
}

// The entry is swapped between a valid request, a FIFO and a link to a huge
// sparse file while collect runs, the way a tenant can after the tick's Lstat.
// A reader that opens the path twice or without O_NOFOLLOW/O_NONBLOCK blocks
// or reads the huge target.
func TestWpPurgeCollect_EntrySwappedWhileCollecting(t *testing.T) {
	spool, stage := t.TempDir(), t.TempDir()
	path := filepath.Join(spool, "req.json")
	good := filepath.Join(stage, "good")
	if err := os.WriteFile(good, []byte(wpPurgeTestRequest), 0o600); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(stage, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	huge := filepath.Join(stage, "huge")
	if err := os.WriteFile(huge, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(huge, 1<<30); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	flipDone := make(chan struct{})
	go func() {
		defer close(flipDone)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			_ = os.Remove(path)
			switch i % 3 {
			case 0:
				_ = os.Link(good, path)
			case 1:
				_ = os.Link(fifo, path)
			default:
				_ = os.Symlink(huge, path)
			}
		}
	}()
	defer func() { close(stop); <-flipDone }()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, done := collectWithTimeout(t, path, 2*time.Second); !done {
			t.Fatal("collect blocked on a swapped entry")
		}
	}
}
