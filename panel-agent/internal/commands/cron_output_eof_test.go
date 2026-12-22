package commands

import (
	"context"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/cronvalidate"
)

// PID 1 opens a system unit's output stream, so a final line without a
// newline still carries the trusted _SYSTEMD_UNIT field (GH #2120).

// hasSeq reports whether want appears in args as a contiguous run.
func hasSeq(args, want []string) bool {
	for i := 0; i+len(want) <= len(args); i++ {
		match := true
		for j, w := range want {
			if args[i+j] != w {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func TestCronUnit_TagsItsOutputWithTheJobsIdentifier(t *testing.T) {
	php := &cronvalidate.Command{Argv: []string{"php8.3", "/home/alice/domains/x/public_html/task.php"}}
	unit := buildCronServiceContent(runNowTestJobID, "task", []*cronvalidate.Command{php}, "alice", []string{"/home/alice/domains/x/public_html"}, "alice")

	if !strings.Contains(unit, "\nSyslogIdentifier=jabali-cron-"+runNowTestJobID+"\n") {
		t.Fatalf("the unit must tag its output with the job's identifier:\n%s", unit)
	}
	if i, j := strings.Index(unit, "[Service]"), strings.Index(unit, "SyslogIdentifier="); j < i {
		t.Fatalf("SyslogIdentifier= must be in [Service]:\n%s", unit)
	}
}

func TestCronRunNow_ReadsTheLineAJobWritesAsItExits(t *testing.T) {
	f := &cronExecFake{
		showBefore:  "LoadState=loaded\nActiveState=inactive",
		startScript: "true",
		showAfter:   "Result=success\nExecMainCode=1\nExecMainStatus=0\nConditionResult=yes",
		journal:     "Flush cache in progress...<br>Cache flushed successfully.",
	}
	f.install(t)

	if _, err := runNowAs(t, context.Background(), map[string]any{"wait_seconds": 5}); err != nil {
		t.Fatalf("run_now: %v", err)
	}
	call := f.journalCall()
	if call == nil {
		t.Fatal("the run's output was never read from the journal")
	}
	if !hasSeq(call, []string{"journalctl", "_SYSTEMD_UNIT=" + cronUnitName(runNowTestJobID), "--since"}) {
		t.Fatalf("want the system unit alone, got %q", call)
	}
	assertNoManagerLines(t, call)
}

// assertNoManagerLines fails when a Run now read would take the manager's
// "Starting…" / "Finished…" lines: the output is the job's own.
func assertNoManagerLines(t *testing.T, call []string) {
	t.Helper()
	for _, a := range call[1:] {
		if strings.HasPrefix(a, "USER_UNIT=") || strings.HasPrefix(a, "UNIT=") {
			t.Errorf("Run now output must not take the manager's lines (%q): %q", a, call)
		}
	}
}

// A root job's last line keeps _SYSTEMD_UNIT (journald trusts the unit name a
// root stream announces), so its Run now read stays on the unit alone: no
// term another account could match by setting a field it controls.
func TestCronRunNow_RootJobReadStaysOnItsUnit(t *testing.T) {
	f := &cronExecFake{
		showBefore:  "LoadState=loaded\nActiveState=inactive",
		startScript: "true",
		showAfter:   "Result=success\nExecMainCode=1\nExecMainStatus=0\nConditionResult=yes",
		journal:     "report written",
	}
	f.install(t)

	if _, err := rootRunNow(t, nil); err != nil {
		t.Fatalf("run_now: %v", err)
	}
	call := f.journalCall()
	if call == nil {
		t.Fatal("the run's output was never read from the journal")
	}
	since := -1
	for i, a := range call {
		if a == "--since" {
			since = i
		}
	}
	want := []string{"journalctl", "_SYSTEMD_UNIT=jabali-cron-" + runNowTestJobID + ".service"}
	if since != len(want) || !hasSeq(call, want) {
		t.Fatalf("a root job's output must be read by its unit alone; got %q", call)
	}
}
