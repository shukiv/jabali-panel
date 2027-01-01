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
		name  string
		props map[string]string
		want  bool
	}{
		{"active enabled", map[string]string{"ActiveState": "active", "UnitFileState": "enabled"}, true},
		{"active disabled", map[string]string{"ActiveState": "active", "UnitFileState": "disabled"}, false},
		{"inactive enabled", map[string]string{"ActiveState": "inactive", "UnitFileState": "enabled"}, false},
		{"failed", map[string]string{"ActiveState": "failed", "UnitFileState": "enabled"}, false},
		{"empty", map[string]string{}, false},
		{"extra", map[string]string{"Description": "timer", "ActiveState": "active", "LoadState": "loaded", "UnitFileState": "enabled"}, true},
		{"runtime enabled", map[string]string{"ActiveState": "active", "UnitFileState": "enabled-runtime"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cronTimerHealthy(tc.props); got != tc.want {
				t.Errorf("cronTimerHealthy(%v) = %v, want %v", tc.props, got, tc.want)
			}
		})
	}
}

func TestCronTimerHealthReadUsesSystemManager(t *testing.T) {
	prev := execCommandContext
	t.Cleanup(func() { execCommandContext = prev })
	var got []string
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		got = append([]string{name}, args...)
		return exec.CommandContext(ctx, "sh", "-c", `printf '%b' 'ActiveState=active\nUnitFileState=enabled\n'`)
	}
	props, err := cronUnitProps(context.Background(), systemCronScope(), "jabali-cron-"+cronTestJob+".timer", "ActiveState", "UnitFileState")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"systemctl", "show", "jabali-cron-" + cronTestJob + ".timer", "--no-pager", "-p", "ActiveState", "-p", "UnitFileState"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %#v, want %#v", got, want)
	}
	if got[0] == "sudo" {
		t.Fatalf("health read invoked sudo: %#v", got)
	}
	if !cronTimerHealthy(props) {
		t.Fatalf("show properties = %#v", props)
	}
}

func TestApplyRootCronReenablesUnhealthyIdenticalUnits(t *testing.T) {
	prevExec, prevDir, prevPam := execCommandContext, rootCronUnitDir, pamCronConfigPath
	t.Cleanup(func() { execCommandContext, rootCronUnitDir, pamCronConfigPath = prevExec, prevDir, prevPam })
	useTempCronEnvDir(t)
	rootCronUnitDir = t.TempDir()
	pamCronConfigPath = filepath.Join(rootCronUnitDir, "pam.d", "jabali-cron")
	os.MkdirAll(filepath.Dir(pamCronConfigPath), 0755)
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
	if !hasRootCalls(calls, "show", "jabali-cron-"+cronTestJob+".timer", "--no-pager", "-p", "ActiveState", "-p", "UnitFileState") {
		t.Fatalf("healthy check used unexpected show argv: %#v", calls)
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
	prevExec, prevDir, prevPam := execCommandContext, rootCronUnitDir, pamCronConfigPath
	t.Cleanup(func() { execCommandContext, rootCronUnitDir, pamCronConfigPath = prevExec, prevDir, prevPam })
	useTempCronEnvDir(t)
	rootCronUnitDir = t.TempDir()
	pamCronConfigPath = filepath.Join(rootCronUnitDir, "pam.d", "jabali-cron")
	os.MkdirAll(filepath.Dir(pamCronConfigPath), 0755)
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
