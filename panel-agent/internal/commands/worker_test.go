package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/execspec"
)

const (
	workerJob1 = "01JFWZ2X8M3N4P5Q6R7S8T9V0W"
	workerJob2 = "01JFWZ2X8M3N4P5Q6R7S8T9V0X"
	workerJob3 = "01JFWZ2X8M3N4P5Q6R7S8T9V0Y"
)

// workerTestEnv points the worker verbs at temp unit and spec dirs, fake
// accounts (alice 1001, bob 1002, a system account at 999) and a systemctl /
// journalctl that records its calls and answers through respond.
type workerTestEnv struct {
	sysDir, specDir string
	calls           [][]string
	// respond gives a call's stdout, or a non-empty fail text: then the call
	// writes it to stderr and exits 1.
	respond func(call []string) (stdout, fail string)
}

func newWorkerTestEnv(t *testing.T) *workerTestEnv {
	t.Helper()
	cur, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	env := &workerTestEnv{sysDir: t.TempDir(), specDir: filepath.Join(t.TempDir(), "workers")}
	users := map[string]*user.User{
		"alice":   {Username: "alice", Uid: "1001", Gid: cur.Gid, HomeDir: "/home/alice"},
		"bob":     {Username: "bob", Uid: "1002", Gid: cur.Gid, HomeDir: "/home/bob"},
		"sysacct": {Username: "sysacct", Uid: "999", Gid: cur.Gid, HomeDir: "/home/sysacct"},
	}
	prevLookup, prevRoot, prevWorkers, prevExec, prevPAM := lookupCronUser, systemdRoot, workersDir, execCommandContext, pamCronConfigPath
	t.Cleanup(func() {
		lookupCronUser, systemdRoot, workersDir, execCommandContext, pamCronConfigPath = prevLookup, prevRoot, prevWorkers, prevExec, prevPAM
	})
	lookupCronUser = func(name string) (*user.User, error) {
		if u, ok := users[name]; ok {
			return u, nil
		}
		return nil, user.UnknownUserError(name)
	}
	systemdRoot = func() string { return env.sysDir }
	workersDir = env.specDir
	pamCronConfigPath = filepath.Join(t.TempDir(), "jabali-cron")
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		call := append([]string{name}, args...)
		env.calls = append(env.calls, call)
		stdout, fail := "", ""
		if env.respond != nil {
			stdout, fail = env.respond(call)
		}
		if fail != "" {
			return exec.CommandContext(ctx, "sh", "-c", `echo "$1" >&2; exit 1`, "sh", fail)
		}
		return exec.CommandContext(ctx, "sh", "-c", `printf '%s' "$1"`, "sh", stdout)
	}
	return env
}

// joined returns each recorded call as one space-joined string.
func (e *workerTestEnv) joined() []string {
	var out []string
	for _, c := range e.calls {
		out = append(out, strings.Join(c, " "))
	}
	return out
}

func (e *workerTestEnv) called(prefix string) bool {
	for _, c := range e.joined() {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

// activeState answers every `systemctl show ... -p ActiveState` with state.
func activeState(state string) func([]string) (string, string) {
	return func(call []string) (string, string) {
		if len(call) > 1 && call[0] == "systemctl" && call[1] == "show" {
			return "ActiveState=" + state + "\n", ""
		}
		return "", ""
	}
}

func baseApply(jobID, username string) agentwire.WorkerApplyParams {
	return agentwire.WorkerApplyParams{
		JobID:             jobID,
		Username:          username,
		Argv:              []string{"php", "artisan", "queue:work"},
		Env:               map[string]string{"APP_ENV": "production"},
		Workdir:           "/home/" + username + "/app",
		Restart:           "on-failure",
		RestartSec:        5,
		Enabled:           true,
		AllowShellScripts: true,
	}
}

func applyWorker(t *testing.T, p agentwire.WorkerApplyParams) (*workerApplyResponse, error) {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	res, err := workerApplyHandler(context.Background(), raw)
	if err != nil {
		return nil, err
	}
	return res.(*workerApplyResponse), nil
}

func intp(n int) *int { return &n }

// plantWorkerUnit writes a worker unit file owned by owner.
func plantWorkerUnit(t *testing.T, env *workerTestEnv, jobID, owner string) string {
	t.Helper()
	path := filepath.Join(env.sysDir, "jabali-worker-"+jobID+".service")
	content := renderWorkerUnit(workerUnitOpts{JobID: jobID, Username: owner, Group: owner, SpecPath: "/x.spec", Restart: "no", RestartSec: 1})
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func noTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp") {
			t.Errorf("temp file left behind: %s", filepath.Join(dir, e.Name()))
		}
	}
}

