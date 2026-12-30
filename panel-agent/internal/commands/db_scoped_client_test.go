package commands

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// scopedMariaDBWorld stubs the mariadb exec: every client is recorded and
// run as a shell stub that stores its stdin; a dump containing "BOOM" fails.
type scopedMariaDBWorld struct {
	rec     *sqlRecorder
	clients []*exec.Cmd // the prepared scoped clients
	attrs   []syscall.SysProcAttr
	killed  []int
}

func newScopedMariaDBWorld(t *testing.T) *scopedMariaDBWorld {
	t.Helper()
	w := &scopedMariaDBWorld{rec: newSQLRecorder(t)}
	prevExec, prevRun, prevKill := execCommandContext, runScopedMariaDB, scopedGroupKill
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return w.rec.cmd(ctx, name, args, [2]string{"BOOM", "ERROR 1064: bad dump"})
	}
	runScopedMariaDB = func(cmd *exec.Cmd) ([]byte, error) {
		w.clients = append(w.clients, cmd)
		attr := *cmd.SysProcAttr
		w.attrs = append(w.attrs, attr)
		// Run the stub as the test user.
		cmd.SysProcAttr = nil
		return cmd.CombinedOutput()
	}
	scopedGroupKill = func(pgid int) error { w.killed = append(w.killed, pgid); return nil }
	t.Cleanup(func() { execCommandContext, runScopedMariaDB, scopedGroupKill = prevExec, prevRun, prevKill })
	return w
}

func TestScopedMariaDB_RunsSandboxed(t *testing.T) {
	w := newScopedMariaDBWorld(t)
	if err := loadMariaDBDumpScoped(context.Background(), "shop_db", strings.NewReader("SELECT 1;\n")); err != nil {
		t.Fatal(err)
	}
	if len(w.clients) != 1 {
		t.Fatalf("got %d scoped clients, want 1", len(w.clients))
	}
	var args string
	for _, e := range w.rec.all() {
		if strings.Contains(strings.Join(e.args, " "), "--user=jb_s_shop_db") {
			args = " " + strings.Join(e.args, " ")
		}
	}
	for _, want := range []string{" --sandbox", " --local-infile=0", " --protocol=socket --socket=/run/mysqld/mysqld.sock"} {
		if !strings.Contains(args, want) {
			t.Errorf("mariadb argv %q lacks %q", args, want)
		}
	}
}

func TestScopedClients_EnvIsOnlyPathAndPassword(t *testing.T) {
	t.Setenv("JABALI_CANARY", "x")
	want := func(t *testing.T, name string, cmd *exec.Cmd, pwVar string) {
		t.Helper()
		if len(cmd.Env) != 2 || cmd.Env[0] != "PATH=/usr/sbin:/usr/bin:/sbin:/bin" || !strings.HasPrefix(cmd.Env[1], pwVar+"=") {
			t.Errorf("%s env = %v, want PATH and %s only", name, cmd.Env, pwVar)
		}
		for _, e := range cmd.Env {
			if strings.Contains(e, "JABALI_CANARY") {
				t.Errorf("%s env carries the agent's environment: %v", name, cmd.Env)
			}
		}
	}

	m := newScopedMariaDBWorld(t)
	if err := loadMariaDBDumpScoped(context.Background(), "shop_db", strings.NewReader("SELECT 1;\n")); err != nil {
		t.Fatal(err)
	}
	want(t, "mariadb", m.clients[0], "MYSQL_PWD")

	for _, archive := range []bool{false, true} {
		cmds, _ := runPgLoad(t, archive, false)
		name, pwVar := "psql", "PGPASSWORD"
		if archive {
			name = "pg_restore"
		}
		if len(cmds[name]) != 1 {
			t.Fatalf("%s ran %d times", name, len(cmds[name]))
		}
		want(t, name, cmds[name][0], pwVar)
	}
}

// runPgLoad runs pgLoadScoped over the stub exec and returns the psql and
// pg_restore commands it prepared, plus the group-kill calls.
func runPgLoad(t *testing.T, archive, fail bool) (map[string][]*exec.Cmd, []int) {
	t.Helper()
	newPgWorld(t, func(line string) (string, bool) {
		isClient := strings.HasPrefix(line, "pg_restore ") || strings.Contains(line, "-X -q")
		return "", fail && isClient
	})
	cmds := map[string][]*exec.Cmd{}
	var killed []int
	inner := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		c := inner(ctx, name, args...)
		if name == "pg_restore" || (name == "psql" && strings.Contains(strings.Join(args, " "), "-X -q")) {
			cmds[name] = append(cmds[name], c)
		}
		return c
	}
	prevKill := scopedGroupKill
	scopedGroupKill = func(pgid int) error { killed = append(killed, pgid); return nil }
	t.Cleanup(func() { scopedGroupKill = prevKill })
	f := dumpFile(t)
	if !archive {
		p := t.TempDir() + "/plain.sql"
		mustWrite(t, p, "SELECT 1;\n")
		var err error
		if f, err = os.Open(p); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
	}
	err := pgLoadScoped(context.Background(), "alice_pgx", f, "", nil)
	if fail && err == nil {
		t.Fatal("the failing load succeeded")
	}
	if !fail && err != nil {
		t.Fatal(err)
	}
	return cmds, killed
}

