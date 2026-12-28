package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// A pool whose config does not pass `php-fpm -t` is not started, restarted or
// reloaded by any door; its sockets go when its master is not running, so its
// sites answer 502 at once instead of waiting on a socket nothing serves.

const confTestErrLine = "ERROR: [pool jabali-alice] unknown entry 'pm.bogus'"

// failConfTest makes the config test fail with confTestErrLine, or pass.
func failConfTest(t *testing.T, fail bool) {
	t.Helper()
	prev := fpmConfigTestFn
	fpmConfigTestFn = func(context.Context, string) error {
		if fail {
			return errors.New(confTestErrLine)
		}
		return nil
	}
	t.Cleanup(func() { fpmConfigTestFn = prev })
}

// resetRetryState clears the failed-master retry map and restores the clock.
func resetRetryState(t *testing.T) {
	t.Helper()
	fpmFailedStarts.Lock()
	fpmFailedStarts.last = map[string]time.Time{}
	fpmFailedStarts.Unlock()
	prev := fpmGateNow
	t.Cleanup(func() { fpmGateNow = prev })
}

// recordPoolSystemctl records every systemctl call; is-active prints state.
func recordPoolSystemctl(t *testing.T, state string) *[]string {
	t.Helper()
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "")
	var calls []string
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		calls = append(calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
		if name == "systemctl" && len(args) > 0 && args[0] == "is-active" {
			return exec.CommandContext(ctx, "printf", "%s\n", state)
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { execCommandContext = prev })
	return &calls
}

// startingCalls are the calls that start, restart, reload or reset a master.
func startingCalls(calls []string) []string {
	var out []string
	for _, c := range calls {
		for _, p := range []string{"systemctl reset-failed", "systemctl restart", "systemctl start", "systemctl reload"} {
			if strings.HasPrefix(c, p) {
				out = append(out, c)
				break
			}
		}
	}
	return out
}

func wantConfTestError(t *testing.T, err error) {
	t.Helper()
	ae, ok := err.(*agentwire.AgentError)
	if !ok || ae.Code != agentwire.CodeFailedPrecondition || !strings.Contains(ae.Message, confTestErrLine) {
		t.Fatalf("want failed_precondition with %q, got %#v", confTestErrLine, err)
	}
}

func TestFPMConfTestLine(t *testing.T) {
	out := []byte("NOTICE: configuration file x test\n[25-Dec-2026 10:00:00] ERROR: [pool a] bad entry\n[25-Dec-2026 10:00:00] ERROR: second\n")
	if got := fpmConfTestLine(out, errors.New("exit status 78")); got != "ERROR: [pool a] bad entry" {
		t.Fatalf("got %q", got)
	}
	if got := fpmConfTestLine([]byte("ERROR: "+strings.Repeat("x", 400)), nil); len(got) > 300 {
		t.Fatalf("not cut: %d bytes", len(got))
	}
	if got := fpmConfTestLine(nil, errors.New("exit status 78")); got != "exit status 78" {
		t.Fatalf("got %q", got)
	}
}

// The test runs php-fpm<ver> -t on the master config, in argv form, with the
// scan dir of fpm-exec and nothing else in the environment.
func TestRunFPMConfigTestArgvAndEnv(t *testing.T) {
	fs := newPHPPoolApplyTestFS(t)
	if err := writeVersionPinFile("alice", "8.4"); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(t.TempDir(), "env")
	var gotName string
	var gotArgs []string
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		gotName, gotArgs = name, args
		return exec.CommandContext(ctx, "sh", "-c", "env > "+envFile+"; echo '[x] ERROR: bad'; exit 78")
	}
	t.Cleanup(func() { execCommandContext = prev })
	phpFPMBinaryPath = func(v string) string { return "/usr/sbin/php-fpm" + v }
	// The real test drops to the pool's user; this one runs the stub shell as
	// the current user.
	_, _ = stubConfTestSeams(t, fpmOwner{UID: 1234, GID: 5678}, nil)
	fpmRunConfTest = func(cmd *exec.Cmd) ([]byte, error) { cmd.SysProcAttr = nil; return cmd.CombinedOutput() }

	err := runFPMConfigTest(context.Background(), "alice")
	if err == nil || err.Error() != "ERROR: bad" {
		t.Fatalf("err = %v", err)
	}
	if gotName != "/usr/sbin/php-fpm8.4" || strings.Join(gotArgs, " ") != "-t --fpm-config "+filepath.Join(fs.root, "fpm", "alice.conf") {
		t.Fatalf("argv = %s %q", gotName, gotArgs)
	}
	env, _ := os.ReadFile(envFile)
	if !strings.Contains(string(env), "PHP_INI_SCAN_DIR=:/etc/php/8.4/jabali-ext/alice\n") || strings.Contains(string(env), "HOME=") {
		t.Fatalf("environment of the test:\n%s", env)
	}
	if err := runFPMConfigTest(context.Background(), "../x"); err == nil {
		t.Fatal("an invalid slug must be refused")
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("JABALI_PHP_VER_PIN_ROOT"), "bob"), []byte("8.4; rm\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runFPMConfigTest(context.Background(), "bob"); err == nil {
		t.Fatal("an invalid version in the pin must be refused")
	}
	if err := runFPMConfigTest(context.Background(), "nopin"); err != nil {
		t.Fatalf("a slug with no pin has nothing to test: %v", err)
	}
}

