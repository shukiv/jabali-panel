package commands

// Since GH #273, cron.apply writes a tenant's units into
// ~/.config/systemd/user, but cron.remove and cron.list still looked in
// /etc/jabali-panel/cron-units/<user>. Deleting or disabling a job reported
// no change and left its timer running, and the reconciler's orphan sweep
// never saw the units.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	cronTestJob  = "01M4PX4G65CAKB2W9MA5QGTMW6"
	cronTestJob2 = "01M4F9SX8FSA72EKDMX6SX3BJH"
	cronTestJob3 = "01M4FE7CE303RMFTB20NMM9R9R"
)

// cronTestEnv points the cron handlers at a fake tenant "alice" whose home is
// a temp dir, a temp system cron dir, a temp legacy root, and a systemctl that
// records its calls.
type cronTestEnv struct {
	home, legacy, sysCron string
	calls                 [][]string
	showOutput            string
	// fail, when set, decides the exit of a recorded call: a non-empty
	// return is written to stderr and the call exits 1.
	fail func(args []string) string
}

func useTempCronEnvDir(t *testing.T) {
	t.Helper()
	prev := cronEnvDir
	cronEnvDir = filepath.Join(t.TempDir(), "cron")
	t.Cleanup(func() { cronEnvDir = prev })
}

func newCronTestEnv(t *testing.T) *cronTestEnv {
	t.Helper()
	useTempCronEnvDir(t)
	cur, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	env := &cronTestEnv{home: t.TempDir(), legacy: t.TempDir(), sysCron: t.TempDir()}
	fake := &user.User{Username: "alice", Uid: cur.Uid, Gid: cur.Gid, HomeDir: env.home}

	prevLookup, prevLegacy, prevSys, prevExec := lookupCronUser, legacyCronUnitsRoot, rootCronUnitDir, execCommandContext
	prevPam := pamCronConfigPath
	t.Cleanup(func() {
		lookupCronUser, legacyCronUnitsRoot, rootCronUnitDir, execCommandContext = prevLookup, prevLegacy, prevSys, prevExec
		pamCronConfigPath = prevPam
	})
	lookupCronUser = func(name string) (*user.User, error) {
		if name == "alice" {
			return fake, nil
		}
		return nil, user.UnknownUserError(name)
	}
	legacyCronUnitsRoot = env.legacy
	rootCronUnitDir = env.sysCron
	pamCronConfigPath = filepath.Join(env.sysCron, "..", "pam.d", "jabali-cron")
	if err := os.MkdirAll(filepath.Dir(pamCronConfigPath), 0755); err != nil {
		t.Fatalf("mkdir pam dir: %v", err)
	}
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		call := append([]string{name}, args...)
		env.calls = append(env.calls, call)
		if env.fail != nil {
			if msg := env.fail(call); msg != "" {
				return exec.CommandContext(ctx, "sh", "-c", `echo "$1" >&2; exit 1`, "sh", msg)
			}
		}
		if env.showOutput != "" && name == "systemctl" && len(args) > 0 && args[0] == "show" {
			return exec.CommandContext(ctx, "printf", "%s", env.showOutput)
		}
		return exec.CommandContext(ctx, "true")
	}
	return env
}

func (e *cronTestEnv) unitsDir() string { return filepath.Join(e.home, ".config", "systemd", "user") }

