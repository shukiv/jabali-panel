package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

var updateTestUnits = []string{"jabali-agent", "jabali-panel"}

// allowAnyLockOwner lets a test that doesn't run as root use its own lock file.
func allowAnyLockOwner(t *testing.T) {
	t.Helper()
	orig := lockFileOwnerOK
	lockFileOwnerOK = func(*unix.Stat_t) error { return nil }
	t.Cleanup(func() { lockFileOwnerOK = orig })
}

func TestUpdateLock_SecondRunFailsUntilReleased(t *testing.T) {
	allowAnyLockOwner(t)
	path := filepath.Join(t.TempDir(), "update.lock")
	release, err := acquireUpdateLock(path)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	// Twice: a refused run must leave the holder's pid in the file.
	for range 2 {
		second, err := acquireUpdateLock(path)
		if err == nil {
			second()
			t.Fatal("second acquire succeeded while the lock was held")
		}
		if want := fmt.Sprintf("another update is running (pid %d)", os.Getpid()); err.Error() != want {
			t.Fatalf("second acquire: got %q, want %q", err, want)
		}
	}
	release()
	release, err = acquireUpdateLock(path)
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	release()
}

func TestUpdateLock_RefusesSymlink(t *testing.T) {
	allowAnyLockOwner(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "update.lock")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if release, err := acquireUpdateLock(link); err == nil {
		release()
		t.Fatal("acquire followed a symlink")
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "keep me" {
		t.Fatalf("symlink target changed to %q", got)
	}
}

func TestUpdateLock_RootOwnedFilePasses(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: only root can create a root-owned lock file")
	}
	path := filepath.Join(t.TempDir(), "update.lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	release, err := acquireUpdateLock(path)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func TestUpdateLock_RefusesWritableByOthers(t *testing.T) {
	allowAnyLockOwner(t)
	path := filepath.Join(t.TempDir(), "update.lock")
	if err := os.WriteFile(path, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Chmod, not the WriteFile mode: the umask would clear the write bits.
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	release, err := acquireUpdateLock(path)
	if err == nil {
		release()
		t.Fatal("acquired a lock file that anyone can write to")
	}
	if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "group/other writable") {
		t.Fatalf("error does not name the path and the reason: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "keep me" {
		t.Fatalf("lock file changed to %q", got)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o666 {
		t.Fatalf("lock file mode changed to %o", fi.Mode().Perm())
	}
}

func TestUpdateLock_RefusesOtherOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "update.lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	uid := os.Geteuid()
	if uid == 0 {
		uid = 65534
		if err := os.Chown(path, uid, -1); err != nil {
			t.Fatal(err)
		}
	}
	release, err := acquireUpdateLock(path)
	if err == nil {
		release()
		t.Fatal("acquired a lock file that root does not own")
	}
	if want := fmt.Sprintf("update lock %s: owned by uid %d, not root", path, uid); err.Error() != want {
		t.Fatalf("got %q, want %q", err, want)
	}
}

func TestWaitServicesActive_AllActive(t *testing.T) {
	state := func(context.Context, string) string { return "active" }
	if err := waitServicesActive(context.Background(), state, updateTestUnits, time.Second, time.Millisecond, 0); err != nil {
		t.Fatal(err)
	}
}

func TestWaitServicesActive_WaitsForActivating(t *testing.T) {
	calls := map[string]int{}
	state := func(_ context.Context, unit string) string {
		calls[unit]++
		if calls[unit] <= 2 {
			return "activating"
		}
		return "active"
	}
	if err := waitServicesActive(context.Background(), state, updateTestUnits, time.Second, time.Millisecond, 0); err != nil {
		t.Fatal(err)
	}
	if calls["jabali-panel"] != 3 {
		t.Fatalf("jabali-panel polled %d times, want 3", calls["jabali-panel"])
	}
}

func TestWaitServicesActive_SteadyActiveSettles(t *testing.T) {
	const settle = 5 * time.Millisecond
	state := func(context.Context, string) string { return "active" }
	start := time.Now()
	if err := waitServicesActive(context.Background(), state, updateTestUnits, 5*time.Second, time.Millisecond, settle); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < settle {
		t.Fatalf("passed after %s, before the %s settle time", d, settle)
	}
}

func TestWaitServicesActive_RestartStartsSettleAgain(t *testing.T) {
	const settle = 20 * time.Millisecond
	states := []string{"active", "failed", "activating"}
	calls := 0
	var lastBad time.Time
	state := func(_ context.Context, unit string) string {
		if unit != "jabali-panel" {
			return "active"
		}
		calls++
		if calls > len(states) {
			return "active"
		}
		if s := states[calls-1]; s != "active" {
			lastBad = time.Now()
			return s
		}
		return "active"
	}
	if err := waitServicesActive(context.Background(), state, updateTestUnits, 5*time.Second, time.Millisecond, settle); err != nil {
		t.Fatal(err)
	}
	if calls <= len(states) {
		t.Fatalf("passed after %d readings, before the restart was over", calls)
	}
	if d := time.Since(lastBad); d < settle {
		t.Fatalf("passed %s after the last restart, before the %s settle time", d, settle)
	}
}

func TestWaitServicesActive_CrashLoopFails(t *testing.T) {
	calls := 0
	state := func(_ context.Context, unit string) string {
		if unit != "jabali-panel" {
			return "active"
		}
		calls++
		if calls%2 == 1 {
			return "active"
		}
		return "failed"
	}
	err := waitServicesActive(context.Background(), state, updateTestUnits, 50*time.Millisecond, time.Millisecond, 5*time.Millisecond)
	if err == nil {
		t.Fatal("no error for a jabali-panel that keeps restarting")
	}
	if !strings.Contains(err.Error(), "jabali-panel") || !strings.Contains(err.Error(), "failed") {
		t.Fatalf("error does not name jabali-panel and its failed state: %v", err)
	}
	if strings.Contains(err.Error(), "jabali-agent") {
		t.Fatalf("error names the healthy jabali-agent: %v", err)
	}
}

func TestWaitServicesActive_NamesTheFailedUnit(t *testing.T) {
	state := func(_ context.Context, unit string) string {
		if unit == "jabali-panel" {
			return "failed"
		}
		return "active"
	}
	err := waitServicesActive(context.Background(), state, updateTestUnits, 20*time.Millisecond, time.Millisecond, 0)
	if err == nil {
		t.Fatal("no error for a failed jabali-panel")
	}
	want := "jabali-panel is not running after the update (state: failed); see: journalctl -u jabali-panel -n 50"
	if err.Error() != want {
		t.Fatalf("got %q, want %q", err, want)
	}
	if strings.Contains(err.Error(), "jabali-agent") {
		t.Fatalf("error names the healthy jabali-agent: %v", err)
	}
}

func TestWaitServicesActive_StopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	state := func(context.Context, string) string { return "failed" }
	start := time.Now()
	err := waitServicesActive(ctx, state, updateTestUnits, time.Minute, time.Minute, 0)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("returned after %s", d)
	}
}
