package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func useSnuffleupagusTempPaths(t *testing.T) {
	t.Helper()
	root := usePHPDefenseTempPaths(t)
	oldPath, oldDir := snuffleupagusActiveRulesPath, snuffleupagusActiveRulesDir
	oldBin, oldLib := snuffleupagusPHPBinPrefix, snuffleupagusLibRoot
	snuffleupagusActiveRulesPath = phpDefenseActiveRulesPath
	snuffleupagusActiveRulesDir = filepath.Dir(snuffleupagusActiveRulesPath)
	snuffleupagusPHPBinPrefix = filepath.Join(root, "bin", "php")
	snuffleupagusLibRoot = filepath.Join(root, "lib")
	t.Cleanup(func() {
		snuffleupagusActiveRulesPath, snuffleupagusActiveRulesDir = oldPath, oldDir
		snuffleupagusPHPBinPrefix, snuffleupagusLibRoot = oldBin, oldLib
	})
}

func writeSnuffleupagusFixture(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func installSnuffleupagusFixture(t *testing.T, minor string) {
	t.Helper()
	writeSnuffleupagusFixture(t, filepath.Join(phpEtcRoot, minor, "cli/conf.d/30-jabali-snuffleupagus.ini"), "")
	writeSnuffleupagusFixture(t, snuffleupagusPHPBinPrefix+minor, "")
	writeSnuffleupagusFixture(t, filepath.Join(snuffleupagusLibRoot, minor, "snuffleupagus.so"), "")
}

func stubSnuffleupagusExec(t *testing.T, run func(context.Context, string, ...string) *exec.Cmd) {
	t.Helper()
	prev := execCommandContext
	execCommandContext = run
	t.Cleanup(func() { execCommandContext = prev })
}

const snuffleupagusConfigError = "Fatal error: [snuffleupagus][config][log] Unexpected keyword 'bogus' in candidate.rules:2 in Unknown on line 0\n" +
	"Fatal error: [snuffleupagus][config][log] Invalid configuration file in Unknown on line 0\n"

// cat emits the supplied diagnostics and exits 1 because the second file is absent.
func fakeSnuffleupagusReject(ctx context.Context, diagnostics string) *exec.Cmd {
	return exec.CommandContext(ctx, "cat", diagnostics, diagnostics+".missing")
}

func TestSnuffleupagusValidate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reject bool
	}{
		{name: "rejects_later_minor", reject: true},
		{name: "accepts_all_minors"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useSnuffleupagusTempPaths(t)
			installSnuffleupagusFixture(t, "8.3")
			installSnuffleupagusFixture(t, "8.4")
			rules := writeSnuffleupagusFixture(t, filepath.Join(t.TempDir(), "candidate rules"), "# mode=enforce\n")
			diagnostics := writeSnuffleupagusFixture(t, filepath.Join(t.TempDir(), "diagnostics"), snuffleupagusConfigError+"Could not startup.\n")
			var calls []string
			stubSnuffleupagusExec(t, func(ctx context.Context, name string, args ...string) *exec.Cmd {
				if name != snuffleupagusPHPBinPrefix+"8.3" && name != snuffleupagusPHPBinPrefix+"8.4" {
					t.Fatalf("unexpected command %q %q", name, args)
				}
				minor := strings.TrimPrefix(name, snuffleupagusPHPBinPrefix)
				calls = append(calls, minor)
				want := []string{"-n", "-d", "extension=" + filepath.Join(snuffleupagusLibRoot, minor, "snuffleupagus.so"),
					"-d", "sp.configuration_file=" + rules, "-r", "exit(0);"}
				if !reflect.DeepEqual(args, want) {
					t.Errorf("PHP %s arguments = %q, want %q", minor, args, want)
				}
				deadline, ok := ctx.Deadline()
				if remaining := time.Until(deadline); !ok || remaining < 14*time.Second || remaining > 15*time.Second {
					t.Errorf("PHP %s deadline has %v remaining, want 15s", minor, remaining)
				}
				if tc.reject && minor == "8.4" {
					return fakeSnuffleupagusReject(ctx, diagnostics)
				}
				return exec.CommandContext(ctx, "true")
			})
			err := validateSnuffleupagusRules(context.Background(), rules)
			if tc.reject {
				want := "PHP 8.4 rejects the PHP Defense rules: " + strings.TrimSuffix(snuffleupagusConfigError, "\n")
				if err == nil || err.Error() != want {
					t.Errorf("validation error = %v, want %q", err, want)
				}
			} else if err != nil {
				t.Errorf("valid rules rejected: %v", err)
			}
			if !reflect.DeepEqual(calls, []string{"8.3", "8.4"}) {
				t.Errorf("PHP minors checked = %v, want [8.3 8.4]", calls)
			}
		})
	}
}