const workerUnitGolden = `[Unit]
Description=Jabali background worker 01JFWZ2X8M3N4P5Q6R7S8T9V0W
After=network-online.target mariadb.service redis-server.service
Wants=network-online.target
ConditionPathExists=/etc/pam.d/jabali-cron
StartLimitIntervalSec=300
StartLimitBurst=10

[Service]
Type=simple
User=alice
Group=alice
Slice=jabali-user-alice.slice
EnvironmentFile=/etc/jabali/workers/01JFWZ2X8M3N4P5Q6R7S8T9V0W.spec
ExecStart=/usr/local/bin/jabali-ssh-shell --exec-spec
Restart=on-failure
RestartSec=5
KillMode=control-group
TimeoutStopSec=30
NoNewPrivileges=yes
InaccessiblePaths=-/run/dbus/system_bus_socket
InaccessiblePaths=-/run/php
PAMName=jabali-cron
SyslogIdentifier=jabali-worker-01JFWZ2X8M3N4P5Q6R7S8T9V0W

[Install]
WantedBy=multi-user.target
`

func TestWorkerUnitGolden(t *testing.T) {
	prevPAM := pamCronConfigPath
	pamCronConfigPath = "/etc/pam.d/jabali-cron" // another test may leave a temp path behind
	t.Cleanup(func() { pamCronConfigPath = prevPAM })
	if got := workerSpecPath(workerJob1); got != "/etc/jabali/workers/"+workerJob1+".spec" {
		t.Fatalf("production spec path = %q", got)
	}
	opts := workerUnitOpts{JobID: workerJob1, Username: "alice", Group: "alice", SpecPath: workerSpecPath(workerJob1), Restart: "on-failure", RestartSec: 5}
	if got := renderWorkerUnit(opts); got != workerUnitGolden {
		t.Fatalf("unit:\n%s\nwant:\n%s", got, workerUnitGolden)
	}

	opts.MemoryMaxMB, opts.CPUQuotaPct = intp(512), intp(150)
	want := strings.Replace(workerUnitGolden, "SyslogIdentifier=jabali-worker-"+workerJob1+"\n",
		"SyslogIdentifier=jabali-worker-"+workerJob1+"\nMemoryMax=512M\nCPUQuota=150%\n", 1)
	if got := renderWorkerUnit(opts); got != want {
		t.Fatalf("unit with limits:\n%s\nwant:\n%s", got, want)
	}

	opts.MemoryMaxMB = nil
	got := renderWorkerUnit(opts)
	if strings.Contains(got, "MemoryMax=") || !strings.Contains(got, "\nCPUQuota=150%\n") {
		t.Fatalf("only CPUQuota should be set:\n%s", got)
	}
}

// A worker must not start without its PAM file (else pam.d/other pulls it out of its cgroup).
func TestWorkerUnitConditionsOnPAMFile(t *testing.T) {
	prevPAM := pamCronConfigPath
	pamCronConfigPath = "/etc/pam.d/jabali-cron" // another test may leave a temp path behind
	t.Cleanup(func() { pamCronConfigPath = prevPAM })
	got := renderWorkerUnit(workerUnitOpts{JobID: workerJob1, Username: "alice", Group: "alice", SpecPath: "/x.spec", Restart: "no", RestartSec: 1})
	unit, _, _ := strings.Cut(got, "\n[Service]")
	if want := "\nConditionPathExists=/etc/pam.d/jabali-cron\n"; strings.Count(unit, want) != 1 {
		t.Fatalf("[Unit] lacks exactly one %q:\n%s", strings.TrimSpace(want), got)
	}
}

