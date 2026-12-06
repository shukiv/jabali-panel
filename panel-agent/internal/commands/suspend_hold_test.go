package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// holdCall is one command the stub saw: its argv and what it read on stdin.
type holdCall struct {
	argv  []string
	stdin string
}

// captureHoldExec answers the i-th command with outs[i] (exit 0). The
// returned func lists every command run so far, with its stdin.
func captureHoldExec(t *testing.T, outs ...string) func() []holdCall {
	t.Helper()
	dir := t.TempDir()
	var calls []holdCall
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		i := len(calls)
		calls = append(calls, holdCall{argv: append([]string{name}, args...)})
		out := ""
		if i < len(outs) {
			out = outs[i]
		}
		in := filepath.Join(dir, "stdin"+strconv.Itoa(i))
		return exec.CommandContext(ctx, "/bin/sh", "-c", `cat > "$1"; printf '%s' "$0"`, out, in)
	}
	t.Cleanup(func() { execCommandContext = prev })
	return func() []holdCall {
		out := make([]holdCall, len(calls))
		for i, c := range calls {
			b, _ := os.ReadFile(filepath.Join(dir, "stdin"+strconv.Itoa(i)))
			out[i] = holdCall{argv: c.argv, stdin: string(b)}
		}
		return out
	}
}

func dbLock(t *testing.T, p map[string]any) (dbAccountsLockResponse, error) {
	t.Helper()
	raw, _ := json.Marshal(p)
	res, err := dbAccountsLockHandler(context.Background(), raw)
	if err != nil {
		return dbAccountsLockResponse{}, err
	}
	return res.(dbAccountsLockResponse), nil
}

// A lock moves only the accounts that were unlocked, on every host they have,
// names the ones it moved, and ends every listed account's connections. Names
// and hosts reach the SQL as escaped literals.
func TestDBAccountsLock_MariaDBLocksOnlyUnlockedAndKillsConnections(t *testing.T) {
	calls := captureHoldExec(t,
		"alice_u\tlocalhost\t0\nalice_u\to'host\t0\nalice_db\tlocalhost\t1\n",
		"",
	)
	res, err := dbLock(t, map[string]any{"engine": "mariadb", "accounts": []string{"alice_u", "alice_db"}, "lock": true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Changed, []string{"alice_u"}) {
		t.Fatalf("changed = %v, want only the account that was unlocked", res.Changed)
	}
	got := calls()
	if len(got) != 2 {
		t.Fatalf("ran %d commands, want the state query and one batch", len(got))
	}
	if !strings.Contains(got[0].stdin, "WHERE User IN ('alice_u','alice_db')") || !strings.Contains(got[0].stdin, "account_locked") {
		t.Fatalf("state query:\n%s", got[0].stdin)
	}
	batch := got[1].stdin
	for _, want := range []string{
		"ALTER USER IF EXISTS 'alice_u'@'localhost' ACCOUNT LOCK;",
		"ALTER USER IF EXISTS 'alice_u'@'o''host' ACCOUNT LOCK;",
		"KILL CONNECTION USER 'alice_u';",
		"KILL CONNECTION USER 'alice_db';",
	} {
		if !strings.Contains(batch, want) {
			t.Errorf("batch lacks %q:\n%s", want, batch)
		}
	}
	if strings.Contains(batch, "'alice_db'@") {
		t.Errorf("an account that was already locked must not be touched:\n%s", batch)
	}
}

// An unlock moves only locked accounts and ends no connection.
func TestDBAccountsLock_MariaDBUnlocksOnlyLocked(t *testing.T) {
	calls := captureHoldExec(t, "alice_u\tlocalhost\t1\nalice_db\tlocalhost\t0\n", "")
	res, err := dbLock(t, map[string]any{"engine": "mariadb", "accounts": []string{"alice_u", "alice_db"}, "lock": false})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Changed, []string{"alice_u"}) {
		t.Fatalf("changed = %v", res.Changed)
	}
	batch := calls()[1].stdin
	if !strings.Contains(batch, "ALTER USER IF EXISTS 'alice_u'@'localhost' ACCOUNT UNLOCK;") || strings.Contains(batch, "alice_db") || strings.Contains(batch, "KILL") {
		t.Fatalf("batch:\n%s", batch)
	}
}

// A name the panel could never have made, or one of the server's own
// accounts, is refused before any SQL runs.
func TestDBAccountsLock_RefusesABadOrReservedName(t *testing.T) {
	for _, name := range []string{"x'; DROP USER root; --", "root", "mysql"} {
		calls := captureHoldExec(t)
		_, err := dbLock(t, map[string]any{"engine": "mariadb", "accounts": []string{"alice_u", name}, "lock": true})
		var ae *agentwire.AgentError
		if !errors.As(err, &ae) || ae.Code != agentwire.CodeInvalidArgument {
			t.Fatalf("%q: err = %v, want invalid_argument", name, err)
		}
		if len(calls()) != 0 {
			t.Fatalf("%q: no command may run for a refused name", name)
		}
	}
}

