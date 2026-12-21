package reconciler

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

const (
	trialHeader    = "# --- trial rules: log only ---"
	overrideHeader = "# --- operator overrides ---"
	trialBaseDrop  = `sp.disable_function.function("putenv").param("assignment").value_r("LD_")`
)

func TestSnuffleupagusTrialModesAndOrder(t *testing.T) {
	withRepoBundle(t, true)
	for _, mode := range allModes {
		t.Run(string(mode), func(t *testing.T) {
			rendered := render(t, mode, []models.SnuffleupagusRuleOverride{{RuleName: "00-base.rules#1", Enabled: true}})
			if mode == models.SnuffleupagusModeOff {
				if strings.Contains(rendered, "trial:") || strings.Contains(rendered, trialHeader) {
					t.Error("off mode rendered trial rules")
				}
				return
			}

			const lastActive = "# (reconciler emits per-rule disable directives here)"
			before, after, found := strings.Cut(rendered, trialHeader)
			if !found || !strings.HasSuffix(strings.TrimSpace(before), lastActive) {
				t.Fatal("trial header must follow the last active line")
			}
			if strings.Contains(before, `alias("trial:`) || strings.Contains(before, ".allow();") || strings.Contains(before, "# --- trial:") {
				t.Error("trial rules appeared before the trial header")
			}
			trial, _, found := strings.Cut(after, overrideHeader)
			if !found || !strings.Contains(trial, trialBaseDrop) {
				t.Error("trial rules must appear before the operator override block")
			}
		})
	}
}

func TestSnuffleupagusTrialDropsAreLogOnly(t *testing.T) {
	withRepoBundle(t, true)
	alias := regexp.MustCompile(`\.alias\("trial:pending/[^/" ]+\.rules#[1-9][0-9]*"\)\.drop\(\)\.simulation\(\);$`)
	for _, mode := range []models.SnuffleupagusMode{models.SnuffleupagusModeSimulation, models.SnuffleupagusModeEnforce} {
		t.Run(string(mode), func(t *testing.T) {
			_, trial, _ := strings.Cut(render(t, mode, nil), trialHeader)
			drops := 0
			for _, line := range directives(trial) {
				if strings.HasPrefix(line, "sp.disable_function.") && !strings.HasSuffix(line, ".allow();") {
					drops++
					if !alias.MatchString(line) {
						t.Errorf("trial drop lacks a pending source alias or simulation suffix: %s", line)
					}
				}
			}
			if drops == 0 {
				t.Error("no trial drops rendered")
			}
		})
	}
}

func TestSnuffleupagusTrialAllowsFirst(t *testing.T) {
	withRepoBundle(t, true)
	_, trial, _ := strings.Cut(render(t, models.SnuffleupagusModeEnforce, nil), trialHeader)
	const wpAllow = `sp.disable_function.function("ini_set").param("option").value("memory_limit").filename_r(".*/wp-(includes|admin)/.*").allow();`
	allow := strings.Index(trial, "\n"+wpAllow+"\n")
	drop := strings.Index(trial, "\n"+trialBaseDrop+".alias(")
	if allow < 0 || drop < 0 || allow >= drop {
		t.Fatal("WordPress allow must precede the first base trial drop")
	}
	for _, line := range directives(trial[drop:]) {
		if strings.HasSuffix(line, ".allow();") {
			t.Errorf("trial allow after the first base trial drop: %s", line)
		}
	}
}

func TestSnuffleupagusTrialNoMarker(t *testing.T) {
	withRepoBundle(t, true)
	rendered := render(t, models.SnuffleupagusModeEnforce, nil)
	const iniSet = `sp.disable_function.function("ini_set").param("option")`
	for _, option := range []string{`.value("memory_limit")`, `.value_r("error_log")`, `.value_r("error_reporting")`, `.value_r("display_errors")`} {
		line := iniSet + option
		if !strings.Contains(rendered, "# SKIPPED trial (trial: no): "+line+".drop();\n") || strings.Contains(rendered, "\n"+line+".alias(") {
			t.Errorf("trial must skip %s", line)
		}
	}
	if !strings.Contains(rendered, "\n"+iniSet+`.value("include_path").alias("trial:pending/`) {
		t.Error("the unmarked include_path drop must run in trial mode")
	}
}

