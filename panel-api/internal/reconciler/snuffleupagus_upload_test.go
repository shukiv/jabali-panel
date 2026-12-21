package reconciler

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

const uploadRule = `sp.upload_validation.script("/usr/local/libexec/jabali/jabali-upload-scan")`

func withRepoBundle(t *testing.T, scriptUsable bool) {
	t.Helper()
	prevDir, prevUsable := snufBundleDir, snufScriptUsable
	snufBundleDir = repoSnufBundle
	snufScriptUsable = func(string) bool { return scriptUsable }
	t.Cleanup(func() { snufBundleDir, snufScriptUsable = prevDir, prevUsable })
}

func render(t *testing.T, mode models.SnuffleupagusMode, ov []models.SnuffleupagusRuleOverride) string {
	t.Helper()
	out, err := (&SnuffleupagusReconciler{}).renderActiveRules(mode, ov)
	if err != nil {
		t.Fatalf("renderActiveRules(%s): %v", mode, err)
	}
	return string(out)
}

var allModes = []models.SnuffleupagusMode{models.SnuffleupagusModeOff, models.SnuffleupagusModeSimulation, models.SnuffleupagusModeEnforce}

// directives returns the rendered lines that are not comments.
func directives(s string) []string {
	var out []string
	for _, ln := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(ln); t != "" && !strings.HasPrefix(t, "#") {
			out = append(out, t)
		}
	}
	return out
}

// The upload scan blocks a match whatever the PHP Defense mode, off (the
// default) included; disabling its rule is how it is turned off.
func TestRenderActiveRules_UploadScanEnforcedInEveryMode(t *testing.T) {
	withRepoBundle(t, true)
	for _, mode := range allModes {
		s := render(t, mode, nil)
		if !strings.Contains(s, "\n"+uploadRule+".enable();\n") {
			t.Errorf("%s render must enforce the upload scan:\n%s", mode, s)
		}
		if strings.Contains(s, uploadRule+".simulation()") {
			t.Errorf("%s render must not make the upload scan log-only", mode)
		}
	}
	if d := directives(render(t, models.SnuffleupagusModeOff, nil)); len(d) != 1 || d[0] != uploadRule+".enable();" {
		t.Errorf("off render must load the upload scan and nothing else, got %q", d)
	}
}

// With the script missing Snuffleupagus rejects the whole rules file (no rule
// applies), and a script PHP can't exec rejects every upload.
func TestRenderActiveRules_UploadScanLeftOutWithoutScript(t *testing.T) {
	withRepoBundle(t, false)
	for _, mode := range allModes {
		s := render(t, mode, nil)
		for _, line := range strings.Split(s, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "sp.upload_validation") {
				t.Errorf("%s render loads the upload scan without its script: %s", mode, line)
			}
		}
		if !strings.Contains(s, "# SKIPPED, script not installed: "+uploadRule) {
			t.Errorf("%s render must say why the upload scan is out", mode)
		}
		if mode != models.SnuffleupagusModeOff && !strings.Contains(s, `sp.disable_function.function("system")`) {
			t.Errorf("%s render must still load the other rules", mode)
		}
		if mode == models.SnuffleupagusModeOff && len(directives(s)) != 0 {
			t.Errorf("off render without the script must load no rule, got %q", directives(s))
		}
	}
}

// "Disable rule" is the false-positive escape hatch for the upload scan too.
func TestRenderActiveRules_UploadScanCanBeDisabled(t *testing.T) {
	withRepoBundle(t, true)
	data, err := os.ReadFile(filepath.Join(repoSnufBundle, "20-upload-scan.rules"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for i, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "sp.upload_validation") {
			n = i + 1
		}
	}
	if n == 0 {
		t.Fatal("20-upload-scan.rules has no sp.upload_validation line")
	}
	ov := []models.SnuffleupagusRuleOverride{{
		RuleName: "20-upload-scan.rules#" + strconv.Itoa(n) + " sp.upload_validation:/usr/local/libexec/jabali/jabali-upload-scan",
		SetAt:    time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
	}}
	for _, mode := range allModes {
		s := render(t, mode, ov)
		if !strings.Contains(s, "# DISABLED by operator: "+uploadRule) || strings.Contains(s, "\n"+uploadRule) {
			t.Errorf("%s: a disabled upload scan must be commented out:\n%s", mode, s)
		}
	}
	if d := directives(render(t, models.SnuffleupagusModeOff, ov)); len(d) != 0 {
		t.Errorf("off with the upload scan disabled must load no rule, got %q", d)
	}
}

func TestSnufScriptUsable(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/bash\n"), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, c := range []struct {
		path string
		want bool
	}{
		{write("ok", 0o755), true},
		{write("owner-only", 0o700), false},
		{write("no-exec", 0o644), false},
		{filepath.Join(dir, "missing"), false},
		{dir, false},
	} {
		if got := snufScriptUsable(c.path); got != c.want {
			t.Errorf("snufScriptUsable(%s) = %v, want %v", filepath.Base(c.path), got, c.want)
		}
	}
}