// plant writes a job's service and timer into dir; enabled adds the
// timers.target.wants link `systemctl --user enable` makes.
func plant(t *testing.T, dir, jobID string, enabled bool) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, ext := range []string{".service", ".timer"} {
		if err := os.WriteFile(filepath.Join(dir, "jabali-cron-"+jobID+ext), []byte("[Unit]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if enabled {
		wants := filepath.Join(dir, "timers.target.wants")
		if err := os.MkdirAll(wants, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(dir, "jabali-cron-"+jobID+".timer"), filepath.Join(wants, "jabali-cron-"+jobID+".timer")); err != nil {
			t.Fatal(err)
		}
	}
}

func lexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func cronRemove(t *testing.T, jobID string) (*cronRemoveResponse, error) {
	t.Helper()
	params, _ := json.Marshal(cronRemoveParams{UserID: "u1", Username: "alice", JobID: jobID})
	res, err := cronRemoveHandler(context.Background(), params)
	if err != nil {
		return nil, err
	}
	return res.(*cronRemoveResponse), nil
}

func cronList(t *testing.T, username string) ([]string, error) {
	t.Helper()
	params, _ := json.Marshal(cronListParams{UserID: "u1", Username: username})
	res, err := cronListHandler(context.Background(), params)
	if err != nil {
		return nil, err
	}
	return res.(*cronListResponse).UnitFiles, nil
}

// systemctlCalls returns the arguments of each recorded systemctl call.
func (e *cronTestEnv) systemctlCalls() []string {
	var out []string
	for _, c := range e.calls {
		if len(c) > 0 && c[0] == "systemctl" {
			out = append(out, strings.Join(c[1:], " "))
		}
	}
	return out
}

func applyCronForLegacyMigration(t *testing.T) *cronApplyResponse {
	t.Helper()
	return applyCronSpec(t, cronApplyParams{
		Username: "alice", JobID: cronTestJob, Name: "Daily", Schedule: "0 1 * * *", Command: "php /home/alice/task.php",
	})
}

func cronTestSetUID(t *testing.T, uid string) {
	t.Helper()
	lookup := lookupCronUser
	lookupCronUser = func(name string) (*user.User, error) {
		u, err := lookup(name)
		if err != nil || name != "alice" {
			return u, err
		}
		fake := *u
		fake.Uid = uid
		return &fake, nil
	}
	t.Cleanup(func() { lookupCronUser = lookup })
}

func cronTestLegacyStopCall(t *testing.T) string {
	t.Helper()
	u, err := lookupCronUser("alice")
	if err != nil {
		t.Fatal(err)
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		t.Fatal(err)
	}
	if uid < 1000 {
		cronTestSetUID(t, "1001")
		uid = 1001
	}
	return "stop user@" + strconv.Itoa(uid) + ".service"
}

func TestCronApply_StopsLegacyManagerBeforeEnablingSystemTimer(t *testing.T) {
	env := newCronTestEnv(t)
	stop := cronTestLegacyStopCall(t)
	plant(t, env.unitsDir(), cronTestJob, true)

	applyCronForLegacyMigration(t)
	calls := env.systemctlCalls()
	stopIndex := slices.Index(calls, stop)
	if stopIndex < 0 {
		t.Fatalf("systemctl calls = %q, missing %q", calls, stop)
	}
	enableIndex := slices.Index(calls, "enable --now jabali-cron-"+cronTestJob+".timer")
	if enableIndex <= stopIndex {
		t.Fatalf("systemctl calls = %q, want the manager stopped before enabling the system timer", calls)
	}
	checkLegacyGone(t, env)
}

func TestCronApply_NoLegacyUnitsDoesNotStopManager(t *testing.T) {
	env := newCronTestEnv(t)
	cronTestLegacyStopCall(t)

	applyCronForLegacyMigration(t)
	if calls := env.systemctlCalls(); strings.Contains(strings.Join(calls, "\n"), "user@") {
		t.Errorf("systemctl calls = %q, want no user manager calls", calls)
	}
}

func TestCronApply_EnablesSystemTimerWhenLegacyManagerStopFails(t *testing.T) {
	env := newCronTestEnv(t)
	stop := cronTestLegacyStopCall(t)
	plant(t, env.unitsDir(), cronTestJob, true)
	env.fail = func(args []string) string {
		if strings.Join(args, " ") == "systemctl "+stop {
			return "legacy user manager stop failed"
		}
		return ""
	}

	applyCronForLegacyMigration(t)
	calls := env.systemctlCalls()
	if !slices.Contains(calls, stop) || !slices.Contains(calls, "enable --now jabali-cron-"+cronTestJob+".timer") {
		t.Errorf("systemctl calls = %q, want a stop attempt and system timer enable", calls)
	}
}

func TestCronApply_SlowLegacyManagerStopStillEnablesSystemTimer(t *testing.T) {
	env := newCronTestEnv(t)
	stop := cronTestLegacyStopCall(t)
	plant(t, env.unitsDir(), cronTestJob, true)

	prevTimeout, record := legacyUserManagerStopTimeout, execCommandContext
	t.Cleanup(func() { legacyUserManagerStopTimeout, execCommandContext = prevTimeout, record })
	legacyUserManagerStopTimeout = 200 * time.Millisecond
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "systemctl" && strings.Join(args, " ") == stop {
			env.calls = append(env.calls, append([]string{name}, args...))
			return exec.CommandContext(ctx, "sleep", "5")
		}
		return record(ctx, name, args...)
	}

	params, err := json.Marshal(cronApplyParams{
		Username: "alice", JobID: cronTestJob, Name: "Daily", Schedule: "0 1 * * *", Command: "php /home/alice/task.php",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	_, err = cronApplyHandler(ctx, params)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("cron.apply failed after %s: %v", elapsed, err)
	}
	if elapsed >= 2*time.Second {
		t.Errorf("cron.apply took %s, want under 2s", elapsed)
	}

	calls := env.systemctlCalls()
	stopIndex := slices.Index(calls, stop)
	if stopIndex < 0 {
		t.Fatalf("systemctl calls = %q, missing %q", calls, stop)
	}
	for _, want := range []string{"daemon-reload", "enable --now jabali-cron-" + cronTestJob + ".timer"} {
		if slices.Index(calls, want) <= stopIndex {
			t.Errorf("systemctl calls = %q, want %q after the stop", calls, want)
		}
	}
}

func TestCronApply_SystemUIDDoesNotStopManager(t *testing.T) {
	env := newCronTestEnv(t)
	cronTestSetUID(t, "999")
	plant(t, env.unitsDir(), cronTestJob, true)

	applyCronForLegacyMigration(t)
	if calls := env.systemctlCalls(); strings.Contains(strings.Join(calls, "\n"), "user@") {
		t.Errorf("systemctl calls = %q, want no user manager calls", calls)
	}
	checkLegacyGone(t, env)
}

func TestCronApply_NoChangeStillStopsLegacyManager(t *testing.T) {
	env := newCronTestEnv(t)
	stop := cronTestLegacyStopCall(t)
	applyCronForLegacyMigration(t)
	plant(t, env.unitsDir(), cronTestJob, true)
	env.calls = nil
	env.showOutput = "ActiveState=active\nUnitFileState=enabled\n"

	if resp := applyCronForLegacyMigration(t); !resp.NoChange {
		t.Fatal("want no_change when the system timer is healthy and its files are unchanged")
	}
	if calls := env.systemctlCalls(); !slices.Contains(calls, stop) {
		t.Errorf("systemctl calls = %q, missing %q", calls, stop)
	}
	checkLegacyGone(t, env)
}

func TestCronRemove_StopsManagerForLegacyUserUnitsOnly(t *testing.T) {
	env := newCronTestEnv(t)
	stop := cronTestLegacyStopCall(t)
	plant(t, env.unitsDir(), cronTestJob, true)

	if _, err := cronRemove(t, cronTestJob); err != nil {
		t.Fatal(err)
	}
	if calls := env.systemctlCalls(); !slices.Contains(calls, stop) {
		t.Errorf("systemctl calls = %q, missing %q", calls, stop)
	}
	checkLegacyGone(t, env)
}

func TestCronRemove_RemovesTheUnitsCronApplyWrote(t *testing.T) {
	env := newCronTestEnv(t)
	stop := cronTestLegacyStopCall(t)
	writeTenantCron(t, cronTestJob, "alice")
	writeTenantCron(t, cronTestJob2, "alice") // another job, kept
	// Also plant legacy units in the home dir to exercise the cleanup.
	plant(t, env.unitsDir(), cronTestJob, true)
	reloadSawTimer := false
	env.fail = func(args []string) string {
		if args[len(args)-1] == "daemon-reload" && lexists(filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".timer")) {
			reloadSawTimer = true
		}
		return ""
	}

	resp, err := cronRemove(t, cronTestJob)
	if err != nil {
		t.Fatal(err)
	}
	if resp.NoChange {
		t.Fatal("no_change for a job whose units are on disk: its timer keeps running")
	}
	for _, p := range []string{
		filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".service"),
		filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".timer"),
		filepath.Join(env.unitsDir(), "jabali-cron-"+cronTestJob+".service"),
		filepath.Join(env.unitsDir(), "jabali-cron-"+cronTestJob+".timer"),
		filepath.Join(env.unitsDir(), "timers.target.wants", "jabali-cron-"+cronTestJob+".timer"),
	} {
		if lexists(p) {
			t.Errorf("%s is still there", p)
		}
	}
	if !lexists(filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob2+".timer")) {
		t.Error("removed another job's timer")
	}
	got := strings.Join(env.systemctlCalls(), " | ")
	if want := "disable --now jabali-cron-" + cronTestJob + ".timer | daemon-reload | " + stop; got != want {
		t.Errorf("systemctl calls = %q, want %q", got, want)
	}
	if reloadSawTimer {
		t.Error("daemon-reload ran before the unit files were removed, so the manager keeps the unit loaded")
	}
}

