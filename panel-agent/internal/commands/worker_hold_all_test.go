package commands

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

const holdJobB = "01JFWZ2X8M3N4P5Q6R7S8T9V1A"

func holdUnit(id string) string { return "jabali-worker-" + id + ".service" }

// holdFake replaces systemctl: respond gives a call's stdout and exit code.
// Every call is recorded in env.calls.
func holdFake(env *workerTestEnv, respond func(call []string) (string, int)) {
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		call := append([]string{name}, args...)
		env.calls = append(env.calls, call)
		stdout, code := respond(call)
		return exec.CommandContext(ctx, "sh", "-c", `printf '%s' "$1"; exit "$2"`, "sh", stdout, fmt.Sprint(code))
	}
}

// holdStates answers is-active with state for every unit, one line each, and
// exits 3 as systemctl does when a unit is not active.
func holdStates(state string) func([]string) (string, int) {
	return func(call []string) (string, int) {
		if call[1] == "is-active" {
			return strings.Repeat(state+"\n", len(call)-2), 3
		}
		return "", 0
	}
}

func shrinkHoldGrace(t *testing.T, grace time.Duration) {
	t.Helper()
	pg, pk, pp := holdAllGrace, holdAllKillWait, holdAllPoll
	holdAllGrace, holdAllKillWait, holdAllPoll = grace, grace, time.Millisecond
	t.Cleanup(func() { holdAllGrace, holdAllKillWait, holdAllPoll = pg, pk, pp })
}

func holdAll(t *testing.T, username string) (any, error) {
	t.Helper()
	return workerCall(t, workerHoldAllHandler, agentwire.WorkerUserParams{Username: username})
}

// callsOf returns the recorded systemctl calls of one verb.
func (e *workerTestEnv) callsOf(verb string) [][]string {
	var out [][]string
	for _, c := range e.calls {
		if len(c) > 1 && c[1] == verb {
			out = append(out, c)
		}
	}
	return out
}

func TestWorkerHoldAll_OneCallPerStepForOneAccountOnly(t *testing.T) {
	env := newWorkerTestEnv(t)
	for _, id := range []string{workerJob1, workerJob2, workerJob3} {
		plantWorkerUnit(t, env, id, "alice")
	}
	plantWorkerUnit(t, env, holdJobB, "bob")
	shrinkHoldGrace(t, 50*time.Millisecond)
	holdFake(env, holdStates("active"))
	if _, err := holdAll(t, "alice"); err == nil {
		t.Fatal("units stayed active: want an error")
	}
	want := []string{holdUnit(workerJob1), holdUnit(workerJob2), holdUnit(workerJob3)}
	for verb, skip := range map[string]int{"disable": 2, "stop": 3, "kill": 4} {
		calls := env.callsOf(verb)
		if len(calls) != 1 {
			t.Fatalf("%s calls = %d, want 1: %v", verb, len(calls), env.joined())
		}
		if got := calls[0][skip:]; strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s units = %v, want %v", verb, got, want)
		}
	}
	for _, c := range env.joined() {
		if strings.Contains(c, holdJobB) {
			t.Errorf("another account's unit in argv: %s", c)
		}
	}
}

