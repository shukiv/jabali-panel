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

// captureHoldExec answers the i-th command with outs[i] (exit 0, or 1 for an
// answer starting "EXIT1:"). The
// returned func lists every command run so far, with its stdin.
func captureHoldExec(t *testing.T, outs ...string) func() []holdCall {
	t.Helper()
	dir := t.TempDir()
	var calls []holdCall
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		i := len(calls)
		calls = append(calls, holdCall{argv: append([]string{name}, args...)})
		out, code := "", "0"
		if i < len(outs) {
			out = outs[i]
		}
		// An answer starting "EXIT1:" makes the command fail.
		if rest, ok := strings.CutPrefix(out, "EXIT1:"); ok {
			out, code = rest, "1"
		}
		in := filepath.Join(dir, "stdin"+strconv.Itoa(i))
		return exec.CommandContext(ctx, "/bin/sh", "-c", `cat > "$1"; printf '%s' "$0"; exit `+code, out, in)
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
// names the ones it moved, then ends every listed account's connections in a
// separate, best-effort batch. Names and hosts reach the SQL as escaped
// literals.
func TestDBAccountsLock_MariaDBLocksOnlyUnlockedAndKillsConnections(t *testing.T) {
	calls := captureHoldExec(t,
		"alice_u\tlocalhost\t0\nalice_u\to'host\t0\nalice_db\tlocalhost\t1\n",
		"",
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
	if len(got) != 3 {
		t.Fatalf("ran %d commands, want the state query, the locks and the kills", len(got))
	}
	q := got[0].stdin
	for _, want := range []string{"WHERE User IN ('alice_u','alice_db')", `Priv LIKE '%"account_locked":true%'`, "JSON_VALUE(Priv, '$.account_locked') IN ('true', '1')"} {
		if !strings.Contains(q, want) {
			t.Errorf("state query lacks %q:\n%s", want, q)
		}
	}
	locks := got[1].stdin
	for _, want := range []string{
		"ALTER USER IF EXISTS 'alice_u'@'localhost' ACCOUNT LOCK;",
		"ALTER USER IF EXISTS 'alice_u'@'o''host' ACCOUNT LOCK;",
	} {
		if !strings.Contains(locks, want) {
			t.Errorf("locks lack %q:\n%s", want, locks)
		}
	}
	if strings.Contains(locks, "'alice_db'@") || strings.Contains(locks, "KILL") {
		t.Errorf("an account that was already locked must not be touched, and the kills come apart:\n%s", locks)
	}
	if kills := got[2].stdin; !strings.Contains(kills, "KILL CONNECTION USER 'alice_u';") || !strings.Contains(kills, "KILL CONNECTION USER 'alice_db';") {
		t.Errorf("kills:\n%s", kills)
	}
}

// A failed KILL does not lose what the lock moved: the record would be gone,
// and the next pass sees the account locked and no change.
func TestDBAccountsLock_FailedKillKeepsTheRecord(t *testing.T) {
	captureHoldExec(t, "alice_u\tlocalhost\t0\n", "", "EXIT1:ERROR 1094 (HY000): Unknown thread id")
	res, err := dbLock(t, map[string]any{"engine": "mariadb", "accounts": []string{"alice_u"}, "lock": true})
	if err != nil || !reflect.DeepEqual(res.Changed, []string{"alice_u"}) {
		t.Fatalf("res=%v err=%v, want alice_u locked and reported", res, err)
	}
}

// A failed lock is an error, so the panel records nothing it did not do.
func TestDBAccountsLock_FailedLockIsAnError(t *testing.T) {
	captureHoldExec(t, "alice_u\tlocalhost\t0\n", "EXIT1:ERROR 1227 (42000): Access denied")
	if _, err := dbLock(t, map[string]any{"engine": "mariadb", "accounts": []string{"alice_u"}, "lock": true}); err == nil {
		t.Fatal("want an error")
	}
}

// An unlock unlocks every host of each named account, whatever the state
// reads, and ends no connection.
func TestDBAccountsLock_MariaDBUnlockDoesNotTrustTheState(t *testing.T) {
	calls := captureHoldExec(t, "alice_u\tlocalhost\t1\nalice_db\tlocalhost\t0\n", "")
	res, err := dbLock(t, map[string]any{"engine": "mariadb", "accounts": []string{"alice_u", "alice_db"}, "lock": false})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Changed, []string{"alice_db", "alice_u"}) {
		t.Fatalf("changed = %v", res.Changed)
	}
	got := calls()
	if len(got) != 2 {
		t.Fatalf("ran %d commands, want the host query and the unlocks", len(got))
	}
	batch := got[1].stdin
	if !strings.Contains(batch, "ALTER USER IF EXISTS 'alice_u'@'localhost' ACCOUNT UNLOCK;") || !strings.Contains(batch, "ALTER USER IF EXISTS 'alice_db'@'localhost' ACCOUNT UNLOCK;") || strings.Contains(batch, "KILL") {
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

// cron.hold_root stops and disables the system timer of a tenant's old root
// job (outside the user's manager), and a release starts it again. A job
// with no system timer is skipped.
func TestCronHoldRoot_HoldsAndReleasesSystemTimers(t *testing.T) {
	prev, prevOn, prevDir := rootCronTimerExists, rootCronTimerOn, rootCronHeldDir
	rootCronTimerExists = func(id string) bool { return id == "01JR00TJ0B0000000000RTJ0B1" }
	rootCronTimerOn = func(context.Context, string) bool { return true }
	rootCronHeldDir = t.TempDir()
	t.Cleanup(func() { rootCronTimerExists, rootCronTimerOn, rootCronHeldDir = prev, prevOn, prevDir })

	calls := captureHoldExec(t)
	raw, _ := json.Marshal(map[string]any{"job_ids": []string{"01JR00TJ0B0000000000RTJ0B1", "01JR00TJ0B0000000000NXJ0B2"}, "hold": true})
	res, err := cronHoldRootHandler(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := res.(map[string]any)["changed"]; !reflect.DeepEqual(got, []string{"01JR00TJ0B0000000000RTJ0B1"}) {
		t.Fatalf("changed = %v", got)
	}
	var argv []string
	for _, c := range calls() {
		argv = append(argv, strings.Join(c.argv, " "))
	}
	want := []string{
		"systemctl disable --now --quiet jabali-cron-01JR00TJ0B0000000000RTJ0B1.timer",
		"systemctl stop jabali-cron-01JR00TJ0B0000000000RTJ0B1.service",
	}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("ran %v, want %v", argv, want)
	}

	calls = captureHoldExec(t)
	raw, _ = json.Marshal(map[string]any{"job_ids": []string{"01JR00TJ0B0000000000RTJ0B1"}, "hold": false})
	if _, err := cronHoldRootHandler(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls()[0].argv, " "); got != "systemctl enable --now --quiet jabali-cron-01JR00TJ0B0000000000RTJ0B1.timer" {
		t.Fatalf("release ran %q", got)
	}

	if fileExists(filepath.Join(rootCronHeldDir, "01JR00TJ0B0000000000RTJ0B1")) {
		t.Fatal("a release drops the record")
	}

	raw, _ = json.Marshal(map[string]any{"job_ids": []string{"../../etc/passwd"}, "hold": true})
	if _, err := cronHoldRootHandler(context.Background(), raw); err == nil {
		t.Fatal("a job id that is not a ULID must be refused")
	}
}

// A timer that was already off when the account was suspended (an admin
// turned it off by hand) is not turned on by the unsuspend: the hold records
// only the timers it turned off.
func TestCronHoldRoot_ReleaseLeavesATimerThatWasOffAlone(t *testing.T) {
	prev, prevOn, prevDir := rootCronTimerExists, rootCronTimerOn, rootCronHeldDir
	rootCronTimerExists = func(string) bool { return true }
	rootCronTimerOn = func(context.Context, string) bool { return false }
	rootCronHeldDir = t.TempDir()
	t.Cleanup(func() { rootCronTimerExists, rootCronTimerOn, rootCronHeldDir = prev, prevOn, prevDir })

	id := "01JR00TJ0B0000000000RTJ0B1"
	calls := captureHoldExec(t)
	raw, _ := json.Marshal(map[string]any{"job_ids": []string{id}, "hold": true})
	res, err := cronHoldRootHandler(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := res.(map[string]any)["changed"]; !reflect.DeepEqual(got, []string{}) {
		t.Fatalf("an off timer is not changed by a hold: %v", got)
	}
	for _, c := range calls() {
		if strings.Contains(strings.Join(c.argv, " "), "disable") {
			t.Fatalf("an off timer needs no disable: %v", c.argv)
		}
	}

	calls = captureHoldExec(t)
	raw, _ = json.Marshal(map[string]any{"job_ids": []string{id}, "hold": false})
	if _, err := cronHoldRootHandler(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if len(calls()) != 0 {
		t.Fatalf("the release turned on a timer that was off before the suspension: %v", calls())
	}
}

// cron.run_now refuses a suspended account's job, and a caller that does not
// say whether the account is suspended, before either run path (the job's
// unit, or runuser for a job with none).
func TestCronRunNow_SuspendedOrUnsaidIsRefused(t *testing.T) {
	calls := captureHoldExec(t)
	for name, tc := range map[string]struct {
		extra map[string]any
		code  string
	}{
		"suspended": {map[string]any{"account_suspended": true}, agentwire.CodeFailedPrecondition},
		"unsaid":    {map[string]any{}, agentwire.CodeInvalidArgument},
	} {
		p := map[string]any{"user_id": "u1", "username": "alice", "job_id": "01JR00TJ0B0000000000SUSP01", "command": "php /home/alice/x/public_html/c.php", "owned_docroots": []string{"/home/alice/x/public_html"}}
		for k, v := range tc.extra {
			p[k] = v
		}
		raw, _ := json.Marshal(p)
		_, err := cronRunNowHandler(context.Background(), raw)
		var ae *agentwire.AgentError
		if !errors.As(err, &ae) || ae.Code != tc.code {
			t.Errorf("%s: err = %v, want %s", name, err, tc.code)
		}
	}
	if len(calls()) != 0 {
		t.Fatalf("nothing may run: %v", calls())
	}
}

// Opening phpMyAdmin unlocks the account's sign-in account, so a failed
// release after a suspension never leaves it locked for good.
func TestDBMysqladminEnsure_UnlocksTheSignInAccount(t *testing.T) {
	calls := captureHoldExec(t, "")
	raw, _ := json.Marshal(map[string]any{"panel_username": "alice"})
	if _, err := dbMysqladminEnsureHandler(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	got := calls()
	if len(got) == 0 || !strings.Contains(got[len(got)-1].stdin, "ALTER USER 'alice_mysqladmin'@'localhost' IDENTIFIED BY ") || !strings.Contains(got[len(got)-1].stdin, " ACCOUNT UNLOCK;") {
		t.Fatalf("ran %v", got)
	}
}