// No argv, env or workdir text reaches the unit, which every account can read.
func TestWorkerApply_UnitHasNoUserData(t *testing.T) {
	env := newWorkerTestEnv(t)
	p := baseApply(workerJob1, "alice")
	p.Argv = []string{"php", "artisan-xyz", "queue:work", "--secret-arg-xyz"}
	p.Env = map[string]string{"API_TOKEN_XYZ": "tok-value-123", "DB_PASS": "hunter2-xyz"}
	p.Workdir = "/home/alice/app-dir-xyz"
	if _, err := applyWorker(t, p); err != nil {
		t.Fatal(err)
	}
	unit, err := os.ReadFile(filepath.Join(env.sysDir, "jabali-worker-"+workerJob1+".service"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"artisan-xyz", "queue:work", "secret-arg-xyz", "API_TOKEN_XYZ", "tok-value-123", "DB_PASS", "hunter2-xyz", "app-dir-xyz", "JABALI_EXEC_SPEC"} {
		if strings.Contains(string(unit), s) {
			t.Errorf("unit contains %q:\n%s", s, unit)
		}
	}
	if !strings.Contains(string(unit), "\nExecStart=/usr/local/bin/jabali-ssh-shell --exec-spec\n") {
		t.Errorf("ExecStart wrong:\n%s", unit)
	}
	if !strings.Contains(string(unit), "\nEnvironmentFile="+filepath.Join(env.specDir, workerJob1+".spec")+"\n") {
		t.Errorf("EnvironmentFile wrong:\n%s", unit)
	}
	if !strings.Contains(string(unit), "\nUser=alice\n") || !strings.Contains(string(unit), "\nSlice=jabali-user-alice.slice\n") {
		t.Errorf("User/Slice wrong:\n%s", unit)
	}
}

func TestWorkerApply_SpecFile(t *testing.T) {
	env := newWorkerTestEnv(t)
	p := baseApply(workerJob1, "alice")
	p.Env = map[string]string{"APP_ENV": "production", "SECRET": "a b=c'd\"e"}
	if _, err := applyWorker(t, p); err != nil {
		t.Fatal(err)
	}
	specPath := filepath.Join(env.specDir, workerJob1+".spec")
	fi, err := os.Lstat(specPath)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Errorf("spec mode = %v, want a regular 0600 file", fi.Mode())
	}
	if di, err := os.Lstat(env.specDir); err != nil || !di.IsDir() || di.Mode().Perm() != 0o700 {
		t.Errorf("workers dir = %v (%v), want a 0700 directory", di.Mode(), err)
	}
	if ui, err := os.Stat(filepath.Join(env.sysDir, "jabali-worker-"+workerJob1+".service")); err != nil || ui.Mode().Perm() != 0o644 {
		t.Errorf("unit mode wrong: %v %v", ui, err)
	}
	raw, _ := os.ReadFile(specPath)
	line, ok := strings.CutPrefix(string(raw), "JABALI_EXEC_SPEC=")
	if !ok || !strings.HasSuffix(line, "\n") || strings.Count(line, "\n") != 1 {
		t.Fatalf("spec file is not one JABALI_EXEC_SPEC= line: %q", raw)
	}
	got, err := execspec.Decode(strings.TrimSuffix(line, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := execspec.Spec{V: 1, Argv: p.Argv, Env: p.Env, Workdir: p.Workdir}
	if got.V != want.V || strings.Join(got.Argv, "\x00") != strings.Join(want.Argv, "\x00") || got.Workdir != want.Workdir || len(got.Env) != 2 || got.Env["SECRET"] != want.Env["SECRET"] {
		t.Fatalf("spec decodes to %+v, want %+v", got, want)
	}
	if err := execspec.Validate(got, "/home/alice"); err != nil {
		t.Fatalf("the shell would refuse the spec: %v", err)
	}
	noTempFiles(t, env.specDir)
	noTempFiles(t, env.sysDir)

	// A spec left with a looser mode is rewritten 0600.
	if err := os.Chmod(specPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := applyWorker(t, p); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(specPath); fi.Mode().Perm() != 0o600 {
		t.Errorf("spec mode after re-apply = %v, want 0600", fi.Mode().Perm())
	}
}

func TestWorkerApply_EnabledCommands(t *testing.T) {
	env := newWorkerTestEnv(t)
	unit := "jabali-worker-" + workerJob1 + ".service"
	env.respond = activeState("active")

	res, err := applyWorker(t, baseApply(workerJob1, "alice"))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed || res.ActiveState != "active" {
		t.Fatalf("first apply = %+v", res)
	}
	want := []string{
		"systemctl daemon-reload",
		"systemctl enable " + unit,
		"systemctl reset-failed " + unit,
		"systemctl restart " + unit,
		"systemctl show " + unit + " --no-pager -p ActiveState",
	}
	if got := env.joined(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Unchanged and running: no reload, no restart, no start.
	env.calls = nil
	res, err = applyWorker(t, baseApply(workerJob1, "alice"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed {
		t.Fatal("identical apply reported a change")
	}
	for _, c := range []string{"systemctl daemon-reload", "systemctl restart", "systemctl start", "systemctl reset-failed"} {
		if env.called(c) {
			t.Errorf("unchanged running worker got %q: %v", c, env.joined())
		}
	}

	// Unchanged and not running: start, no restart.
	env.calls = nil
	env.respond = activeState("failed")
	if _, err := applyWorker(t, baseApply(workerJob1, "alice")); err != nil {
		t.Fatal(err)
	}
	if !env.called("systemctl start "+unit) || env.called("systemctl restart") {
		t.Errorf("unchanged stopped worker: %v", env.joined())
	}
	if got := env.joined(); !(len(got) >= 3 && got[len(got)-3] == "systemctl reset-failed "+unit && got[len(got)-2] == "systemctl start "+unit) {
		t.Errorf("start must follow reset-failed (a start-limit hit refuses it): %v", got)
	}

	// A changed spec (env only) restarts it.
	env.calls = nil
	p := baseApply(workerJob1, "alice")
	p.Env["APP_ENV"] = "staging"
	if res, err := applyWorker(t, p); err != nil || !res.Changed {
		t.Fatalf("env change: %+v %v", res, err)
	}
	if !env.called("systemctl daemon-reload") || !env.called("systemctl restart "+unit) {
		t.Errorf("changed worker: %v", env.joined())
	}
}

// Off (by the account, or because the package lost SSH): disable and stop,
// never start, and keep both files.
func TestWorkerApply_DisabledStopsWithoutStart(t *testing.T) {
	unit := "jabali-worker-" + workerJob1 + ".service"
	for _, c := range []struct {
		name           string
		enabled, shell bool
	}{
		{"enabled=false", false, true},
		{"allow_shell_scripts=false", true, false},
		{"both false", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := newWorkerTestEnv(t)
			p := baseApply(workerJob1, "alice")
			p.Enabled, p.AllowShellScripts = c.enabled, c.shell
			if _, err := applyWorker(t, p); err != nil {
				t.Fatal(err)
			}
			if !env.called("systemctl disable "+unit) || !env.called("systemctl stop "+unit) {
				t.Errorf("no disable+stop: %v", env.joined())
			}
			for _, bad := range []string{"systemctl start", "systemctl restart", "systemctl enable", "systemctl reset-failed"} {
				if env.called(bad) {
					t.Errorf("%q issued for an off worker: %v", bad, env.joined())
				}
			}
			for _, f := range []string{filepath.Join(env.sysDir, unit), filepath.Join(env.specDir, workerJob1+".spec")} {
				if _, err := os.Stat(f); err != nil {
					t.Errorf("file not kept: %v", err)
				}
			}
		})
	}
}

func TestWorkerApply_Validation(t *testing.T) {
	for _, c := range []struct {
		name string
		mut  func(*agentwire.WorkerApplyParams)
		code string
	}{
		{"bad job id", func(p *agentwire.WorkerApplyParams) { p.JobID = "../ssh" }, agentwire.CodeInvalidArgument},
		{"lowercase job id", func(p *agentwire.WorkerApplyParams) { p.JobID = strings.ToLower(workerJob1) }, agentwire.CodeInvalidArgument},
		{"bad username", func(p *agentwire.WorkerApplyParams) { p.Username = "Alice;" }, agentwire.CodeInvalidArgument},
		{"root", func(p *agentwire.WorkerApplyParams) { p.Username = "root"; p.Workdir = "/root" }, agentwire.CodeInvalidArgument},
		{"unknown account", func(p *agentwire.WorkerApplyParams) { p.Username = "carol"; p.Workdir = "/home/carol" }, agentwire.CodeNotFound},
		{"uid below 1000", func(p *agentwire.WorkerApplyParams) { p.Username = "sysacct"; p.Workdir = "/home/sysacct" }, agentwire.CodeInvalidArgument},
		{"restart enum", func(p *agentwire.WorkerApplyParams) { p.Restart = "on-abnormal" }, agentwire.CodeInvalidArgument},
		{"restart empty", func(p *agentwire.WorkerApplyParams) { p.Restart = "" }, agentwire.CodeInvalidArgument},
		{"restart_sec 0", func(p *agentwire.WorkerApplyParams) { p.RestartSec = 0 }, agentwire.CodeInvalidArgument},
		{"restart_sec 3601", func(p *agentwire.WorkerApplyParams) { p.RestartSec = 3601 }, agentwire.CodeInvalidArgument},
		{"memory 15", func(p *agentwire.WorkerApplyParams) { p.MemoryMaxMB = intp(15) }, agentwire.CodeInvalidArgument},
		{"memory 1048577", func(p *agentwire.WorkerApplyParams) { p.MemoryMaxMB = intp(1048577) }, agentwire.CodeInvalidArgument},
		{"cpu 0", func(p *agentwire.WorkerApplyParams) { p.CPUQuotaPct = intp(0) }, agentwire.CodeInvalidArgument},
		{"cpu 6401", func(p *agentwire.WorkerApplyParams) { p.CPUQuotaPct = intp(6401) }, agentwire.CodeInvalidArgument},
		{"argv empty", func(p *agentwire.WorkerApplyParams) { p.Argv = nil }, agentwire.CodeInvalidArgument},
		{"env HOME", func(p *agentwire.WorkerApplyParams) { p.Env = map[string]string{"HOME": "/home/bob"} }, agentwire.CodeInvalidArgument},
		{"workdir in another home", func(p *agentwire.WorkerApplyParams) { p.Workdir = "/home/bob/app" }, agentwire.CodeInvalidArgument},
		{"workdir dotdot", func(p *agentwire.WorkerApplyParams) { p.Workdir = "/home/alice/../bob" }, agentwire.CodeInvalidArgument},
		{"spec over 64 KiB", func(p *agentwire.WorkerApplyParams) {
			p.Env = map[string]string{}
			for i := 0; i < 9; i++ {
				p.Env["V"+string(rune('A'+i))] = strings.Repeat("x", 8000)
			}
		}, agentwire.CodeInvalidArgument},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := newWorkerTestEnv(t)
			p := baseApply(workerJob1, "alice")
			c.mut(&p)
			_, err := applyWorker(t, p)
			if err == nil {
				t.Fatal("accepted")
			}
			if got := agentCode(t, err); got != c.code {
				t.Errorf("code = %s, want %s (%v)", got, c.code, err)
			}
			if len(env.calls) != 0 {
				t.Errorf("refused apply ran commands: %v", env.joined())
			}
			if entries, _ := os.ReadDir(env.sysDir); len(entries) != 0 {
				t.Errorf("refused apply wrote a unit")
			}
			if _, err := os.Stat(env.specDir); err == nil {
				t.Errorf("refused apply made the spec dir")
			}
		})
	}

	// The bounds themselves pass.
	newWorkerTestEnv(t)
	for _, mut := range []func(*agentwire.WorkerApplyParams){
		func(p *agentwire.WorkerApplyParams) { p.RestartSec = 1; p.Restart = "always" },
		func(p *agentwire.WorkerApplyParams) { p.RestartSec = 3600; p.Restart = "no" },
		func(p *agentwire.WorkerApplyParams) { p.MemoryMaxMB, p.CPUQuotaPct = intp(16), intp(1) },
		func(p *agentwire.WorkerApplyParams) { p.MemoryMaxMB, p.CPUQuotaPct = intp(1048576), intp(6400) },
	} {
		p := baseApply(workerJob1, "alice")
		mut(&p)
		if _, err := applyWorker(t, p); err != nil {
			t.Errorf("in-bounds apply refused: %v", err)
		}
	}
}

// A refusal never echoes an env value: they are secrets.
func TestWorkerApply_ErrorsDoNotEchoEnvValues(t *testing.T) {
	newWorkerTestEnv(t)
	const secret = "tok-SECRET-value"
	for _, e := range []map[string]string{
		{"TOKEN": secret + strings.Repeat("x", 8192)},
		{"TOKEN": secret + "\x00"},
		{"TOKEN=" + secret: "x"},
	} {
		p := baseApply(workerJob1, "alice")
		p.Env = e
		_, err := applyWorker(t, p)
		if err == nil {
			t.Fatal("accepted")
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error echoes the value: %v", err)
		}
	}
}

func TestWorkerApply_RefusesAnotherAccountsJob(t *testing.T) {
	env := newWorkerTestEnv(t)
	path := plantWorkerUnit(t, env, workerJob1, "bob")
	before, _ := os.ReadFile(path)
	_, err := applyWorker(t, baseApply(workerJob1, "alice"))
	if err == nil || agentCode(t, err) != agentwire.CodeFailedPrecondition {
		t.Fatalf("err = %v, want failed_precondition", err)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Error("bob's unit was rewritten")
	}
	if _, err := os.Stat(filepath.Join(env.specDir, workerJob1+".spec")); err == nil {
		t.Error("a spec was written for bob's job")
	}
	if len(env.calls) != 0 {
		t.Errorf("commands ran: %v", env.joined())
	}
}

// A symlink at the unit path is refused, never followed.
func TestWorkerApply_RefusesSymlinkedUnit(t *testing.T) {
	env := newWorkerTestEnv(t)
	target := filepath.Join(t.TempDir(), "elsewhere.service")
	if err := os.WriteFile(target, []byte("User=alice\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(env.sysDir, "jabali-worker-"+workerJob1+".service")); err != nil {
		t.Fatal(err)
	}
	if _, err := applyWorker(t, baseApply(workerJob1, "alice")); err == nil {
		t.Fatal("applied through a symlinked unit")
	}
	if got, _ := os.ReadFile(target); string(got) != "User=alice\n" {
		t.Error("symlink target written")
	}
}

// A failed write leaves no partial file and starts nothing.
func TestWorkerApply_WriteFailureLeavesNothing(t *testing.T) {
	t.Run("workers dir is a file", func(t *testing.T) {
		env := newWorkerTestEnv(t)
		if err := os.WriteFile(env.specDir, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := applyWorker(t, baseApply(workerJob1, "alice")); err == nil {
			t.Fatal("applied")
		}
		if entries, _ := os.ReadDir(env.sysDir); len(entries) != 0 {
			t.Error("unit written without a spec")
		}
		if len(env.calls) != 0 {
			t.Errorf("commands ran: %v", env.joined())
		}
	})
	t.Run("spec path is a directory", func(t *testing.T) {
		env := newWorkerTestEnv(t)
		if err := os.MkdirAll(filepath.Join(env.specDir, workerJob1+".spec"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := applyWorker(t, baseApply(workerJob1, "alice")); err == nil {
			t.Fatal("applied")
		}
		noTempFiles(t, env.specDir)
		if entries, _ := os.ReadDir(env.sysDir); len(entries) != 0 {
			t.Error("unit written without a spec")
		}
		if len(env.calls) != 0 {
			t.Errorf("commands ran: %v", env.joined())
		}
	})
	t.Run("unit dir missing", func(t *testing.T) {
		env := newWorkerTestEnv(t)
		env.sysDir = filepath.Join(env.sysDir, "absent")
		if _, err := applyWorker(t, baseApply(workerJob1, "alice")); err == nil {
			t.Fatal("applied")
		}
		noTempFiles(t, env.specDir)
		if len(env.calls) != 0 {
			t.Errorf("commands ran: %v", env.joined())
		}
	})
}

func TestWorkerVerbsRegistered(t *testing.T) {
	have := map[string]bool{}
	for _, c := range Default.Commands() {
		have[c] = true
	}
	for _, c := range []string{"worker.apply", "worker.remove", "worker.restart", "worker.status", "worker.logs", "worker.list", "worker.hold_all"} {
		if !have[c] {
			t.Errorf("%s not registered", c)
		}
	}
}

// Off: stop and disable come before any write, so a write that fails never
// leaves running a worker that should be off.
func TestWorkerApply_OffStopsBeforeAnyWrite(t *testing.T) {
	env := newWorkerTestEnv(t)
	unit := "jabali-worker-" + workerJob1 + ".service"
	if err := os.WriteFile(env.specDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := baseApply(workerJob1, "alice")
	p.AllowShellScripts = false
	if _, err := applyWorker(t, p); err == nil {
		t.Fatal("applied with no spec dir")
	}
	want := []string{"systemctl disable " + unit, "systemctl stop " + unit}
	if got := env.joined(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls = %v, want %v", got, want)
	}

	// A real stop failure is reported before anything is written.
	env2 := newWorkerTestEnv(t)
	env2.respond = func(call []string) (string, string) {
		if call[1] == "stop" {
			return "", "Job failed: timeout"
		}
		return "", ""
	}
	if _, err := applyWorker(t, p); err == nil {
		t.Fatal("stop failure not reported")
	}
	if _, err := os.Stat(env2.specDir); err == nil {
		t.Error("files written after a failed stop")
	}
}

// An apply that fails after its writes leaves a pending marker; the next,
// identical apply redoes the reload and restart instead of reporting no change.
func TestWorkerApply_FailedApplyIsRedone(t *testing.T) {
	env := newWorkerTestEnv(t)
	unit := "jabali-worker-" + workerJob1 + ".service"
	pending := filepath.Join(env.specDir, workerJob1+".pending")
	env.respond = func(call []string) (string, string) {
		if call[1] == "restart" {
			return "", "Job failed"
		}
		return "", ""
	}
	if _, err := applyWorker(t, baseApply(workerJob1, "alice")); err == nil {
		t.Fatal("restart failure not reported")
	}
	if fi, err := os.Stat(pending); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("no 0600 pending marker after a failed apply: %v", err)
	}

	env.calls, env.respond = nil, activeState("active")
	res, err := applyWorker(t, baseApply(workerJob1, "alice"))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed || !env.called("systemctl daemon-reload") || !env.called("systemctl restart "+unit) {
		t.Errorf("retry not redone: %+v %v", res, env.joined())
	}
	if _, err := os.Stat(pending); !os.IsNotExist(err) {
		t.Error("pending marker kept after a good apply")
	}

	// Once done, an identical apply is a no-op again.
	env.calls = nil
	if res, err := applyWorker(t, baseApply(workerJob1, "alice")); err != nil || res.Changed || env.called("systemctl restart") {
		t.Errorf("third apply: %+v %v %v", res, err, env.joined())
	}
}

// A wrong-typed env never brings its value back in the error.
func TestWorkerApply_BadEnvJSONDoesNotEchoValue(t *testing.T) {
	newWorkerTestEnv(t)
	for _, raw := range []string{
		`{"job_id":"` + workerJob1 + `","username":"alice","env":{"TOKEN":{"x":"MARKER-SECRET"}}}`,
		`{"job_id":"` + workerJob1 + `","username":"alice","env":"MARKER-SECRET"}`,
		`{"job_id":"` + workerJob1 + `","username":"alice","env":{"TOKEN":["MARKER-SECRET"]}}`,
		`{"job_id":"` + workerJob1 + `","username":"alice","env":{"TOKEN":MARKER-SECRET}}`,
	} {
		_, err := workerApplyHandler(context.Background(), json.RawMessage(raw))
		if err == nil {
			t.Fatalf("accepted %s", raw)
		}
		if strings.Contains(err.Error(), "MARKER") {
			t.Errorf("error echoes the value: %v", err)
		}
	}
}

// user.delete and user.rename remove the account's workers by User=, so
// none starts later under a name another account takes.
func TestWorkerRemoveUserWorkerUnits(t *testing.T) {
	env := newWorkerTestEnv(t)
	for _, id := range []string{workerJob1, workerJob2} {
		if _, err := applyWorker(t, baseApply(id, "alice")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := applyWorker(t, baseApply(workerJob3, "bob")); err != nil {
		t.Fatal(err)
	}
	env.calls = nil
	removeUserWorkerUnits(context.Background(), "alice")
	for _, id := range []string{workerJob1, workerJob2} {
		for _, f := range []string{filepath.Join(env.sysDir, "jabali-worker-"+id+".service"), filepath.Join(env.specDir, id+".spec")} {
			if _, err := os.Lstat(f); !os.IsNotExist(err) {
				t.Errorf("%s kept", f)
			}
		}
		if !env.called("systemctl stop jabali-worker-" + id + ".service") {
			t.Errorf("%s not stopped: %v", id, env.joined())
		}
	}
	for _, f := range []string{filepath.Join(env.sysDir, "jabali-worker-"+workerJob3+".service"), filepath.Join(env.specDir, workerJob3+".spec")} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("bob's file gone: %v", err)
		}
	}
	if env.called("systemctl stop jabali-worker-" + workerJob3) {
		t.Error("bob's worker stopped")
	}
}

// A stop never waits on the spec: a disabled apply whose spec no longer
// validates still stops the unit, leaves its files as they were, and then
// reports the spec error.
func TestWorkerApply_DisabledStopsBeforeSpecValidation(t *testing.T) {
	unit := "jabali-worker-" + workerJob1 + ".service"
	for _, c := range []struct {
		name string
		mut  func(*agentwire.WorkerApplyParams)
	}{
		{"workdir outside the home", func(p *agentwire.WorkerApplyParams) { p.Workdir = "/home/bob/app" }},
		{"memory out of range", func(p *agentwire.WorkerApplyParams) { p.MemoryMaxMB = intp(15) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := newWorkerTestEnv(t)
			path := plantWorkerUnit(t, env, workerJob1, "alice")
			specPath := filepath.Join(env.specDir, workerJob1+".spec")
			if err := os.MkdirAll(env.specDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(specPath, []byte("old spec"), 0o600); err != nil {
				t.Fatal(err)
			}
			unitBefore, _ := os.ReadFile(path)
			p := baseApply(workerJob1, "alice")
			p.Enabled = false
			c.mut(&p)
			_, err := applyWorker(t, p)
			if err == nil || agentCode(t, err) != agentwire.CodeInvalidArgument {
				t.Fatalf("err = %v, want invalid_argument", err)
			}
			if !env.called("systemctl disable "+unit) || !env.called("systemctl stop "+unit) {
				t.Errorf("no disable+stop: %v", env.joined())
			}
			if after, _ := os.ReadFile(path); string(after) != string(unitBefore) {
				t.Error("unit changed")
			}
			if after, _ := os.ReadFile(specPath); string(after) != "old spec" {
				t.Error("spec changed")
			}
		})
	}
}

// An enabled apply with a bad spec still runs no systemctl at all.
func TestWorkerApply_EnabledBadSpecRunsNothing(t *testing.T) {
	env := newWorkerTestEnv(t)
	p := baseApply(workerJob1, "alice")
	p.Workdir = "/home/bob/app"
	if _, err := applyWorker(t, p); err == nil || agentCode(t, err) != agentwire.CodeInvalidArgument {
		t.Fatalf("err = %v, want invalid_argument", err)
	}
	if len(env.calls) != 0 {
		t.Errorf("commands ran: %v", env.joined())
	}
}

// A disabled apply for another account's unit is refused before any stop.
func TestWorkerApply_DisabledRefusesAnotherAccountsJob(t *testing.T) {
	env := newWorkerTestEnv(t)
	plantWorkerUnit(t, env, workerJob1, "bob")
	p := baseApply(workerJob1, "alice")
	p.Enabled = false
	if _, err := applyWorker(t, p); err == nil || agentCode(t, err) != agentwire.CodeFailedPrecondition {
		t.Fatalf("err = %v, want failed_precondition", err)
	}
	if len(env.calls) != 0 {
		t.Errorf("commands ran: %v", env.joined())
	}
}

// A dash in the account name is escaped in Slice=, or systemd nests the unit
// under another account's slice.
func TestRenderWorkerUnit_EscapesDashInSlice(t *testing.T) {
	unit := renderWorkerUnit(workerUnitOpts{JobID: "01JFWZ2X8M3N4P5Q6R7S8T9V0W", Username: "a-b", Group: "a-b", SpecPath: "/x.spec", Restart: "no", RestartSec: 1})
	if !strings.Contains(unit, "\nUser=a-b\n") || !strings.Contains(unit, "\nSlice=jabali-user-a\\x2db.slice\n") {
		t.Fatalf("unit has a raw or missing slice:\n%s", unit)
	}
}

func TestRenderWorkerUnit_NoPHPSocketDir(t *testing.T) {
	unit := renderWorkerUnit(workerUnitOpts{JobID: workerJob1, Username: "alice", Group: "alice", SpecPath: "/x.spec", Restart: "no", RestartSec: 1})
	for _, want := range []string{"\nInaccessiblePaths=-/run/php\n", "\nInaccessiblePaths=-/run/dbus/system_bus_socket\n"} {
		if !strings.Contains(unit, want) {
			t.Errorf("worker unit missing %q:\n%s", want, unit)
		}
	}
}

// A worker unit on disk from before the PHP socket directory was hidden is
// rewritten and restarted by the next apply, once.
func TestWorkerApply_StaleUnitRestartsOnce(t *testing.T) {
	env := newWorkerTestEnv(t)
	unit := "jabali-worker-" + workerJob1 + ".service"
	env.respond = activeState("active")
	if _, err := applyWorker(t, baseApply(workerJob1, "alice")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(env.sysDir, unit)
	cur, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	stale := strings.Replace(string(cur), "InaccessiblePaths=-/run/php\n", "", 1)
	if stale == string(cur) {
		t.Fatal("rendered worker unit has no /run/php line")
	}
	if err := os.WriteFile(path, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}

	env.calls = nil
	res, err := applyWorker(t, baseApply(workerJob1, "alice"))
	if err != nil || !res.Changed || !env.called("systemctl restart "+unit) {
		t.Fatalf("stale unit: %+v %v %v", res, err, env.joined())
	}
	if got, _ := os.ReadFile(path); string(got) != string(cur) {
		t.Fatalf("unit not rewritten:\n%s", got)
	}
	env.calls = nil
	if res, err := applyWorker(t, baseApply(workerJob1, "alice")); err != nil || res.Changed || env.called("systemctl restart") {
		t.Fatalf("second apply: %+v %v %v", res, err, env.joined())
	}
}
