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
)

var updateTestUnits = []string{"jabali-agent", "jabali-panel"}

func TestUpdateLock_SecondRunFailsUntilReleased(t *testing.T) {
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

func TestWaitServicesActive_AllActive(t *testing.T) {
	state := func(context.Context, string) string { return "active" }
	if err := waitServicesActive(context.Background(), state, updateTestUnits, time.Second, time.Millisecond); err != nil {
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
	if err := waitServicesActive(context.Background(), state, updateTestUnits, time.Second, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if calls["jabali-panel"] != 3 {
		t.Fatalf("jabali-panel polled %d times, want 3", calls["jabali-panel"])
	}
}

func TestWaitServicesActive_NamesTheFailedUnit(t *testing.T) {
	state := func(_ context.Context, unit string) string {
		if unit == "jabali-panel" {
			return "failed"
		}
		return "active"
	}
	err := waitServicesActive(context.Background(), state, updateTestUnits, 20*time.Millisecond, time.Millisecond)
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
	err := waitServicesActive(ctx, state, updateTestUnits, time.Minute, time.Minute)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("returned after %s", d)
	}
}