// Config test fails, master not running: no reset-failed, no start; its
// sockets are stopped in one call, the site sockets included.
func TestGateConfTestFailsMasterInactiveStopsSockets(t *testing.T) {
	resetRetryState(t)
	h := newPoolSocketsHarness(t)
	h.seedSocketMode(t, "8.4", sockSiteA, sockSiteB)
	failConfTest(t, true)
	calls := recordPoolSystemctl(t, "inactive")

	err := restartOrReloadUserFPM(context.Background(), "alice", true)

	wantConfTestError(t, err)
	if bad := startingCalls(*calls); len(bad) > 0 {
		t.Fatalf("a pool that fails its config test was touched: %q", bad)
	}
	want := "systemctl stop jabali-fpm@alice.service jabali-fpm@alice.socket " + siteSocketUnit("alice", sockSiteA) + " " + siteSocketUnit("alice", sockSiteB)
	if indexOfLine(*calls, want) < 0 {
		t.Fatalf("want %q in %q", want, *calls)
	}
}

// Config test fails, master running: nothing but is-active runs.
func TestGateConfTestFailsMasterActiveTouchesNothing(t *testing.T) {
	resetRetryState(t)
	h := newPoolSocketsHarness(t)
	h.seedSocketMode(t, "8.4", sockSiteA)
	failConfTest(t, true)
	calls := recordPoolSystemctl(t, "active")

	err := restartOrReloadUserFPM(context.Background(), "alice", false)

	wantConfTestError(t, err)
	for _, c := range *calls {
		if !strings.HasPrefix(c, "systemctl is-active") {
			t.Fatalf("a running master's pool failed its config test, but %q ran (calls %q)", c, *calls)
		}
	}
}

// Config test passes: reset-failed, then restart, as before.
func TestGateConfTestPassesRestartsAsBefore(t *testing.T) {
	resetRetryState(t)
	failConfTest(t, false)
	calls := recordPoolSystemctl(t, "inactive")

	if err := restartOrReloadUserFPM(context.Background(), "bob", true); err != nil {
		t.Fatal(err)
	}
	reset := indexOfLine(*calls, "systemctl reset-failed jabali-fpm@bob.service")
	restart := indexOfLine(*calls, "systemctl restart jabali-fpm@bob.service")
	if reset < 0 || restart < 0 || reset > restart {
		t.Fatalf("want reset-failed then restart, got %q", *calls)
	}
}

// A failed master whose config passes is started by the next apply, but at
// most once per 10 minutes.
func TestGateFailedMasterRetriedOncePerTenMinutes(t *testing.T) {
	resetRetryState(t)
	failConfTest(t, false)
	calls := recordPoolSystemctl(t, "failed")
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	fpmGateNow = func() time.Time { return now }

	if err := restartOrReloadUserFPM(context.Background(), "bob", true); err != nil {
		t.Fatalf("first start of a failed master: %v", err)
	}
	if indexOfLine(*calls, "systemctl restart jabali-fpm@bob.service") < 0 {
		t.Fatalf("the failed master was not started: %q", *calls)
	}

	*calls = nil
	now = now.Add(9 * time.Minute)
	err := restartOrReloadUserFPM(context.Background(), "bob", true)
	ae, ok := err.(*agentwire.AgentError)
	if !ok || ae.Code != agentwire.CodeUnavailable || !strings.Contains(ae.Message, "php-fpm master failed recently; next retry after 2026-12-25T10:10:00Z") {
		t.Fatalf("second start inside 10 min: %#v", err)
	}
	if bad := startingCalls(*calls); len(bad) > 0 {
		t.Fatalf("a held master was touched: %q", bad)
	}

	now = now.Add(2 * time.Minute) // 11 min after the first start
	if err := restartOrReloadUserFPM(context.Background(), "bob", true); err != nil {
		t.Fatalf("start after 10 min: %v", err)
	}
	if indexOfLine(*calls, "systemctl restart jabali-fpm@bob.service") < 0 {
		t.Fatalf("not started after 10 min: %q", *calls)
	}
}