func TestSnuffleupagusTrialEvalBlacklist(t *testing.T) {
	const active = `sp.eval_blacklist.list("system");`
	const pending = `sp.eval_blacklist.list("exec");`
	for _, tc := range []struct {
		name, active string
		overrides    []models.SnuffleupagusRuleOverride
		want         string
	}{
		{name: "no active", want: `sp.eval_blacklist.list("exec").simulation();`},
		{name: "active wins", active: "  " + active, want: "# SKIPPED trial (active eval_blacklist): " + pending},
		{name: "active disabled", active: active, overrides: []models.SnuffleupagusRuleOverride{{RuleName: "00-active.rules#1 sp.eval_blacklist:system"}}, want: `sp.eval_blacklist.list("exec").simulation();`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useSnuffleupagusTrialBundle(t, map[string]string{"00-active.rules": tc.active, "pending/00-base.rules": pending})
			_, trial, _ := strings.Cut(render(t, models.SnuffleupagusModeEnforce, tc.overrides), trialHeader)
			if !strings.Contains(trial, "\n"+tc.want+"\n") || strings.Contains(trial, "\n"+pending+"\n") {
				t.Errorf("trial eval blacklist should render as %q, got %q", tc.want, trial)
			}
		})
	}
}

func TestSnuffleupagusTrialDirectiveHandling(t *testing.T) {
	const prefixed = `sp.disable_function.function("test").alias("existing").drop();`
	const simulated = `sp.disable_function.function("test").drop().simulation();`
	const global = `sp.global.secret_key("x");`
	const adjacent = `sp.disable_function.function("adjacent").drop();`
	const separated = `sp.disable_function.function("separated").drop();`
	useSnuffleupagusTrialBundle(t, map[string]string{
		"pending/00-base.rules": strings.Join([]string{prefixed, simulated, global, "  # trial: no  ", adjacent, "# trial: no", "", separated}, "\n"),
	})
	_, trial, _ := strings.Cut(render(t, models.SnuffleupagusModeEnforce, nil), trialHeader)
	for _, want := range []string{
		"# SKIPPED trial (has alias): " + prefixed,
		`sp.disable_function.function("test").alias("trial:pending/00-base.rules#2").drop().simulation();`,
		"# SKIPPED trial (not a function rule): " + global,
		"# SKIPPED trial (trial: no): " + adjacent,
		`sp.disable_function.function("separated").alias("trial:pending/00-base.rules#8").drop().simulation();`,
	} {
		if !strings.Contains(trial, "\n"+want+"\n") {
			t.Errorf("trial lacks %q, got %q", want, trial)
		}
	}
	if got := len(directives(trial)); got != 2 {
		t.Errorf("trial should emit two simulated rules, got %d", got)
	}
}

func TestSnuffleupagusTrialOverrideUsesPendingPrefix(t *testing.T) {
	withRepoBundle(t, true)
	data, err := os.ReadFile(filepath.Join(repoSnufBundle, "pending", "00-base.rules"))
	if err != nil {
		t.Fatal(err)
	}
	var key string
	for i, line := range strings.Split(string(data), "\n") {
		if line == trialBaseDrop+".drop();" {
			key = "00-base.rules#" + strconv.Itoa(i+1)
			break
		}
	}
	if key == "" {
		t.Fatal("missing base trial fixture rule in the repo bundle")
	}
	const disabled = "\n# DISABLED by operator: " + trialBaseDrop + ".drop();\n"
	enabled := "\n" + trialBaseDrop + `.alias("trial:pending/` + key + `").drop().simulation();` + "\n"
	for _, name := range []string{"pending/" + key, "pending/" + key + " sp.disable_function:putenv", key + " sp.disable_function:putenv"} {
		t.Run(name, func(t *testing.T) {
			rendered := render(t, models.SnuffleupagusModeEnforce, []models.SnuffleupagusRuleOverride{{RuleName: name}})
			wantDisabled := strings.HasPrefix(name, "pending/")
			if strings.Contains(rendered, disabled) != wantDisabled || strings.Contains(rendered, enabled) == wantDisabled {
				t.Errorf("override %q: trial disabled should be %v", name, wantDisabled)
			}
		})
	}
}

func TestSnuffleupagusTrialMissingPendingDirectory(t *testing.T) {
	const active = `sp.disable_function.function("phpinfo").drop();`
	useSnuffleupagusTrialBundle(t, map[string]string{"00-active.rules": active})
	rendered := render(t, models.SnuffleupagusModeEnforce, nil)
	if !strings.Contains(rendered, active) || strings.Contains(rendered, trialHeader) || strings.Contains(rendered, "trial:") {
		t.Fatalf("expected active rules only, got %q", rendered)
	}
}

func useSnuffleupagusTrialBundle(t *testing.T, files map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for name, contents := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prev := snufBundleDir
	snufBundleDir = dir
	t.Cleanup(func() { snufBundleDir = prev })
}