// PostgreSQL: NOLOGIN for a role that can log in (never a superuser), its
// sessions ended; the names reach psql as variables.
func TestDBAccountsLock_PostgresTakesLoginAndEndsSessions(t *testing.T) {
	prev := pgPresent
	pgPresent = func() bool { return true }
	t.Cleanup(func() { pgPresent = prev })
	calls := captureHoldExec(t, "JABALI_CHANGED alice_u\n")
	res, err := dbLock(t, map[string]any{"engine": "postgres", "accounts": []string{"alice_u"}, "lock": true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Changed, []string{"alice_u"}) {
		t.Fatalf("changed = %v", res.Changed)
	}
	s := calls()[0].stdin
	for _, want := range []string{"\\set r0 'alice_u'", "AND rolcanlogin AND NOT rolsuper", "ALTER ROLE :\"r0\" NOLOGIN;", "pg_terminate_backend(pid)", "usename = :'r0'"} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q:\n%s", want, s)
		}
	}
}

// A server without PostgreSQL has nothing to lock.
func TestDBAccountsLock_PostgresAbsentIsANoOp(t *testing.T) {
	prev := pgPresent
	pgPresent = func() bool { return false }
	t.Cleanup(func() { pgPresent = prev })
	calls := captureHoldExec(t)
	res, err := dbLock(t, map[string]any{"engine": "postgres", "accounts": []string{"alice_u"}, "lock": true})
	if err != nil || len(res.Changed) != 0 || len(calls()) != 0 {
		t.Fatalf("res=%v err=%v calls=%d", res, err, len(calls()))
	}
}

// A password change on an existing role keeps its LOGIN as it is, so a
// suspended owner's NOLOGIN role stays locked.
func TestDBPgCreateRole_PasswordChangeLeavesLoginAlone(t *testing.T) {
	calls := captureHoldExec(t, "")
	if err := pgCreateRole(t, map[string]any{"role": "alice_u", "password": "Secret123x"}); err != nil {
		t.Fatal(err)
	}
	s := calls()[0].stdin
	if !strings.Contains(s, `ALTER ROLE "alice_u" WITH PASSWORD 'Secret123x';`) || strings.Contains(s, `ALTER ROLE "alice_u" WITH LOGIN`) {
		t.Fatalf("script:\n%s", s)
	}
}

// app.suspend says whether the app ran, stops its builds and disables its
// unit so a reboot does not start it.
func TestAppSuspend_StopsAndDisables(t *testing.T) {
	prev := appUnitExists
	appUnitExists = func(string) bool { return true }
	t.Cleanup(func() { appUnitExists = prev })
	calls := captureHoldExec(t)
	raw, _ := json.Marshal(map[string]any{"app_id": "01HAPP"})
	res, err := appSuspendHandler(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if !res.(appSuspendResponse).WasActive {
		t.Fatal("is-active answered 0: the app was running")
	}
	var argv []string
	for _, c := range calls() {
		argv = append(argv, strings.Join(c.argv, " "))
	}
	joined := strings.Join(argv, "\n")
	for _, want := range []string{
		"systemctl stop jabali-app-build-01HAPP-*.scope",
		"systemctl is-active --quiet jabali-app-01HAPP.service",
		"systemctl disable --now --quiet jabali-app-01HAPP.service",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("ran:\n%s\nwant %q", joined, want)
		}
	}
}

// app.resume enables and starts the unit; one that is gone is left to the
// reconciler.
func TestAppResume_EnablesAndStarts(t *testing.T) {
	prev := appUnitExists
	t.Cleanup(func() { appUnitExists = prev })

	appUnitExists = func(string) bool { return true }
	calls := captureHoldExec(t)
	raw, _ := json.Marshal(map[string]any{"app_id": "01HAPP"})
	res, err := appResumeHandler(context.Background(), raw)
	if err != nil || !res.(appResumeResponse).Started {
		t.Fatalf("res=%v err=%v", res, err)
	}
	if got := strings.Join(calls()[0].argv, " "); got != "systemctl enable --now --quiet jabali-app-01HAPP.service" {
		t.Fatalf("ran %q", got)
	}

	appUnitExists = func(string) bool { return false }
	calls = captureHoldExec(t)
	if res, err := appResumeHandler(context.Background(), raw); err != nil || res.(appResumeResponse).Started || len(calls()) != 0 {
		t.Fatalf("res=%v err=%v calls=%d", res, err, len(calls()))
	}
}