func TestCronRemove_CleansTheLegacyLocation(t *testing.T) {
	env := newCronTestEnv(t)
	plant(t, filepath.Join(env.legacy, "alice"), cronTestJob, false)

	resp, err := cronRemove(t, cronTestJob)
	if err != nil {
		t.Fatal(err)
	}
	if resp.NoChange {
		t.Error("no_change with units in the legacy location")
	}
	if lexists(filepath.Join(env.legacy, "alice", "jabali-cron-"+cronTestJob+".timer")) {
		t.Error("legacy timer is still there")
	}
}

func TestCronRemove_NothingOnDiskIsNoChange(t *testing.T) {
	env := newCronTestEnv(t)
	cronTestLegacyStopCall(t)

	resp, err := cronRemove(t, cronTestJob)
	if err != nil {
		t.Fatal(err)
	}
	if !resp.NoChange {
		t.Error("want no_change with no units on disk")
	}
	if len(env.calls) != 0 {
		t.Errorf("ran %v with nothing to remove", env.calls)
	}
}

// The agent runs as root inside a tenant-writable home: a symlinked .config
// must not redirect the legacy cleanup outside it.
func TestCronRemove_RefusesASymlinkedConfig(t *testing.T) {
	env := newCronTestEnv(t)
	writeTenantCron(t, cronTestJob, "alice")
	outside := t.TempDir()
	plant(t, filepath.Join(outside, "systemd", "user"), cronTestJob, false)
	if err := os.Symlink(outside, filepath.Join(env.home, ".config")); err != nil {
		t.Fatal(err)
	}

	if _, err := cronRemove(t, cronTestJob); err != nil {
		t.Fatal(err)
	}
	// The legacy cleanup must NOT delete through a symlink.
	if !lexists(filepath.Join(outside, "systemd", "user", "jabali-cron-"+cronTestJob+".timer")) {
		t.Error("legacy cleanup deleted a file outside the home through a symlink")
	}
	// The system unit was still removed.
	if lexists(filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".timer")) {
		t.Error("system unit was not removed")
	}
}