func TestScopedClients_OwnProcessGroupAndDeathSignal(t *testing.T) {
	nobody, err := user.Lookup("nobody")
	if err != nil {
		t.Skip("no nobody account here")
	}
	uid, _ := strconv.ParseUint(nobody.Uid, 10, 32)
	checkAttr := func(t *testing.T, name string, a *syscall.SysProcAttr) {
		t.Helper()
		if !a.Setpgid || a.Pdeathsig != syscall.SIGKILL {
			t.Errorf("%s: Setpgid=%v Pdeathsig=%v, want true and SIGKILL", name, a.Setpgid, a.Pdeathsig)
		}
	}

	for _, fail := range []bool{false, true} {
		w := newScopedMariaDBWorld(t)
		dump := "SELECT 1;\n"
		if fail {
			dump = "BOOM;\n"
		}
		err := loadMariaDBDumpScoped(context.Background(), "shop_db", strings.NewReader(dump))
		if (err != nil) != fail {
			t.Fatalf("fail=%v: load error = %v", fail, err)
		}
		checkAttr(t, "mariadb", &w.attrs[0])
		if c := w.attrs[0].Credential; c == nil || uint64(c.Uid) != uid {
			t.Errorf("mariadb credential = %+v, want uid %d", c, uid)
		}
		if len(w.killed) != 1 || w.killed[0] >= 0 || w.killed[0] != -w.clients[0].Process.Pid {
			t.Errorf("fail=%v: group kill calls = %v, want -pid %d", fail, w.killed, w.clients[0].Process.Pid)
		}
	}

	for _, archive := range []bool{false, true} {
		for _, fail := range []bool{false, true} {
			cmds, killed := runPgLoad(t, archive, fail)
			name := "psql"
			if archive {
				name = "pg_restore"
			}
			c := cmds[name][0]
			checkAttr(t, name, c.SysProcAttr)
			if len(killed) != 1 || killed[0] != -c.Process.Pid {
				t.Errorf("%s fail=%v: group kill calls = %v, want -%d", name, fail, killed, c.Process.Pid)
			}
		}
	}
}

// The helper keeps the credential it is given.
func TestScopedClientCmd_KeepsTheCredential(t *testing.T) {
	cred := &syscall.Credential{Uid: 65534, Gid: 65534}
	cmd := scopedClientCmd(context.Background(), &syscall.SysProcAttr{Credential: cred}, "X_PWD", "p", "true")
	if cmd.SysProcAttr.Credential != cred {
		t.Error("credential not kept")
	}
}

var identifiedBy = regexp.MustCompile(`IDENTIFIED BY '([0-9a-f]+)'`)

func TestScopedShadow_UnlockedOnlyDuringTheLoad(t *testing.T) {
	for _, fail := range []bool{false, true} {
		w := newScopedMariaDBWorld(t)
		dump := "SELECT 1;\n"
		if fail {
			dump = "BOOM;\n"
		}
		err := loadMariaDBDumpScoped(context.Background(), "shop_db", strings.NewReader(dump))
		if (err != nil) != fail {
			t.Fatalf("fail=%v: load error = %v", fail, err)
		}
		sqls := w.rec.sqls()
		if len(sqls) < 3 {
			t.Fatalf("recorded %d statements", len(sqls))
		}
		prov, last := sqls[0], sqls[len(sqls)-1]
		if !strings.Contains(prov, "ACCOUNT UNLOCK") {
			t.Errorf("fail=%v: provision lacks ACCOUNT UNLOCK: %s", fail, prov)
		}
		if !strings.Contains(last, "'jb_s_shop_db'@'localhost' IDENTIFIED BY") || !strings.HasSuffix(strings.TrimSpace(last), "ACCOUNT LOCK") {
			t.Errorf("fail=%v: last statement is not the re-lock: %s", fail, last)
		}
		if strings.Count(prov, "WITH MAX_USER_CONNECTIONS 4") != 2 {
			t.Errorf("fail=%v: provision lacks the connection limit on CREATE and ALTER: %s", fail, prov)
		}
		pw := identifiedBy.FindStringSubmatch(prov)
		lw := identifiedBy.FindStringSubmatch(last)
		if pw == nil || lw == nil {
			t.Fatalf("fail=%v: passwords are not hex: %q / %q", fail, prov, last)
		}
		if pw[1] == lw[1] {
			t.Errorf("fail=%v: the lock password equals the load password", fail)
		}
	}
}

func TestScopedShadow_StartupLocksExisting(t *testing.T) {
	rec := newSQLRecorder(t)
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		for _, a := range args {
			if a == "-N" { // the account listing
				return exec.CommandContext(ctx, "printf", "%s", "jb_s_shop\njb_s_blog-x\njb_s_bad'name\n")
			}
		}
		return rec.cmd(ctx, name, args)
	}
	t.Cleanup(func() { execCommandContext = prev })

	LockScopedShadowAccounts(context.Background(), moodleHealLog())

	sqls := rec.sqls()
	if len(sqls) != 2 {
		t.Fatalf("got %d statements %q, want 2", len(sqls), sqls)
	}
	var pws []string
	for i, name := range []string{"jb_s_shop", "jb_s_blog-x"} {
		if !strings.Contains(sqls[i], "'"+name+"'@'localhost' IDENTIFIED BY '") || !strings.HasSuffix(strings.TrimSpace(sqls[i]), "ACCOUNT LOCK") {
			t.Errorf("statement %d = %s", i, sqls[i])
		}
		pws = append(pws, identifiedBy.FindStringSubmatch(sqls[i])[1])
	}
	if pws[0] == pws[1] {
		t.Error("both accounts got the same password")
	}
	// The passwords are random hex, which can contain "bad"; match the account name.
	if strings.Contains(strings.Join(sqls, "\n"), "jb_s_bad") {
		t.Error("an invalid name reached SQL")
	}
}
