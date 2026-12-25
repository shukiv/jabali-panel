package commands

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// An app unit already on disk from before the PHP socket directory was hidden
// is rewritten and the app restarted once; the next apply leaves it alone.
func TestApplyAppUnit_StaleUnitRestartsOnce(t *testing.T) {
	dir := t.TempDir()
	prevDir, prevExec := pythonAppUnitDir, execCommandContext
	pythonAppUnitDir = dir
	var calls []string
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { pythonAppUnitDir, execCommandContext = prevDir, prevExec })

	envPath := filepath.Join(dir, "app.env")
	unit := renderAppUnit(appUnitSpec{Runtime: "node", AppID: "01ABC", Username: "alice", AppRoot: "/home/alice/app", EnvPath: envPath, Start: "/usr/bin/true"})
	stale := strings.Replace(unit, "InaccessiblePaths=-/run/php\n", "", 1)
	if stale == unit {
		t.Fatal("rendered unit has no /run/php line")
	}
	if err := os.WriteFile(envPath, nil, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, pythonAppUnitName("01ABC")), []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}

	restarts := func() int {
		n := 0
		for _, c := range calls {
			if strings.HasPrefix(c, "systemctl restart ") {
				n++
			}
		}
		return n
	}
	res, err := applyAppUnit(context.Background(), "01ABC", envPath, "", unit, false)
	if err != nil || !res.Restarted || restarts() != 1 {
		t.Fatalf("stale unit: res=%+v err=%v calls=%v", res, err, calls)
	}
	got, _ := os.ReadFile(filepath.Join(dir, pythonAppUnitName("01ABC")))
	if string(got) != unit {
		t.Fatalf("unit not rewritten:\n%s", got)
	}
	calls = nil
	res, err = applyAppUnit(context.Background(), "01ABC", envPath, "", unit, false)
	if err != nil || res.Restarted || restarts() != 0 {
		t.Fatalf("second apply: res=%+v err=%v calls=%v", res, err, calls)
	}
}