// With the systemd manager down, the units still go, and the panel is
// told so it keeps the row.
func TestCronRemove_UnreachableManagerStillRemovesTheUnits(t *testing.T) {
	env := newCronTestEnv(t)
	writeTenantCron(t, cronTestJob, "alice")
	env.fail = func(args []string) string {
		if strings.Contains(strings.Join(args, " "), "disable --now") {
			return "Failed to connect to bus: Connection refused"
		}
		return ""
	}

	_, err := cronRemove(t, cronTestJob)
	if err == nil {
		t.Fatal("want an error when systemctl disable fails")
	}
	for _, p := range []string{
		filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".service"),
		filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".timer"),
	} {
		if lexists(p) {
			t.Errorf("%s is still there", p)
		}
	}
}

func TestCronList_ListsTheUnitsCronApplyWrote(t *testing.T) {
	env := newCronTestEnv(t)
	writeTenantCron(t, cronTestJob, "alice")
	writeTenantCron(t, cronTestJob2, "alice")
	plant(t, filepath.Join(env.legacy, "alice"), cronTestJob3, false)
	plant(t, filepath.Join(env.legacy, "alice"), cronTestJob, false) // in both places
	// Not cron job timers: cron.remove would refuse these ids.
	for _, name := range []string{"jabali-cron-notaulid.timer", "backup.timer", "jabali-cron-.timer"} {
		if err := os.WriteFile(filepath.Join(env.sysCron, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	got, err := cronList(t, "alice")
	if err != nil {
		t.Fatal(err)
	}
	want := cronTestJob2 + "," + cronTestJob3 + "," + cronTestJob // sorted
	if strings.Join(got, ",") != want {
		t.Errorf("cron.list = %v, want %s", got, want)
	}
}

func TestCronList_NoUnitsIsEmpty(t *testing.T) {
	newCronTestEnv(t)
	for _, username := range []string{"alice", "nosuchuser"} {
		got, err := cronList(t, username)
		if err != nil || len(got) != 0 {
			t.Errorf("%s: cron.list = %v, %v; want an empty list", username, got, err)
		}
	}
}

func TestCronList_RefusesASymlinkedConfig(t *testing.T) {
	env := newCronTestEnv(t)
	writeTenantCron(t, cronTestJob, "alice")
	outside := t.TempDir()
	plant(t, filepath.Join(outside, "systemd", "user"), cronTestJob, false)
	if err := os.Symlink(outside, filepath.Join(env.home, ".config")); err != nil {
		t.Fatal(err)
	}

	// cron.list reads from the system dir, not the home — a symlinked home
	// is irrelevant and the listing succeeds.
	got, err := cronList(t, "alice")
	if err != nil {
		t.Fatalf("listing failed: %v", err)
	}
	if len(got) != 1 || got[0] != cronTestJob {
		t.Errorf("cron.list = %v, want [%s]", got, cronTestJob)
	}
	// The outside file was not read or touched.
	if !lexists(filepath.Join(outside, "systemd", "user", "jabali-cron-"+cronTestJob+".timer")) {
		t.Error("outside file was deleted")
	}
}