func TestSnuffleupagusValidateNoInstalledMinor(t *testing.T) {
	useSnuffleupagusTempPaths(t)
	writeSnuffleupagusFixture(t, filepath.Join(phpEtcRoot, "8.3", "cli/php.ini"), "")
	writeSnuffleupagusFixture(t, filepath.Join(snuffleupagusLibRoot, "8.3", "snuffleupagus.so"), "")
	writeSnuffleupagusFixture(t, filepath.Join(phpEtcRoot, "8.4", "cli/php.ini"), "")
	writeSnuffleupagusFixture(t, snuffleupagusPHPBinPrefix+"8.4", "")
	installSnuffleupagusFixture(t, "not-a-minor")
	stubSnuffleupagusExec(t, func(_ context.Context, name string, args ...string) *exec.Cmd {
		t.Fatalf("unexpected command %q %q", name, args)
		return nil
	})
	if err := validateSnuffleupagusRules(context.Background(), snuffleupagusActiveRulesPath); err != nil {
		t.Fatal(err)
	}
}

func TestSnuffleupagusValidateTimeout(t *testing.T) {
	useSnuffleupagusTempPaths(t)
	installSnuffleupagusFixture(t, "8.4")
	stubSnuffleupagusExec(t, func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sleep", "30")
	})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := validateSnuffleupagusRules(ctx, snuffleupagusActiveRulesPath)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.HasPrefix(err.Error(), "PHP 8.4 rejects the PHP Defense rules: ") {
		t.Fatalf("validation error = %v, want a PHP 8.4 timeout", err)
	}
}

func TestSnuffleupagusValidateCapsDiagnostics(t *testing.T) {
	useSnuffleupagusTempPaths(t)
	installSnuffleupagusFixture(t, "8.4")
	diagnostics := writeSnuffleupagusFixture(t, filepath.Join(t.TempDir(), "diagnostics"),
		"noise\n[config] fi\x00rst\r\n[config] sec\u0085ond\n[config] third\n[config] fourth\n")
	stubSnuffleupagusExec(t, func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return fakeSnuffleupagusReject(ctx, diagnostics)
	})
	err := validateSnuffleupagusRules(context.Background(), snuffleupagusActiveRulesPath)
	want := "PHP 8.4 rejects the PHP Defense rules: [config] first\n[config] second\n[config] third"
	if err == nil || err.Error() != want {
		t.Fatalf("validation error = %v, want %q", err, want)
	}

	writeSnuffleupagusFixture(t, diagnostics, "[config] "+strings.Repeat("文", 1024)+"\n")
	err = validateSnuffleupagusRules(context.Background(), snuffleupagusActiveRulesPath)
	if err == nil || len(err.Error()) > 1024 || !utf8.ValidString(err.Error()) {
		t.Fatalf("validation error did not fit in 1 KiB of valid UTF-8: %q", err)
	}
}