// A running, stopped or restarting master is never held.
func TestGateRetryHoldOnlyForFailedMasters(t *testing.T) {
	resetRetryState(t)
	failConfTest(t, false)
	for _, state := range []string{"active", "inactive", "activating"} {
		calls := recordPoolSystemctl(t, state)
		for i := 0; i < 3; i++ {
			if err := restartOrReloadUserFPM(context.Background(), "bob", true); err != nil {
				t.Fatalf("%s master, call %d: %v", state, i, err)
			}
		}
		if n := len(startingCalls(*calls)); n < 6 {
			t.Fatalf("%s master: %d starting calls: %q", state, n, *calls)
		}
	}
}

// --- php.pool.apply --------------------------------------------------------

// failWhenPoolChanged makes the config test fail while alice's 8.4 pool file
// differs from good.
func failWhenPoolChanged(t *testing.T, h *poolSocketsHarness, good string) {
	t.Helper()
	prev := fpmConfigTestFn
	fpmConfigTestFn = func(context.Context, string) error {
		b, _ := os.ReadFile(h.fs.poolPath("8.4", "alice"))
		if string(b) != good {
			return errors.New(confTestErrLine)
		}
		return nil
	}
	t.Cleanup(func() { fpmConfigTestFn = prev })
}

func readFileOrEmpty(path string) (string, bool) {
	b, err := os.ReadFile(path)
	return string(b), err == nil
}

// A running master and a bad new render: the error comes back, the files are
// byte for byte what they were, and nothing but is-active ran after.
func TestPoolApplyBadRenderOnRunningMasterRollsBack(t *testing.T) {
	resetRetryState(t)
	h := newPoolSocketsHarness(t)
	h.seedSocketMode(t, "8.4", sockSiteA)
	good, _ := readFileOrEmpty(h.fs.poolPath("8.4", "alice"))
	failWhenPoolChanged(t, h, good)
	files := []string{h.fs.poolPath("8.4", "alice"), filepath.Join(h.fs.root, "fpm", "alice.conf"),
		poolSocketsDropin("alice"), siteUnitPath(sockSiteA), filepath.Join(os.Getenv("JABALI_PHP_VER_PIN_ROOT"), "alice")}
	before := map[string]string{}
	for _, f := range files {
		before[f], _ = readFileOrEmpty(f)
	}
	h.calls = nil

	// A new site: the apply rewrites the pool config, sockets.conf and units.
	err := h.apply(t, "8.4", sockSiteB)

	wantConfTestError(t, err)
	for _, f := range files {
		if got, _ := readFileOrEmpty(f); got != before[f] {
			t.Errorf("%s changed:\n%s\nwas:\n%s", f, got, before[f])
		}
	}
	if _, err := os.Stat(siteUnitPath(sockSiteB)); !os.IsNotExist(err) {
		t.Errorf("the new site's unit is still on disk: %v", err)
	}
	if bad := startingCalls(h.calls); len(bad) > 0 {
		t.Errorf("a running master was touched: %q", bad)
	}
	if n := h.count("systemctl stop"); n != 0 {
		t.Errorf("a running master was stopped: %q", h.calls)
	}
	// What is on disk passes the test again.
	if err := fpmConfigTestFn(context.Background(), "alice"); err != nil {
		t.Errorf("the restored pool fails its config test: %v", err)
	}
}

// A first apply that renders a bad pool: its files stay and its sockets are
// stopped; there is nothing earlier to go back to.
func TestPoolApplyFirstApplyBadRenderStopsSockets(t *testing.T) {
	resetRetryState(t)
	h := newPoolSocketsHarness(t)
	failConfTest(t, true)
	h.inactive["jabali-fpm@alice.service"] = true

	err := h.apply(t, "8.4", sockSiteA)

	wantConfTestError(t, err)
	if _, ok := readFileOrEmpty(h.fs.poolPath("8.4", "alice")); !ok {
		t.Error("the new pool file was removed on a first apply")
	}
	if bad := startingCalls(h.calls); len(bad) > 0 {
		t.Errorf("a pool that fails its config test was started: %q", bad)
	}
	want := "systemctl stop jabali-fpm@alice.service jabali-fpm@alice.socket " + siteSocketUnit("alice", sockSiteA)
	if indexOfLine(h.calls, want) < 0 {
		t.Errorf("want %q in %q", want, h.calls)
	}
}

// --- the other doors ---------------------------------------------------------

