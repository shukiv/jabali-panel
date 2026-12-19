package commands

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCronTimerHealthy(t *testing.T) {
	for _, tc := range []struct {
		name string
		out  string
		want bool
	}{
		{"active enabled", "ActiveState=active\nUnitFileState=enabled\n", true},
		{"reverse order", "UnitFileState=enabled\nActiveState=active", true},
		{"active disabled", "ActiveState=active\nUnitFileState=disabled", false},
		{"inactive enabled", "ActiveState=inactive\nUnitFileState=enabled", false},
		{"failed", "ActiveState=failed\nUnitFileState=enabled", false},
		{"empty", "", false},
		{"extra", "Description=timer\nActiveState=active\nLoadState=loaded\nUnitFileState=enabled\n", true},
		{"runtime enabled", "ActiveState=active\nUnitFileState=enabled-runtime", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cronTimerHealthy(tc.out); got != tc.want {
				t.Errorf("cronTimerHealthy(%q) = %v, want %v", tc.out, got, tc.want)
			}
		})
	}
}

func TestSystemctlUserExecOutputUsesSameArgv(t *testing.T) {
	prev := execCommandContext
	t.Cleanup(func() { execCommandContext = prev })
	var got []string
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		got = append([]string{name}, args...)
		return exec.CommandContext(ctx, "sh", "-c", `printf '%b' 'ActiveState=active\nUnitFileState=enabled\n'`)
	}
	out, err := systemctlUserExecOutput(context.Background(), "alice", "/run/user/1001", "show", "-p", "ActiveState", "-p", "UnitFileState", "jabali-cron-"+cronTestJob+".timer")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"sudo", "-u", "alice", "env", "XDG_RUNTIME_DIR=/run/user/1001", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1001/bus", "systemctl", "--user", "show", "-p", "ActiveState", "-p", "UnitFileState", "jabali-cron-" + cronTestJob + ".timer"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %#v, want %#v", got, want)
	}
	if !cronTimerHealthy(out) {
		t.Fatalf("show output = %q", out)
	}
}

func TestApplyRootCronReenablesUnhealthyIdenticalUnits(t *testing.T) {
	prevExec, prevDir := execCommandContext, rootCronUnitDir
	t.Cleanup(func() { execCommandContext, rootCronUnitDir = prevExec, prevDir })
	rootCronUnitDir = t.TempDir()
	var calls [][]string
	var showOutputs []string
	failEnable, failShow := false, false
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		calls = append(calls, append([]string{name}, args...))
		if len(args) > 0 && args[0] == "show" {
			if failShow {
				failShow = false
				return exec.CommandContext(ctx, "sh", "-c", `echo fake show failure >&2; exit 1`)
			}
			out := ""
			if len(showOutputs) > 0 {
				out, showOutputs = showOutputs[0], showOutputs[1:]
			}
			return exec.CommandContext(ctx, "sh", "-c", "printf %b "+shellQuoteTest(out))
		}
		if len(args) > 0 && args[0] == "enable" && failEnable {
			failEnable = false
			return exec.CommandContext(ctx, "sh", "-c", `echo fake failure >&2; exit 1`)
		}
		return exec.CommandContext(ctx, "true")
	}
	apply := func(schedule string) (*cronApplyResponse, error) {
		t.Helper()
		res, err := applyRootCron(context.Background(), cronApplyParams{JobID: cronTestJob, Name: "root job", Command: "php /root/job.php", Schedule: schedule})
		if err != nil {
			return nil, err
		}
		return res.(*cronApplyResponse), nil
	}
	failEnable = true
	if _, err := apply("0 * * * *"); err == nil {
		t.Fatal("first enable failure was not returned")
	}
	if !hasRootCalls(calls, "enable", "--now", "jabali-cron-"+cronTestJob+".timer") {
		t.Fatalf("first apply did not attempt enable --now: %#v", calls)
	}
	for _, ext := range []string{".service", ".timer"} {
		if _, err := os.Stat(filepath.Join(rootCronUnitDir, "jabali-cron-"+cronTestJob+ext)); err != nil {
			t.Fatalf("unit %s was not written: %v", ext, err)
		}
	}
	calls = nil
	showOutputs = []string{"ActiveState=inactive\nUnitFileState=disabled\n"}
	resp, err := apply("0 * * * *")
	if err != nil || resp.NoChange {
		t.Fatalf("inactive apply = %+v, %v; want reapply", resp, err)
	}
	if !hasRootCalls(calls, "daemon-reload") || !hasRootCalls(calls, "enable", "--now", "jabali-cron-"+cronTestJob+".timer") {
		t.Fatalf("inactive calls = %#v", calls)
	}
	calls = nil
	showOutputs = []string{"UnitFileState=enabled\nActiveState=active\n"}
	resp, err = apply("0 * * * *")
	if err != nil || !resp.NoChange {
		t.Fatalf("healthy apply = %+v, %v; want no-change", resp, err)
	}
	if hasRootCalls(calls, "daemon-reload") || hasRootCalls(calls, "enable") {
		t.Fatalf("healthy timer reinstalled: %#v", calls)
	}
	calls = nil
	failShow = true
	resp, err = apply("0 * * * *")
	if err != nil || resp.NoChange || !hasRootCalls(calls, "daemon-reload") {
		t.Fatalf("failed show did not re-enable: response=%+v err=%v calls=%#v", resp, err, calls)
	}
}

func TestApplyRootCronInvalidScheduleDoesNotCallSystemctl(t *testing.T) {
	prevExec, prevDir := execCommandContext, rootCronUnitDir
	t.Cleanup(func() { execCommandContext, rootCronUnitDir = prevExec, prevDir })
	rootCronUnitDir = t.TempDir()
	var calls [][]string
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		calls = append(calls, append([]string{name}, args...))
		return exec.CommandContext(ctx, "true")
	}
	_, err := applyRootCron(context.Background(), cronApplyParams{JobID: cronTestJob, Name: "bad", Command: "php /root/job.php", Schedule: "invalid"})
	if err == nil {
		t.Fatal("invalid schedule accepted")
	}
	if len(calls) != 0 {
		t.Fatalf("systemctl called before schedule validation: %#v", calls)
	}
}

func hasRootCalls(calls [][]string, args ...string) bool {
	for _, c := range calls {
		if strings.Join(c[1:], " ") == strings.Join(args, " ") {
			return true
		}
	}
	return false
}
func shellQuoteTest(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
