package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// The stop watch ends a copy whose processes have been stopped for the limit
// in all. It reads only the process table, here a fake one.

// writeStat puts a stat line for pid in the fake process table proc.
func writeStat(t *testing.T, proc string, pid int, comm string, state byte, ppid int) {
	t.Helper()
	dir := filepath.Join(proc, fmt.Sprint(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf("%d (%s) %c %d 1 1 0 -1 4194304 0 0 0 0\n", pid, comm, state, ppid)
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
}

// copyTable is a copy started as pid 100 (rsync), its child 101 and
// grandchild 102, and an unrelated process 200; every one in state.
func copyTable(t *testing.T, proc string, states map[int]byte) {
	t.Helper()
	tree := []struct {
		pid, ppid int
		comm      string
	}{{100, 1, "rsync"}, {101, 100, "rsync"}, {102, 101, "rsync) x (y"}, {200, 1, "other"}}
	for _, p := range tree {
		st, ok := states[p.pid]
		if !ok {
			st = 'S'
		}
		writeStat(t, proc, p.pid, p.comm, st, p.ppid)
	}
}

func TestStoppedUnder(t *testing.T) {
	for _, c := range []struct {
		name   string
		states map[int]byte
		want   bool
	}{
		{"the started process stopped", map[int]byte{100: 'T'}, true},
		{"a child stopped", map[int]byte{101: 'T'}, true},
		{"a grandchild traced and stopped (name with parentheses)", map[int]byte{102: 't'}, true},
		{"running, sleeping and in disk I/O", map[int]byte{100: 'R', 101: 'S', 102: 'D'}, false},
		{"only an unrelated process stopped", map[int]byte{200: 'T'}, false},
	} {
		proc := t.TempDir()
		copyTable(t, proc, c.states)
		if got := stoppedUnder(proc, 100); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// observe adds a tick per look while something is stopped, across separate
// stops, and fires at the limit; it never fires while nothing is stopped.
func TestStopWatch_AddsUpSeparateStops(t *testing.T) {
	proc := t.TempDir()
	w := &stopWatch{proc: proc, pid: 100, tick: 5 * time.Second, limit: 15 * time.Second}
	for i, s := range []struct {
		state byte
		fire  bool
	}{
		{'R', false}, {'S', false}, {'D', false}, {'S', false},
		{'T', false}, {'S', false}, {'R', false}, // 5 s stopped
		{'t', false}, {'D', false}, // 10 s
		{'T', true}, // 15 s: the limit
	} {
		copyTable(t, proc, map[int]byte{101: s.state})
		if got := w.observe(); got != s.fire {
			t.Fatalf("look %d (state %c, %v stopped so far): fired %v, want %v", i, s.state, w.stopped, got, s.fire)
		}
	}
}

// A copy whose started process stays stopped is cancelled at the limit and
// explained as a copy that stopped responding.
func TestRunAccountCopy_StoppedCopyIsCancelled(t *testing.T) {
	proc := t.TempDir()
	prevProc, prevTick, prevLimit := stopWatchProc, stopWatchTick, stopWatchLimit
	stopWatchProc, stopWatchTick, stopWatchLimit = proc, 20*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { stopWatchProc, stopWatchTick, stopWatchLimit = prevProc, prevTick, prevLimit })

	start := time.Now()
	out, err := runAccountCopy(context.Background(), func(ctx context.Context) *exec.Cmd {
		// The process enters itself in the fake table as stopped, then waits.
		return exec.CommandContext(ctx, "sh", "-c",
			`mkdir -p "$0/$$" && echo "$$ (rsync) T 1 1 1 0" > "$0/$$/stat" && exec sleep 30`, proc)
	})
	if took := time.Since(start); took > 15*time.Second {
		t.Fatalf("the stopped copy ran %v", took)
	}
	if !errors.Is(err, errCopyStalled) {
		t.Fatalf("err %v (out %q), want errCopyStalled", err, out)
	}
	if got := copyStopped(context.Background(), err, out, "restore", "restored"); got != restoreStall {
		t.Errorf("%q, want the stall message", got)
	}
}

// A copy that runs (not stopped) is never cancelled by the watch.
func TestRunAccountCopy_RunningCopyIsLeftAlone(t *testing.T) {
	proc := t.TempDir()
	prevProc, prevTick, prevLimit := stopWatchProc, stopWatchTick, stopWatchLimit
	stopWatchProc, stopWatchTick, stopWatchLimit = proc, 10*time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() { stopWatchProc, stopWatchTick, stopWatchLimit = prevProc, prevTick, prevLimit })

	_, err := runAccountCopy(context.Background(), func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c",
			`mkdir -p "$0/$$" && echo "$$ (rsync) D 1 1 1 0" > "$0/$$/stat" && sleep 0.3`, proc)
	})
	if err != nil {
		t.Errorf("a running copy ended with %v", err)
	}
}
