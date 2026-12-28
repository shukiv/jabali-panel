package commands

import (
	"context"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// scopeRecorder replaces execCommandContext: the tenant's systemd-run runs
// script (a shell snippet), every other command succeeds. It logs each call.
type scopeRecorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *scopeRecorder) install(t *testing.T, script string) {
	t.Helper()
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		r.mu.Lock()
		r.calls = append(r.calls, name+" "+strings.Join(args, " "))
		r.mu.Unlock()
		switch {
		case name == "systemd-run":
			return exec.CommandContext(ctx, "sh", "-c", script)
		case name == "systemctl" && argsHave(args, "show"):
			return exec.CommandContext(ctx, "sh", "-c", "exit 1") // no unit: direct run
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { execCommandContext = prev })
}

func (r *scopeRecorder) lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

var runNowUnitRe = regexp.MustCompile(`--unit=(jabali-runnow-[a-z0-9_-]+-[0-9]+\.scope) `)

// assertRunNowScopeStopped checks the run got its own unit and that the same
// unit was stopped afterwards.
func assertRunNowScopeStopped(t *testing.T, r *scopeRecorder) {
	t.Helper()
	var unit string
	stopped := false
	for _, c := range r.lines() {
		if strings.HasPrefix(c, "systemd-run ") {
			if m := runNowUnitRe.FindStringSubmatch(c); m != nil {
				unit = m[1]
			}
		}
	}
	if unit == "" {
		t.Fatalf("no --unit=jabali-runnow-<user>-<n>.scope in %q", r.lines())
	}
	for _, c := range r.lines() {
		if c == "systemctl stop "+unit {
			stopped = true
		}
	}
	if !stopped {
		t.Fatalf("unit %s was not stopped; calls %q", unit, r.lines())
	}
}

func TestCronRunNow_TenantRunHasItsOwnScopeAndStopsIt(t *testing.T) {
	r := &scopeRecorder{}
	r.install(t, "echo ok")
	if _, err := runNowAs(t, context.Background(), nil); err != nil {
		t.Fatalf("run_now: %v", err)
	}
	assertRunNowScopeStopped(t, r)
}

func TestCronRunNow_FailedRunStopsItsScope(t *testing.T) {
	r := &scopeRecorder{}
	r.install(t, "exit 3")
	out, err := runNowAs(t, context.Background(), nil)
	if err != nil {
		t.Fatalf("run_now: %v", err)
	}
	if out["exit_code"] != float64(3) {
		t.Fatalf("exit_code = %v", out["exit_code"])
	}
	assertRunNowScopeStopped(t, r)
}

func TestCronRunNow_CancelledRunStopsItsScope(t *testing.T) {
	r := &scopeRecorder{}
	r.install(t, "exec sleep 30")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	if _, err := runNowAs(t, ctx, nil); err != nil {
		t.Fatalf("run_now: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("a cancelled run took %v", d)
	}
	assertRunNowScopeStopped(t, r)
}

func TestCronRunNow_RootRunHasNoScopeAndNoStop(t *testing.T) {
	r := &scopeRecorder{}
	r.install(t, "true")
	if _, err := rootRunNow(t, nil); err != nil {
		t.Fatalf("run_now: %v", err)
	}
	for _, c := range r.lines() {
		if strings.HasPrefix(c, "systemd-run ") || strings.HasPrefix(c, "systemctl stop") {
			t.Fatalf("a root job runs without a scope: %q", c)
		}
	}
}

// After the timeout kill the output copy may still be writing: the result is
// read once it has finished. Run with -race: a read during the copy is a race.
func TestPythonAppRun_TimeoutReadsOutputAfterTheCopyEnded(t *testing.T) {
	prevT, prevW, prevX := pythonRunTimeout, pythonRunKillWait, execCommandContext
	pythonRunTimeout, pythonRunKillWait = 200*time.Millisecond, 300*time.Millisecond
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		// The shell is killed; its background writer keeps the output open.
		return exec.CommandContext(ctx, "sh", "-c", "(while :; do echo x; sleep 0.01; done) & wait")
	}
	t.Cleanup(func() { pythonRunTimeout, pythonRunKillWait, execCommandContext = prevT, prevW, prevX })

	out, err := runAsUserInDir(context.Background(), "alice", "", "/usr/bin/true")
	if err == nil || err.Error() != "timed out" {
		t.Fatalf("err = %v, want timed out", err)
	}
	if out == "" {
		t.Fatal("the output written before the kill is lost")
	}
}

// When Wait has not returned within the bound, the output buffer must not be
// read at all: the copy may still be writing. Run with -race.
func TestPythonAppRun_TimeoutWithoutWaitDoesNotReadOutput(t *testing.T) {
	prevT, prevW, prevB, prevX := pythonRunTimeout, pythonRunKillWait, pythonRunKillWaitBound, execCommandContext
	pythonRunTimeout, pythonRunKillWait, pythonRunKillWaitBound = 100*time.Millisecond, 3*time.Second, 100*time.Millisecond
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		// The kill ends the exec'd sleep; the background writer keeps the pipe open.
		return exec.CommandContext(ctx, "sh", "-c", "(while echo x; do sleep 0.01; done) & exec sleep 100")
	}
	t.Cleanup(func() {
		pythonRunTimeout, pythonRunKillWait, pythonRunKillWaitBound, execCommandContext = prevT, prevW, prevB, prevX
	})

	out, err := runAsUserInDir(context.Background(), "alice", "", "/usr/bin/true")
	if err == nil || err.Error() != "timed out" {
		t.Fatalf("err = %v, want timed out", err)
	}
	if out != "(output unavailable: timed out)" {
		t.Fatalf("out = %q, want the unavailable marker", out)
	}
}