// The exact argv of each step, in order: the kill comes after the queued
// stop job, or systemd would restart the killed unit.
func TestWorkerHoldAll_ExactArgvInOrder(t *testing.T) {
	env := newWorkerTestEnv(t)
	plantWorkerUnit(t, env, workerJob1, "alice")
	shrinkHoldGrace(t, 20*time.Millisecond)
	holdFake(env, holdStates("active"))
	_, _ = holdAll(t, "alice")
	u := holdUnit(workerJob1)
	want := []string{
		"systemctl disable " + u,
		"systemctl stop --no-block " + u,
		"systemctl kill --kill-whom=all --signal=SIGKILL " + u,
	}
	var got []string
	for _, c := range env.joined() {
		if !strings.HasPrefix(c, "systemctl is-active") {
			got = append(got, c)
		}
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestWorkerHoldAll_NeverStoppingErrorsWithinGrace(t *testing.T) {
	env := newWorkerTestEnv(t)
	plantWorkerUnit(t, env, workerJob1, "alice")
	plantWorkerUnit(t, env, workerJob2, "alice")
	shrinkHoldGrace(t, 100*time.Millisecond)
	holdFake(env, holdStates("active"))
	start := time.Now()
	if _, err := holdAll(t, "alice"); err == nil {
		t.Fatal("want an error")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v for a 100ms grace", d)
	}
	if n := len(env.callsOf("kill")); n != 1 {
		t.Errorf("kill calls = %d, want 1", n)
	}
}

// After the kill the units still run: an error naming the count.
func TestWorkerHoldAll_StillRunningAfterKillIsAnError(t *testing.T) {
	env := newWorkerTestEnv(t)
	plantWorkerUnit(t, env, workerJob1, "alice")
	plantWorkerUnit(t, env, workerJob2, "alice")
	shrinkHoldGrace(t, 20*time.Millisecond)
	holdFake(env, holdStates("active"))
	_, err := holdAll(t, "alice")
	if err == nil || !strings.Contains(err.Error(), "2 of 2 units still running") {
		t.Fatalf("err = %v, want '2 of 2 units still running'", err)
	}
}

func TestWorkerHoldAll_StoppedInGraceNeedsNoKill(t *testing.T) {
	env := newWorkerTestEnv(t)
	plantWorkerUnit(t, env, workerJob1, "alice")
	plantWorkerUnit(t, env, workerJob2, "alice")
	shrinkHoldGrace(t, time.Second)
	n := 0
	holdFake(env, func(call []string) (string, int) {
		if call[1] != "is-active" {
			return "", 0
		}
		n++
		if n == 1 { // still stopping on the first look
			return "deactivating\ninactive\n", 3
		}
		return "inactive\nfailed\n", 3
	})
	res, err := holdAll(t, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if k := len(env.callsOf("kill")); k != 0 {
		t.Errorf("kill calls = %d, want 0", k)
	}
	if r := res.(*workerHoldAllResponse); r.Units != 2 || r.Killed != 0 {
		t.Errorf("response = %+v", r)
	}
}

func TestWorkerHoldAll_RefusesBadUsernameBeforeAnything(t *testing.T) {
	env := newWorkerTestEnv(t)
	plantWorkerUnit(t, env, workerJob1, "alice")
	for _, name := range []string{"a*", "root", "../x", "", "a?", "a[b]", "sysacct", "nobody"} {
		if _, err := holdAll(t, name); err == nil {
			t.Errorf("%q accepted", name)
		}
	}
	if len(env.calls) != 0 {
		t.Errorf("systemctl ran: %v", env.joined())
	}
}

func TestWorkerHoldAll_NoUnitsRunsNothing(t *testing.T) {
	env := newWorkerTestEnv(t)
	plantWorkerUnit(t, env, holdJobB, "bob")
	res, err := holdAll(t, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if r := res.(*workerHoldAllResponse); r.Units != 0 || r.Killed != 0 {
		t.Errorf("response = %+v", r)
	}
	if len(env.calls) != 0 {
		t.Errorf("systemctl ran: %v", env.joined())
	}
}

// is-active exits 3 when a unit is not active; its stdout still counts.
func TestWorkerHoldAll_IsActiveExit3WithInactiveIsSuccess(t *testing.T) {
	env := newWorkerTestEnv(t)
	plantWorkerUnit(t, env, workerJob1, "alice")
	plantWorkerUnit(t, env, workerJob2, "alice")
	holdFake(env, holdStates("inactive"))
	if _, err := holdAll(t, "alice"); err != nil {
		t.Fatal(err)
	}
	if k := len(env.callsOf("kill")); k != 0 {
		t.Errorf("kill calls = %d, want 0", k)
	}
}

func TestWorkerHoldAll_ShortIsActiveOutputKillsAll(t *testing.T) {
	env := newWorkerTestEnv(t)
	for _, id := range []string{workerJob1, workerJob2, workerJob3} {
		plantWorkerUnit(t, env, id, "alice")
	}
	shrinkHoldGrace(t, 20*time.Millisecond)
	holdFake(env, func(call []string) (string, int) {
		if call[1] == "is-active" {
			return "inactive\ninactive\n", 3
		}
		return "", 0
	})
	if _, err := holdAll(t, "alice"); err == nil {
		t.Fatal("want an error")
	}
	kills := env.callsOf("kill")
	if len(kills) != 1 || len(kills[0]) != 4+3 {
		t.Fatalf("kill calls = %v, want one listing all 3 units", kills)
	}
}

// A killed unit reads deactivating until systemd has reaped it: that is a
// wait, not a failure.
func TestWorkerHoldAll_KilledUnitsGetTimeToBeReaped(t *testing.T) {
	env := newWorkerTestEnv(t)
	plantWorkerUnit(t, env, workerJob1, "alice")
	plantWorkerUnit(t, env, workerJob2, "alice")
	shrinkHoldGrace(t, 20*time.Millisecond)
	holdAllKillWait = time.Second
	killed, looks := false, 0
	holdFake(env, func(call []string) (string, int) {
		switch call[1] {
		case "kill":
			killed = true
		case "is-active":
			if !killed {
				return strings.Repeat("active\n", len(call)-2), 0
			}
			if looks++; looks == 1 {
				return "deactivating\ndeactivating\n", 3
			}
			return "failed\nfailed\n", 3
		}
		return "", 0
	})
	res, err := holdAll(t, "alice")
	if err != nil {
		t.Fatalf("killed units reaped a moment later: err = %v", err)
	}
	if r := res.(*workerHoldAllResponse); r.Units != 2 || r.Killed != 2 {
		t.Errorf("response = %+v", r)
	}
}

// Every state but inactive and failed is running, the empty line included.
func TestWorkerHoldAll_EveryOtherStateIsRunning(t *testing.T) {
	for _, state := range []string{"active", "activating", "deactivating", "reloading", "refreshing", "unknown", ""} {
		t.Run(state, func(t *testing.T) {
			env := newWorkerTestEnv(t)
			plantWorkerUnit(t, env, workerJob1, "alice")
			plantWorkerUnit(t, env, workerJob2, "alice")
			plantWorkerUnit(t, env, workerJob3, "alice")
			shrinkHoldGrace(t, 20*time.Millisecond)
			holdFake(env, func(call []string) (string, int) {
				if call[1] == "is-active" {
					return "inactive\n" + state + "\nfailed\n", 3
				}
				return "", 0
			})
			if _, err := holdAll(t, "alice"); err == nil {
				t.Errorf("%q left running: want an error", state)
			}
			kills := env.callsOf("kill")
			if len(kills) != 1 || len(kills[0]) != 4+1 || kills[0][4] != holdUnit(workerJob2) {
				t.Errorf("kill calls = %v, want one listing only %s", kills, holdUnit(workerJob2))
			}
		})
	}
}

func TestWorkerHoldAll_OnlyInactiveAndFailedCountAsStopped(t *testing.T) {
	env := newWorkerTestEnv(t)
	plantWorkerUnit(t, env, workerJob1, "alice")
	plantWorkerUnit(t, env, workerJob2, "alice")
	plantWorkerUnit(t, env, workerJob3, "alice")
	shrinkHoldGrace(t, 20*time.Millisecond)
	holdFake(env, func(call []string) (string, int) {
		if call[1] == "is-active" {
			return "inactive\nactivating\nfailed\n", 3
		}
		return "", 0
	})
	_, _ = holdAll(t, "alice")
	kills := env.callsOf("kill")
	if len(kills) != 1 || len(kills[0]) != 4+1 || kills[0][4] != holdUnit(workerJob2) {
		t.Errorf("kill calls = %v, want one listing only %s", kills, holdUnit(workerJob2))
	}
}

func TestWorkerHoldAll_ErrorIsBoundedAndHasNoNames(t *testing.T) {
	env := newWorkerTestEnv(t)
	for i := 0; i < 1000; i++ {
		plantWorkerUnit(t, env, fmt.Sprintf("01JFWZ2X8M3N4P5Q6R7S%06d", i)[:26], "alice")
	}
	shrinkHoldGrace(t, 20*time.Millisecond)
	holdFake(env, func(call []string) (string, int) {
		switch call[1] {
		case "disable":
			return "", 1
		case "is-active":
			return strings.Repeat("active\n", len(call)-2), 3
		}
		return "", 0
	})
	_, err := holdAll(t, "alice")
	if err == nil {
		t.Fatal("want an error")
	}
	msg := err.Error()
	if len(msg) > 512 {
		t.Errorf("error is %d bytes", len(msg))
	}
	if strings.Contains(msg, "01JFWZ") || strings.Contains(msg, "jabali-worker") {
		t.Errorf("error names a unit: %v", err)
	}
	if !strings.Contains(msg, "disable failed") || !strings.Contains(msg, "1000 of 1000 units still running") {
		t.Errorf("error = %v", err)
	}
}

func TestWorkerHoldAll_UnreadableUnitFileStopsTheRestAndErrors(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	env := newWorkerTestEnv(t)
	plantWorkerUnit(t, env, workerJob1, "alice")
	bad := plantWorkerUnit(t, env, workerJob2, "alice")
	plantWorkerUnit(t, env, holdJobB, "bob")
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(bad, 0o644) })
	holdFake(env, holdStates("inactive"))
	_, err := holdAll(t, "alice")
	if err == nil || !strings.Contains(err.Error(), "1 unit files unreadable") {
		t.Fatalf("err = %v", err)
	}
	stops := env.callsOf("stop")
	if len(stops) != 1 || len(stops[0]) != 4 || stops[0][3] != holdUnit(workerJob1) {
		t.Errorf("stop calls = %v, want one listing only the readable unit", stops)
	}
	for _, c := range env.joined() {
		if strings.Contains(c, holdJobB) || strings.Contains(c, workerJob2) {
			t.Errorf("unreadable or other account's unit in argv: %s", c)
		}
	}
}