func TestSnuffleupagusApplyValidatesBeforePublishing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		reject bool
	}{
		{name: "invalid", body: "# mode=enforce\nsp.bogus();\n", reject: true},
		{name: "valid", body: "# mode=simulation\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useSnuffleupagusTempPaths(t)
			installSnuffleupagusFixture(t, "8.4")
			writeSnuffleupagusFixture(t, filepath.Join(phpEtcRoot, "8.4", "fpm/pool.d/jabali-example.conf"), "")
			poolPath := writeSnuffleupagusFixture(t, phpDefensePoolRulesPath("example"), phpDefenseAllowHeader+"exec\n")
			diagnostics := writeSnuffleupagusFixture(t, filepath.Join(t.TempDir(), "diagnostics"), snuffleupagusConfigError)
			units := writeSnuffleupagusFixture(t, filepath.Join(t.TempDir(), "units"), "jabali-fpm@example.service loaded active running\n")
			read := func(path string) string {
				t.Helper()
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			oldActive, oldPool := read(snuffleupagusActiveRulesPath), read(poolPath)
			var calls []string
			stubSnuffleupagusExec(t, func(ctx context.Context, name string, args ...string) *exec.Cmd {
				switch name {
				case snuffleupagusPHPBinPrefix + "8.4":
					calls = append(calls, "php")
					if got := read(snuffleupagusActiveRulesPath); got != oldActive {
						t.Error("active rules changed before validation")
					}
					candidate := strings.TrimPrefix(args[4], "sp.configuration_file=")
					if candidate == snuffleupagusActiveRulesPath || filepath.Dir(candidate) != snuffleupagusActiveRulesDir || read(candidate) != tc.body {
						t.Fatalf("PHP did not receive the staged candidate: %q", candidate)
					}
					if tc.reject {
						return fakeSnuffleupagusReject(ctx, diagnostics)
					}
					return exec.CommandContext(ctx, "true")
				case "systemctl":
					calls = append(calls, strings.Join(args, " "))
					if tc.reject {
						t.Errorf("systemctl called for invalid rules: %q", args)
					}
					if args[0] == "list-units" {
						return exec.CommandContext(ctx, "cat", units)
					}
					if got := read(snuffleupagusActiveRulesPath); got != tc.body {
						t.Error("pool reloaded before the candidate was published")
					}
					if got := read(poolPath); !strings.Contains(got, tc.body) {
						t.Error("pool reloaded before its copy was rebuilt")
					}
					return exec.CommandContext(ctx, "true")
				default:
					t.Fatalf("unexpected command %q %q", name, args)
					return nil
				}
			})
			raw, err := json.Marshal(snuffleupagusApplyParams{Body: tc.body})
			if err != nil {
				t.Fatal(err)
			}
			_, err = snuffleupagusApplyHandler(context.Background(), raw)
			wantCalls := []string{"php"}
			if tc.reject {
				if err == nil || !strings.Contains(err.Error(), "Unexpected keyword 'bogus'") {
					t.Errorf("apply error = %v, want the invalid rule diagnostic", err)
				}
				if read(snuffleupagusActiveRulesPath) != oldActive || read(poolPath) != oldPool {
					t.Error("invalid rules changed the active file or pool copy")
				}
			} else {
				if err != nil {
					t.Errorf("apply valid rules: %v", err)
				}
				if got := read(snuffleupagusActiveRulesPath); got != tc.body {
					t.Errorf("active rules = %q, want %q", got, tc.body)
				}
				wantCalls = append(wantCalls, "list-units jabali-fpm@*.service --no-legend --no-pager --state=loaded",
					"is-active jabali-fpm@example.service", // the pool's config-test gate
					"reload-or-restart jabali-fpm@example.service")
			}
			if !reflect.DeepEqual(calls, wantCalls) {
				t.Errorf("apply command sequence = %q, want %q", calls, wantCalls)
			}
			temps, err := filepath.Glob(filepath.Join(snuffleupagusActiveRulesDir, ".active.rules.*.tmp"))
			if err != nil || len(temps) != 0 {
				t.Errorf("staged rules cleanup: files %v, error %v", temps, err)
			}
		})
	}
}

func TestSnuffleupagusStatusMode(t *testing.T) {
	const simulatedRule = "sp.disable_function.function(\"example\").drop().simulation();\n"
	for _, tc := range []struct{ name, body, mode string }{
		{name: "enforce_header", body: "# mode=enforce rendered_at=2026-12-20\n" + simulatedRule, mode: "enforce"},
		{name: "off_header", body: "# mode=off\n" + simulatedRule, mode: "off"},
		{name: "legacy_simulation", body: simulatedRule, mode: "simulation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useSnuffleupagusTempPaths(t)
			writeSnuffleupagusFixture(t, snuffleupagusActiveRulesPath, tc.body)
			got, err := snuffleupagusStatusHandler(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			status := got.(snuffleupagusStatusResponse)
			if status.Mode != tc.mode || status.Enabled != (tc.mode != "off") {
				t.Errorf("status = %+v, want mode %q and enabled %t", status, tc.mode, tc.mode != "off")
			}
		})
	}
}

func TestSnuffleupagusStatusPHPVersions(t *testing.T) {
	useSnuffleupagusTempPaths(t)
	installSnuffleupagusFixture(t, "8.2")
	installSnuffleupagusFixture(t, "8.3")
	writeSnuffleupagusFixture(t, filepath.Join(phpEtcRoot, "8.3", "fpm/conf.d/30-jabali-snuffleupagus.ini"), "")
	writeSnuffleupagusFixture(t, filepath.Join(phpEtcRoot, "8.4", "fpm/conf.d/30-jabali-snuffleupagus.ini"), "")
	writeSnuffleupagusFixture(t, snuffleupagusPHPBinPrefix+"8.4", "")
	writeSnuffleupagusFixture(t, filepath.Join(phpEtcRoot, "8.5", "fpm/php.ini"), "")
	got, err := snuffleupagusStatusHandler(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []snuffleupagusPhpVersionStat{
		{Minor: "8.2", ExtensionSO: filepath.Join(snuffleupagusLibRoot, "8.2", "snuffleupagus.so"), Loaded: false},
		{Minor: "8.3", ExtensionSO: filepath.Join(snuffleupagusLibRoot, "8.3", "snuffleupagus.so"), Loaded: true},
		{Minor: "8.4", ExtensionSO: filepath.Join(snuffleupagusLibRoot, "8.4", "snuffleupagus.so"), Loaded: false},
	}
	if versions := got.(snuffleupagusStatusResponse).PhpVersionsLoaded; !reflect.DeepEqual(versions, want) {
		t.Errorf("PHP versions = %+v, want %+v", versions, want)
	}
}