func TestDoorsRunTheConfigTestFirst(t *testing.T) {
	versionDoor := func(run func(ctx context.Context) []string) func(t *testing.T) []string {
		return func(t *testing.T) []string {
			calls := recordPoolSystemctl(t, "active")
			origRun, origPinned := runSystemctl, userPinnedToVersion
			t.Cleanup(func() { runSystemctl, userPinnedToVersion = origRun, origPinned })
			var ran []string
			runSystemctl = func(_ context.Context, args ...string) ([]byte, error) {
				if args[0] == "list-units" {
					return []byte("jabali-fpm@alice.service loaded active running PHP-FPM\n"), nil
				}
				if args[len(args)-1] == "php8.4-fpm.service" {
					return nil, nil // the masked global unit, not a pool master
				}
				ran = append(ran, "systemctl "+strings.Join(args, " "))
				return nil, nil
			}
			userPinnedToVersion = func(string, string) bool { return true }
			ran = append(ran, run(context.Background())...)
			return append(*calls, ran...)
		}
	}
	for _, door := range []struct {
		name string
		run  func(t *testing.T) []string // returns every call that ran
	}{
		{"opcache reset", func(t *testing.T) []string {
			calls := recordPoolSystemctl(t, "inactive")
			params, _ := json.Marshal(phpOpcacheResetParams{Username: "alice", Slug: "alice"})
			_, err := phpOpcacheResetHandler(context.Background(), params)
			wantConfTestError(t, err)
			return *calls
		}},
		{"wordpress cache restart and migration refresh reload", func(t *testing.T) []string {
			calls := recordPoolSystemctl(t, "inactive")
			gatedPoolMasterVerb(context.Background(), "alice", "restart")
			gatedPoolMasterVerb(context.Background(), "alice", "reload")
			return *calls
		}},
		{"php version reload", versionDoor(func(ctx context.Context) []string {
			_, failures := reloadVersionFPMUnits(ctx, "8.4")
			if len(failures) != 1 || !strings.Contains(failures[0], confTestErrLine) {
				t.Errorf("failures = %q", failures)
			}
			return nil
		})},
		{"php extension apply reload", versionDoor(func(ctx context.Context) []string {
			defaultReloadFPMs(ctx, "8.4")
			return nil
		})},
		{"snuffleupagus reload", func(t *testing.T) []string {
			t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "")
			var calls []string
			prev := execCommandContext
			execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
				calls = append(calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
				if len(args) > 0 && args[0] == "list-units" {
					return exec.CommandContext(ctx, "printf", "jabali-fpm@alice.service loaded active running PHP-FPM\n")
				}
				if len(args) > 0 && args[0] == "is-active" {
					return exec.CommandContext(ctx, "printf", "active\n")
				}
				return exec.CommandContext(ctx, "true")
			}
			t.Cleanup(func() { execCommandContext = prev })
			_, _ = snuffleupagusReloadHandler(context.Background(), nil)
			return calls
		}},
	} {
		t.Run(door.name, func(t *testing.T) {
			resetRetryState(t)
			failConfTest(t, true)
			if bad := startingCalls(door.run(t)); len(bad) > 0 {
				t.Fatalf("a pool that fails its config test was touched: %q", bad)
			}
		})
	}
}

// user.slice.ensure restarts the master after adding the tenant to a group; a
// pool that fails its config test is not restarted.
func TestUserSliceEnsureRestartHonoursConfigTest(t *testing.T) {
	setupUserSliceEnsureLifecycle(t, "testuser")
	resetRetryState(t)
	failConfTest(t, true)
	recordPoolSystemctl(t, "inactive")
	var calls []string
	testMutex.Lock()
	oldRunCmd, oldRoot := runCmd, systemdRoot
	runCmd = func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if name == "id" && args[0] == "-u" {
			return []byte("1000\n"), nil, nil
		}
		if name == "id" && args[0] == "-nG" {
			return []byte("testuser other\n"), nil, nil
		}
		return nil, nil, nil
	}
	tmp := t.TempDir()
	systemdRoot = func() string { return tmp }
	testMutex.Unlock()
	t.Cleanup(func() {
		testMutex.Lock()
		runCmd, systemdRoot = oldRunCmd, oldRoot
		testMutex.Unlock()
	})
	params, _ := json.Marshal(userSliceEnsureParams{Username: "testuser"})
	if _, err := userSliceEnsureHandler(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	sawGroupAdd := false
	for _, c := range calls {
		if strings.HasPrefix(c, "usermod -aG jabali-redis-clients") {
			sawGroupAdd = true
		}
		if strings.HasPrefix(c, "systemctl restart jabali-fpm@testuser") {
			t.Fatalf("a pool that fails its config test was restarted: %q", calls)
		}
	}
	if !sawGroupAdd {
		t.Fatalf("the restart path was not reached: %q", calls)
	}
}

// The backfill's restart goes through restartOrReloadUserFPM, so the gate.
func TestBackfillRestartHonoursConfigTest(t *testing.T) {
	resetRetryState(t)
	h := newPoolSocketsHarness(t)
	h.seedSocketMode(t, "8.4")
	failConfTest(t, true)

	err := restartBackfilledPool(context.Background(), "alice")

	wantConfTestError(t, err)
	if bad := startingCalls(h.calls); len(bad) > 0 {
		t.Fatalf("a pool that fails its config test was restarted: %q", bad)
	}
}
