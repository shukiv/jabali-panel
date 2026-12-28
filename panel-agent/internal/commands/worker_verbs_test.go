package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func workerCall(t *testing.T, h Handler, params any) (any, error) {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return h(context.Background(), raw)
}

func TestWorkerRemove(t *testing.T) {
	env := newWorkerTestEnv(t)
	unit := "jabali-worker-" + workerJob1 + ".service"
	if _, err := applyWorker(t, baseApply(workerJob1, "alice")); err != nil {
		t.Fatal(err)
	}
	if _, err := applyWorker(t, baseApply(workerJob2, "alice")); err != nil {
		t.Fatal(err)
	}
	env.calls = nil

	res, err := workerCall(t, workerRemoveHandler, agentwire.WorkerJobParams{JobID: workerJob1, Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.(*workerRemoveResponse).Removed {
		t.Error("removed = false")
	}
	want := []string{"systemctl stop " + unit, "systemctl disable " + unit, "systemctl daemon-reload"}
	if got := env.joined(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, f := range []string{filepath.Join(env.sysDir, unit), filepath.Join(env.specDir, workerJob1+".spec")} {
		if _, err := os.Lstat(f); !os.IsNotExist(err) {
			t.Errorf("%s not removed (%v)", f, err)
		}
	}
	// Exact names only: the other job's files stay.
	for _, f := range []string{filepath.Join(env.sysDir, "jabali-worker-"+workerJob2+".service"), filepath.Join(env.specDir, workerJob2+".spec")} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("other job's file gone: %v", err)
		}
	}

	// A pending marker goes with them.
	if err := os.WriteFile(filepath.Join(env.specDir, workerJob2+".pending"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// Again, with systemd saying the unit is gone: done, nothing removed.
	env.calls = nil
	env.respond = func(call []string) (string, string) {
		if call[0] == "systemctl" && (call[1] == "stop" || call[1] == "disable") {
			return "", "Unit " + unit + " not loaded."
		}
		return "", ""
	}
	res, err = workerCall(t, workerRemoveHandler, agentwire.WorkerJobParams{JobID: workerJob1, Username: "alice"})
	if err != nil {
		t.Fatalf("second remove: %v", err)
	}
	if res.(*workerRemoveResponse).Removed {
		t.Error("second remove reported removed")
	}

	// A real stop failure still removes the files, then reports the error.
	env.respond = func(call []string) (string, string) {
		if call[0] == "systemctl" && call[1] == "stop" {
			return "", "Job failed: timeout"
		}
		return "", ""
	}
	if _, err := workerCall(t, workerRemoveHandler, agentwire.WorkerJobParams{JobID: workerJob2, Username: "alice"}); err == nil {
		t.Fatal("stop failure not reported")
	}
	for _, f := range []string{workerJob2 + ".spec", workerJob2 + ".pending"} {
		if _, err := os.Lstat(filepath.Join(env.specDir, f)); !os.IsNotExist(err) {
			t.Errorf("%s kept after a stop failure", f)
		}
	}
}

// Another account's unit: apply, remove and restart refuse it; status, logs
// and list show nothing of it.
func TestWorkerOwnerCheck(t *testing.T) {
	env := newWorkerTestEnv(t)
	path := plantWorkerUnit(t, env, workerJob1, "other")
	specPath := filepath.Join(env.specDir, workerJob1+".spec")
	if err := os.MkdirAll(env.specDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(specPath, []byte("JABALI_EXEC_SPEC=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := applyWorker(t, baseApply(workerJob1, "alice")); err == nil || agentCode(t, err) != agentwire.CodeFailedPrecondition {
		t.Errorf("apply: %v", err)
	}
	if _, err := workerCall(t, workerRemoveHandler, agentwire.WorkerJobParams{JobID: workerJob1, Username: "alice"}); err == nil || agentCode(t, err) != agentwire.CodeFailedPrecondition {
		t.Errorf("remove: %v", err)
	}
	if _, err := workerCall(t, workerRestartHandler, agentwire.WorkerJobParams{JobID: workerJob1, Username: "alice"}); err == nil || agentCode(t, err) != agentwire.CodeFailedPrecondition {
		t.Errorf("restart: %v", err)
	}
	res, err := workerCall(t, workerLogsHandler, agentwire.WorkerLogsParams{JobID: workerJob1, Username: "alice", Lines: 50})
	if err != nil || res.(*workerLogsResponse).Log != "" {
		t.Errorf("logs: %+v %v", res, err)
	}
	res, err = workerCall(t, workerStatusHandler, agentwire.WorkerUserParams{Username: "alice"})
	if err != nil || len(res.(*workerStatusResponse).Workers) != 0 {
		t.Errorf("status: %+v %v", res, err)
	}
	res, err = workerCall(t, workerListHandler, agentwire.WorkerUserParams{Username: "alice"})
	if err != nil || len(res.(*workerListResponse).JobIDs) != 0 {
		t.Errorf("list: %+v %v", res, err)
	}
	if len(env.calls) != 0 {
		t.Errorf("commands ran for another account's job: %v", env.joined())
	}
	for _, f := range []string{path, specPath} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("other account's file touched: %v", err)
		}
	}
}

func TestWorkerRestart(t *testing.T) {
	env := newWorkerTestEnv(t)
	unit := "jabali-worker-" + workerJob1 + ".service"
	plantWorkerUnit(t, env, workerJob1, "alice")

	env.respond = func(call []string) (string, string) {
		if call[1] == "show" {
			return "UnitFileState=enabled\nActiveState=active\n", ""
		}
		return "", ""
	}
	res, err := workerCall(t, workerRestartHandler, agentwire.WorkerJobParams{JobID: workerJob1, Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if res.(*workerRestartResponse).ActiveState != "active" {
		t.Errorf("active_state = %q", res.(*workerRestartResponse).ActiveState)
	}
	if !env.called("systemctl show "+unit+" --no-pager -p UnitFileState") || !env.called("systemctl reset-failed "+unit) || !env.called("systemctl restart "+unit) {
		t.Errorf("calls: %v", env.joined())
	}

	// Disabled on the host: refused, not restarted.
	env.calls = nil
	env.respond = func(call []string) (string, string) {
		if call[1] == "show" {
			return "UnitFileState=disabled\n", ""
		}
		return "", ""
	}
	if _, err := workerCall(t, workerRestartHandler, agentwire.WorkerJobParams{JobID: workerJob1, Username: "alice"}); err == nil || agentCode(t, err) != agentwire.CodeFailedPrecondition {
		t.Errorf("disabled restart: %v", err)
	}
	if env.called("systemctl restart") {
		t.Errorf("a disabled worker was restarted: %v", env.joined())
	}

	// No unit: not found.
	if _, err := workerCall(t, workerRestartHandler, agentwire.WorkerJobParams{JobID: workerJob2, Username: "alice"}); err == nil || agentCode(t, err) != agentwire.CodeNotFound {
		t.Errorf("missing restart: %v", err)
	}
}

func TestWorkerStatus(t *testing.T) {
	env := newWorkerTestEnv(t)

	// None: no systemctl call (a bare show describes the manager), [] not null.
	res, err := workerCall(t, workerStatusHandler, agentwire.WorkerUserParams{Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(res); string(b) != `{"workers":[]}` {
		t.Errorf("empty status = %s", b)
	}
	if len(env.calls) != 0 {
		t.Errorf("calls with no workers: %v", env.joined())
	}

	plantWorkerUnit(t, env, workerJob1, "alice")
	plantWorkerUnit(t, env, workerJob2, "alice")
	plantWorkerUnit(t, env, workerJob3, "bob")
	u1, u2 := "jabali-worker-"+workerJob1+".service", "jabali-worker-"+workerJob2+".service"
	// Blocks in the other order: they are matched by Id, not position.
	env.respond = func(call []string) (string, string) {
		return "Id=" + u2 + "\nActiveState=failed\nSubState=failed\nResult=start-limit-hit\nNRestarts=10\nExecMainStatus=1\nMemoryCurrent=[not set]\nActiveEnterTimestamp=\n" +
			"\n" +
			"Id=" + u1 + "\nActiveState=active\nSubState=running\nResult=success\nNRestarts=2\nExecMainStatus=0\nMemoryCurrent=12345678\nActiveEnterTimestamp=Tue 2026-12-22 10:11:12 UTC\n", ""
	}
	res, err = workerCall(t, workerStatusHandler, agentwire.WorkerUserParams{Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	want := "systemctl show " + u1 + " " + u2 + " --no-pager -p Id -p ActiveState -p SubState -p Result -p NRestarts -p ExecMainStatus -p MemoryCurrent -p ActiveEnterTimestamp"
	if got := env.joined(); len(got) != 1 || got[0] != want {
		t.Fatalf("calls = %v, want [%s]", got, want)
	}
	ws := res.(*workerStatusResponse).Workers
	if len(ws) != 2 {
		t.Fatalf("workers = %+v", ws)
	}
	w1 := workerStatus{JobID: workerJob1, ActiveState: "active", SubState: "running", Result: "success", NRestarts: 2, ExecMainStatus: 0, MemoryCurrent: 12345678, ActiveEnterTimestamp: "2026-12-22T10:11:12Z"}
	w2 := workerStatus{JobID: workerJob2, ActiveState: "failed", SubState: "failed", Result: "start-limit-hit", NRestarts: 10, ExecMainStatus: 1}
	if ws[0] != w1 || ws[1] != w2 {
		t.Errorf("workers:\n got %+v\nwant %+v", ws, []workerStatus{w1, w2})
	}
	if workerMemory("18446744073709551615") != 0 {
		t.Error("infinity MemoryCurrent not 0")
	}
}

func TestWorkerLogs(t *testing.T) {
	env := newWorkerTestEnv(t)
	unit := "jabali-worker-" + workerJob1 + ".service"
	plantWorkerUnit(t, env, workerJob1, "alice")
	env.respond = func(call []string) (string, string) {
		return "2026-12-22T10:11:12+0000 host jabali-worker-x[42]: processing job 7\n", ""
	}
	res, err := workerCall(t, workerLogsHandler, agentwire.WorkerLogsParams{JobID: workerJob1, Username: "alice", Lines: 200})
	if err != nil {
		t.Fatal(err)
	}
	want := "journalctl _SYSTEMD_UNIT=" + unit + " + _PID=1 UNIT=" + unit + " -n 200 -o short-iso --no-pager"
	if got := env.joined(); len(got) != 1 || got[0] != want {
		t.Fatalf("calls = %v, want [%s]", got, want)
	}
	if log := res.(*workerLogsResponse).Log; log != "2026-12-22T10:11:12+0000 processing job 7" {
		t.Errorf("log = %q", log)
	}

	for _, n := range []int{0, -1, 501} {
		if _, err := workerCall(t, workerLogsHandler, agentwire.WorkerLogsParams{JobID: workerJob1, Username: "alice", Lines: n}); err == nil || agentCode(t, err) != agentwire.CodeInvalidArgument {
			t.Errorf("lines=%d: %v", n, err)
		}
	}
	for _, n := range []int{1, 500} {
		if _, err := workerCall(t, workerLogsHandler, agentwire.WorkerLogsParams{JobID: workerJob1, Username: "alice", Lines: n}); err != nil {
			t.Errorf("lines=%d refused: %v", n, err)
		}
	}

	// No unit: empty, no journal read (a removed job's ULID may be another
	// account's).
	env.calls = nil
	res, err = workerCall(t, workerLogsHandler, agentwire.WorkerLogsParams{JobID: workerJob2, Username: "alice", Lines: 10})
	if err != nil || res.(*workerLogsResponse).Log != "" || len(env.calls) != 0 {
		t.Errorf("missing unit: %+v %v %v", res, err, env.joined())
	}
}

func TestWorkerList(t *testing.T) {
	env := newWorkerTestEnv(t)
	res, err := workerCall(t, workerListHandler, agentwire.WorkerUserParams{Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(res); string(b) != `{"job_ids":[]}` {
		t.Errorf("empty list = %s", b)
	}

	plantWorkerUnit(t, env, workerJob2, "alice")
	plantWorkerUnit(t, env, workerJob1, "alice")
	plantWorkerUnit(t, env, workerJob3, "bob")
	// Not a worker of alice's: a non-ULID name, a symlink, a cron unit.
	for name, target := range map[string]string{
		"jabali-worker-notaulid.service":                   "",
		"jabali-worker-01JFWZ2X8M3N4P5Q6R7S8T9V1A.service": filepath.Join(env.sysDir, "jabali-worker-"+workerJob1+".service"),
		"jabali-cron-01JFWZ2X8M3N4P5Q6R7S8T9V1B.service":   "",
	} {
		p := filepath.Join(env.sysDir, name)
		var err error
		if target != "" {
			err = os.Symlink(target, p)
		} else {
			err = os.WriteFile(p, []byte("[Service]\nUser=alice\n"), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	res, err = workerCall(t, workerListHandler, agentwire.WorkerUserParams{Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.(*workerListResponse).JobIDs; strings.Join(got, ",") != workerJob1+","+workerJob2 {
		t.Errorf("job_ids = %v", got)
	}

	for _, u := range []string{"root", "Bad", "sysacct"} {
		if _, err := workerCall(t, workerListHandler, agentwire.WorkerUserParams{Username: u}); err == nil {
			t.Errorf("list for %q accepted", u)
		}
	}
	if len(env.calls) != 0 {
		t.Errorf("list ran commands: %v", env.joined())
	}
}

// Every per-job verb refuses a non-ULID job id and a non-tenant account
// before it touches anything.
func TestWorkerJobVerbsValidateIDs(t *testing.T) {
	env := newWorkerTestEnv(t)
	for _, h := range []Handler{workerRemoveHandler, workerRestartHandler} {
		for _, p := range []agentwire.WorkerJobParams{
			{JobID: "../../ssh", Username: "alice"},
			{JobID: workerJob1, Username: "root"},
			{JobID: workerJob1, Username: "sysacct"},
			{JobID: workerJob1, Username: "nobody-here"},
		} {
			if _, err := workerCall(t, h, p); err == nil {
				t.Errorf("accepted %+v", p)
			}
		}
	}
	if _, err := workerCall(t, workerLogsHandler, agentwire.WorkerLogsParams{JobID: "x", Username: "alice", Lines: 10}); err == nil {
		t.Error("logs accepted a bad job id")
	}
	if len(env.calls) != 0 {
		t.Errorf("commands ran: %v", env.joined())
	}
}

// plantDeleteWorker puts a worker unit and spec for owner under the
// user.delete test's systemd root and a temp workers dir.
func plantDeleteWorker(t *testing.T, jobID, owner string) (unitPath, specPath string) {
	t.Helper()
	prev := workersDir
	t.Cleanup(func() { workersDir = prev })
	if workersDir == "/etc/jabali/workers" {
		workersDir = t.TempDir()
	}
	unitPath = filepath.Join(systemdRoot(), "jabali-worker-"+jobID+".service")
	specPath = filepath.Join(workersDir, jobID+".spec")
	content := renderWorkerUnit(workerUnitOpts{JobID: jobID, Username: owner, Group: owner, SpecPath: specPath, Restart: "always", RestartSec: 5})
	if err := os.WriteFile(unitPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(specPath, []byte("JABALI_EXEC_SPEC=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return unitPath, specPath
}

// user.delete stops and removes the account's workers before userdel, and
// leaves another account's alone.
func TestWorkerUserDeleteRemovesWorkersBeforeUserdel(t *testing.T) {
	cmds := setupUserDeleteLockTest(t, false)
	unit, spec := plantDeleteWorker(t, workerJob1, "alice")
	otherUnit, otherSpec := plantDeleteWorker(t, workerJob2, "bob")
	params, _ := json.Marshal(userDeleteParams{Username: "alice", RemoveHome: true, ExpectedUID: uint32Ptr(1001)})
	if _, err := userDeleteHandler(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	stop, userdel := -1, -1
	for i, c := range *cmds {
		if c == "systemctl stop jabali-worker-"+workerJob1+".service" {
			stop = i
		}
		if strings.HasPrefix(c, "userdel ") {
			userdel = i
		}
		if strings.Contains(c, workerJob2) {
			t.Errorf("bob's worker touched: %s", c)
		}
	}
	if stop < 0 || userdel < 0 || stop > userdel {
		t.Fatalf("worker stop (%d) must come before userdel (%d): %v", stop, userdel, *cmds)
	}
	for _, f := range []string{unit, spec} {
		if _, err := os.Lstat(f); !os.IsNotExist(err) {
			t.Errorf("%s kept", f)
		}
	}
	for _, f := range []string{otherUnit, otherSpec} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("bob's file gone: %v", err)
		}
	}
}

// A user.delete retry for an account userdel already removed still removes
// its leftover workers.
func TestWorkerUserDeleteMissingAccountRemovesWorkers(t *testing.T) {
	setupUserDeleteLockTest(t, false)
	currentOwnedUID = func(context.Context, string) (uint32, error) { return 0, errUserNotFound }
	unit, spec := plantDeleteWorker(t, workerJob1, "alice")
	params, _ := json.Marshal(userDeleteParams{Username: "alice", RemoveHome: true, ExpectedUID: uint32Ptr(1001)})
	_, err := userDeleteHandler(context.Background(), params)
	if err == nil || agentCode(t, err) != agentwire.CodeNotFound {
		t.Fatalf("err = %v, want not_found", err)
	}
	for _, f := range []string{unit, spec} {
		if _, err := os.Lstat(f); !os.IsNotExist(err) {
			t.Errorf("%s kept", f)
		}
	}
}

// worker.list with all:true returns every worker unit and the account its
// file names, and not a symlink, a non-ULID name or a cron unit.
func TestWorkerListAll(t *testing.T) {
	env := newWorkerTestEnv(t)
	res, err := workerCall(t, workerListHandler, agentwire.WorkerListParams{All: true})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(res); string(b) != `{"units":[]}` {
		t.Errorf("empty list = %s", b)
	}

	plantWorkerUnit(t, env, workerJob2, "alice")
	plantWorkerUnit(t, env, workerJob1, "bob")
	plantWorkerUnit(t, env, workerJob3, "gone-account")
	for name, content := range map[string]string{
		"jabali-worker-notaulid.service":                 "[Service]\nUser=alice\n",
		"jabali-cron-01JFWZ2X8M3N4P5Q6R7S8T9V1B.service": "[Service]\nUser=alice\n",
	} {
		if err := os.WriteFile(filepath.Join(env.sysDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err = workerCall(t, workerListHandler, agentwire.WorkerListParams{All: true, Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, u := range res.(*workerListAllResponse).Units {
		got = append(got, u.JobID+"="+u.Username)
	}
	want := []string{workerJob1 + "=bob", workerJob2 + "=alice", workerJob3 + "=gone-account"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("units = %v, want %v", got, want)
	}
	if len(env.calls) != 0 {
		t.Errorf("list ran commands: %v", env.joined())
	}
}

// A unit whose owner account no longer exists (a rename or delete that failed
// half-way) is removed by that owner's name. A job that has no such unit, a
// unit of another name, and a system account are still refused.
func TestWorkerRemoveUnitOfGoneAccount(t *testing.T) {
	env := newWorkerTestEnv(t)
	plantWorkerUnit(t, env, workerJob1, "gone-account")
	plantWorkerUnit(t, env, workerJob2, "bob")
	if _, err := workerCall(t, workerRemoveHandler, agentwire.WorkerJobParams{JobID: workerJob2, Username: "gone-account"}); err == nil {
		t.Error("removed a unit that names another account")
	}
	if _, err := workerCall(t, workerRemoveHandler, agentwire.WorkerJobParams{JobID: workerJob3, Username: "gone-account"}); err == nil {
		t.Error("removed a job that has no unit, for an account that is gone")
	}
	if _, err := workerCall(t, workerRemoveHandler, agentwire.WorkerJobParams{JobID: workerJob1, Username: "root"}); err == nil {
		t.Error("removed as root")
	}
	if len(env.calls) != 0 {
		t.Fatalf("commands ran for a refused removal: %v", env.joined())
	}
	res, err := workerCall(t, workerRemoveHandler, agentwire.WorkerJobParams{JobID: workerJob1, Username: "gone-account"})
	if err != nil || !res.(*workerRemoveResponse).Removed {
		t.Fatalf("remove = %+v, %v", res, err)
	}
	if _, err := os.Lstat(filepath.Join(env.sysDir, "jabali-worker-"+workerJob1+".service")); !os.IsNotExist(err) {
		t.Errorf("unit kept (%v)", err)
	}
	if _, err := os.Stat(filepath.Join(env.sysDir, "jabali-worker-"+workerJob2+".service")); err != nil {
		t.Errorf("bob's unit gone: %v", err)
	}
}

func userCreateRaw(t *testing.T, name string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(userCreateParams{Username: name, HomeDir: "/home/" + name, Shell: sshTenantShell})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// user.create removes a stale worker unit that names the new account before
// the account exists, and leaves every other account's units alone.
func TestWorkerUserCreateRemovesStaleUnit(t *testing.T) {
	env := newWorkerTestEnv(t)
	stale := plantWorkerUnit(t, env, workerJob1, "newuser")
	other := plantWorkerUnit(t, env, workerJob2, "bob")
	env.respond = func(call []string) (string, string) {
		if call[0] == "id" || call[0] == "useradd" {
			return "", "no such user"
		}
		return "", ""
	}
	_, _ = userCreateHandler(context.Background(), userCreateRaw(t, "newuser")) // stops at useradd
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Errorf("stale unit kept (%v)", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("bob's unit gone: %v", err)
	}
	stop, useradd := -1, -1
	for i, c := range env.joined() {
		if c == "systemctl stop jabali-worker-"+workerJob1+".service" {
			stop = i
		}
		if strings.HasPrefix(c, "useradd ") {
			useradd = i
		}
		if strings.Contains(c, workerJob2) {
			t.Errorf("bob's worker touched: %s", c)
		}
	}
	if stop < 0 || useradd < 0 || stop > useradd {
		t.Errorf("worker removal (%d) must come before useradd (%d): %v", stop, useradd, env.joined())
	}
}

// user.create for an account that exists is refused before any worker is
// touched.
func TestWorkerUserCreateExistingAccountKeepsWorkers(t *testing.T) {
	env := newWorkerTestEnv(t)
	unit := plantWorkerUnit(t, env, workerJob1, "alice") // `id alice` succeeds
	if _, err := userCreateHandler(context.Background(), userCreateRaw(t, "alice")); err == nil {
		t.Fatal("create for an existing account accepted")
	}
	if _, err := os.Stat(unit); err != nil {
		t.Errorf("a live account's unit was removed: %v", err)
	}
	if env.called("systemctl") {
		t.Errorf("systemctl ran: %v", env.joined())
	}
}

// user.create and user.rename do not give a name to an account while a worker
// unit that names it cannot be removed.
func TestWorkerUserCreateRefusesWhenStaleUnitStays(t *testing.T) {
	env := newWorkerTestEnv(t)
	unit := plantWorkerUnit(t, env, workerJob1, "newuser")
	env.respond = func(call []string) (string, string) {
		switch {
		case call[0] == "id":
			return "", "no such user"
		case call[0] == "systemctl" && call[1] == "stop":
			return "", "Job failed: timeout"
		}
		return "", ""
	}
	// Twice: the unit stays on disk, so the second call is refused too.
	for i := 0; i < 2; i++ {
		_, err := userCreateHandler(context.Background(), userCreateRaw(t, "newuser"))
		if err == nil || agentCode(t, err) != agentwire.CodeInternal {
			t.Fatalf("call %d: err = %v, want internal", i+1, err)
		}
		if _, err := os.Stat(unit); err != nil {
			t.Fatalf("call %d: the unit file is gone: %v", i+1, err)
		}
	}
	if env.called("useradd") {
		t.Errorf("useradd ran with a stale unit left: %v", env.joined())
	}
}

func TestWorkerUserRenameClearsUnitsOfTheNewName(t *testing.T) {
	env := newWorkerTestEnv(t)
	plantWorkerUnit(t, env, workerJob1, "newname")
	other := plantWorkerUnit(t, env, workerJob2, "alice")
	env.respond = func(call []string) (string, string) {
		switch {
		case call[0] == "id" && call[1] == "newname":
			return "", "no such user"
		case call[0] == "systemctl" && call[1] == "stop":
			return "", "Job failed: timeout"
		}
		return "", ""
	}
	raw, _ := json.Marshal(userRenameParams{OldUsername: "alice", NewUsername: "newname", UID: 1001})
	_, err := userRenameHandler(context.Background(), raw)
	if err == nil || agentCode(t, err) != agentwire.CodeInternal {
		t.Fatalf("err = %v, want internal", err)
	}
	if env.called("usermod") {
		t.Errorf("usermod ran with a stale unit left: %v", env.joined())
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("alice's own unit was removed: %v", err)
	}
	for _, c := range env.joined() {
		if strings.Contains(c, workerJob2) {
			t.Errorf("alice's worker touched: %s", c)
		}
	}
}
