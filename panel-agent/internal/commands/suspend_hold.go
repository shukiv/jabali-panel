package commands

// The host side of a suspension that the account's own login lock does not
// reach: its database accounts, its Python/Node.js apps and its cron runs.
// The panel decides which of them to hold (the rows of a suspended owner)
// and records what a hold changed, so a release undoes exactly that.
//
//   - db.accounts.lock: lock or unlock database accounts (MariaDB ACCOUNT
//     LOCK, PostgreSQL NOLOGIN). It reports only the accounts it moved, and a
//     lock also ends the accounts' open connections.
//   - app.suspend / app.resume: stop and disable an app's unit, saying
//     whether it was running; enable and start it again.
//   - cron.stop_runs: turn off an account's cron timers and stop the runs still going.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

type dbAccountsLockParams struct {
	Engine   string   `json:"engine"` // mariadb | postgres
	Accounts []string `json:"accounts"`
	Lock     bool     `json:"lock"`
}

// dbAccountsLockResponse names the accounts this call moved: unlocked ones it
// locked, or locked ones it unlocked. An account already in the asked state,
// or missing, is not named.
type dbAccountsLockResponse struct {
	Changed []string `json:"changed"`
}

// pgPresent reports whether PostgreSQL is installed. A var so tests can stub it.
var pgPresent = func() bool {
	_, err := exec.LookPath("psql")
	return err == nil
}

func dbAccountsLockHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p dbAccountsLockParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse params: %v", err)}
	}
	// Every name is checked before anything runs: the state query and the
	// KILLs only ever name these accounts, never the server's own.
	for _, a := range p.Accounts {
		if !dbUserNameRegex.MatchString(a) {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "invalid database account name"}
		}
		if err := reservedDBUserRefusal(a); err != nil {
			return nil, err
		}
	}
	resp := dbAccountsLockResponse{Changed: []string{}}
	if len(p.Accounts) == 0 {
		return resp, nil
	}
	var (
		changed []string
		err     error
	)
	switch p.Engine {
	case "mariadb":
		changed, err = mariadbSetAccountsLocked(ctx, p.Accounts, p.Lock)
	case "postgres":
		if !pgPresent() {
			return resp, nil
		}
		changed, err = pgSetRolesLogin(ctx, p.Accounts, !p.Lock)
	default:
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "engine must be mariadb or postgres"}
	}
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}
	if changed != nil {
		resp.Changed = changed
	}
	return resp, nil
}

// mariadbSetAccountsLocked locks (or unlocks) every host of each named
// account. A lock moves only the hosts that are unlocked and names the
// accounts it moved, then ends the accounts' open connections: ACCOUNT LOCK
// only refuses new ones. An unlock does not trust the lock state it reads:
// the panel only asks to unlock what a suspension locked, so every host of
// each named account is unlocked. The names passed dbUserNameRegex; the hosts
// come from mysql.global_priv; both reach the SQL as escaped literals.
func mariadbSetAccountsLocked(ctx context.Context, accounts []string, lock bool) ([]string, error) {
	lits := make([]string, 0, len(accounts))
	for _, a := range accounts {
		l, err := EscapeMariaDBLiteral(a)
		if err != nil {
			return nil, err
		}
		lits = append(lits, l)
	}
	// MariaDB keeps the flag as a JSON true in Priv; read it both ways, so
	// neither JSON_VALUE's rendering of a boolean nor the JSON's spacing can
	// make a locked account look unlocked.
	query := "SELECT User, Host, IF(Priv LIKE '%\"account_locked\":true%' OR JSON_VALUE(Priv, '$.account_locked') IN ('true', '1'), 1, 0) FROM mysql.global_priv WHERE User IN (" + strings.Join(lits, ",") + ")"
	out, err := sqlOnStdin(ctx, query, "mysql", "-N", "-B").Output()
	if err != nil {
		return nil, fmt.Errorf("read account lock state: %v", err)
	}
	clause := "ACCOUNT UNLOCK"
	if lock {
		clause = "ACCOUNT LOCK"
	}
	var alters []string
	moved := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 {
			continue
		}
		user, host, locked := f[0], f[1], f[2] == "1"
		if lock && locked {
			continue // already locked: not this lock's to record
		}
		ul, err := EscapeMariaDBLiteral(user)
		if err != nil {
			return nil, err
		}
		hl, err := EscapeMariaDBLiteral(host)
		if err != nil {
			return nil, err
		}
		alters = append(alters, fmt.Sprintf("ALTER USER IF EXISTS %s@%s %s;", ul, hl, clause))
		moved[user] = true
	}
	if len(alters) > 0 {
		if out, err := sqlOnStdin(ctx, strings.Join(alters, "\n"), "mysql").CombinedOutput(); err != nil {
			return nil, fmt.Errorf("%s: %v: %s", strings.ToLower(clause), err, lastLines(strings.TrimSpace(string(out)), 5))
		}
	}
	if lock {
		// Every listed account, not only the ones moved now: a connection
		// opened before an earlier lock is still open. Best effort, after
		// the locks are in: a KILL that races a closing connection must not
		// lose the record of what was locked.
		kills := make([]string, 0, len(lits))
		for _, l := range lits {
			kills = append(kills, "KILL CONNECTION USER "+l+";")
		}
		_ = sqlOnStdin(ctx, strings.Join(kills, "\n"), "mysql", "--force").Run()
	}
	return sortedKeys(moved), nil
}

// pgSetRolesLogin gives each named role LOGIN, or takes it away and ends the
// role's sessions. The role names pass pgValidIdent and reach psql as
// variables (pgRunScript), so no SQL is built from them. A superuser is never
// touched. The script echoes the name of each role it changed.
func pgSetRolesLogin(ctx context.Context, roles []string, login bool) ([]string, error) {
	var b strings.Builder
	for i, r := range roles {
		if !pgValidIdent(r) {
			return nil, fmt.Errorf("invalid role name")
		}
		fmt.Fprintf(&b, "\\set r%d '%s'\n", i, r)
	}
	for i := range roles {
		v := "r" + strconv.Itoa(i)
		if login {
			fmt.Fprintf(&b, "SELECT count(*) > 0 AS n FROM pg_roles WHERE rolname = :'%[1]s' AND NOT rolcanlogin AND NOT rolsuper \\gset\n"+
				"\\if :n\nALTER ROLE :\"%[1]s\" LOGIN;\n\\echo JABALI_CHANGED :%[1]s\n\\endif\n", v)
			continue
		}
		fmt.Fprintf(&b, "SELECT count(*) > 0 AS n FROM pg_roles WHERE rolname = :'%[1]s' AND rolcanlogin AND NOT rolsuper \\gset\n"+
			"\\if :n\nALTER ROLE :\"%[1]s\" NOLOGIN;\n\\echo JABALI_CHANGED :%[1]s\n\\endif\n"+
			"SELECT count(pg_terminate_backend(pid)) AS killed FROM pg_stat_activity WHERE usename = :'%[1]s' \\gset\n", v)
	}
	out, err := pgRunScript(ctx, "", b.String())
	if err != nil {
		return nil, err
	}
	var changed []string
	for _, line := range strings.Split(out, "\n") {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "JABALI_CHANGED "); ok {
			changed = append(changed, name)
		}
	}
	sort.Strings(changed)
	return changed, nil
}

// appUnitExists reports whether an app's unit file is installed. A var so
// tests can stub it.
var appUnitExists = func(unit string) bool { return fileExists(filepath.Join(pythonAppUnitDir, unit)) }

type appHoldParams struct {
	AppID string `json:"app_id"`
}

type appSuspendResponse struct {
	WasActive bool `json:"was_active"`
}

type appResumeResponse struct {
	Started bool `json:"started"`
}

func parseAppHoldParams(params json.RawMessage) (appHoldParams, error) {
	var p appHoldParams
	if err := json.Unmarshal(params, &p); err != nil {
		return p, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse params: %v", err)}
	}
	if !appIDRe.MatchString(p.AppID) {
		return p, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "invalid app_id"}
	}
	return p, nil
}

// appSuspendHandler stops an app and its builds and disables its unit, so a
// reboot does not start it either. was_active says whether it was running.
func appSuspendHandler(ctx context.Context, params json.RawMessage) (any, error) {
	p, err := parseAppHoldParams(params)
	if err != nil {
		return nil, err
	}
	unit := pythonAppUnitName(p.AppID)
	stopAppBuildScopes(p.AppID)
	resp := appSuspendResponse{WasActive: execCommandContext(ctx, "systemctl", "is-active", "--quiet", unit).Run() == nil}
	if !appUnitExists(unit) {
		return resp, nil
	}
	if out, err := execCommandContext(ctx, "systemctl", "disable", "--now", "--quiet", unit).CombinedOutput(); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("disable %s: %v: %s", unit, err, strings.TrimSpace(string(out)))}
	}
	return resp, nil
}

// appResumeHandler enables and starts an app's unit again. An app whose unit
// is gone needs nothing here: the reconciler writes and starts it.
func appResumeHandler(ctx context.Context, params json.RawMessage) (any, error) {
	p, err := parseAppHoldParams(params)
	if err != nil {
		return nil, err
	}
	unit := pythonAppUnitName(p.AppID)
	if !appUnitExists(unit) {
		return appResumeResponse{}, nil
	}
	if out, err := execCommandContext(ctx, "systemctl", "enable", "--now", "--quiet", unit).CombinedOutput(); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("start %s: %v: %s", unit, err, strings.TrimSpace(string(out)))}
	}
	return appResumeResponse{Started: true}, nil
}

type cronStopRunsParams struct {
	Username string `json:"username"`
}

// cronStopRunsHandler disables each timer then stops the service for an
// account's cron units. It lists /etc/systemd/system/jabali-cron-*.service
// files, parses each root-written file's User= line, and for every unit
// whose User= matches the account disables its timer (so a timer is never
// running while the panel removes it) and stops its service.
func cronStopRunsHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p cronStopRunsParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse params: %v", err)}
	}
	if !usernameRe.MatchString(p.Username) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "invalid username"}
	}
	entries, err := os.ReadDir(rootCronUnitDir)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]any{"stopped": false}, nil
		}
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: "read cron unit dir: " + err.Error()}
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "jabali-cron-") || !strings.HasSuffix(name, ".service") {
			continue
		}
		owner, exists, ownerErr := tenantCronUnitOwner(strings.TrimSuffix(strings.TrimPrefix(name, "jabali-cron-"), ".service"))
		if ownerErr != nil || !exists {
			continue
		}
		if owner == p.Username {
			_ = execCommandContext(ctx, "systemctl", "disable", "--now", strings.TrimSuffix(name, ".service")+".timer").Run()
			_ = execCommandContext(ctx, "systemctl", "stop", name).Run()
		}
	}
	return map[string]any{"stopped": true}, nil
}

type cronHoldRootParams struct {
	JobIDs []string `json:"job_ids"`
	Hold   bool     `json:"hold"`
}

// rootCronTimerExists reports whether a job has a system timer under
// /etc/systemd/system. A var so tests can stub it.
var rootCronTimerExists = func(jobID string) bool {
	return fileExists(filepath.Join("/etc/systemd/system", "jabali-cron-"+jobID+".timer"))
}

// rootCronHeldDir records the root timers a hold turned off, one empty file
// per job id. A release turns on only those, so a timer that was already off
// (an admin turned it off by hand) stays off. A var so tests can move it.
var rootCronHeldDir = "/var/lib/jabali/suspend-held-cron"

// rootCronTimerOn reports whether a system timer is enabled or running. A
// var so tests can stub it.
var rootCronTimerOn = func(ctx context.Context, timer string) bool {
	return execCommandContext(ctx, "systemctl", "is-enabled", "--quiet", timer).Run() == nil ||
		execCommandContext(ctx, "systemctl", "is-active", "--quiet", timer).Run() == nil
}

// cronHoldRootHandler stops and disables (hold) or enables and starts
// (release) the system timers of jobs that run as root. A root unit has no
// User= line, so cron.remove and cron.stop_runs (which match on User=) do
// not reach it. The unit files stay.
// A hold records each timer it turns off before turning it off, and a
// release turns on only recorded timers, so the job comes back exactly as it
// was. A job with no system timer is skipped.
func cronHoldRootHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p cronHoldRootParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse params: %v", err)}
	}
	for _, id := range p.JobIDs {
		if !ulidRE.MatchString(id) {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "job_id must be a 26-char ULID"}
		}
	}
	changed := []string{}
	for _, id := range p.JobIDs {
		record := filepath.Join(rootCronHeldDir, id)
		if !rootCronTimerExists(id) {
			if !p.Hold {
				_ = os.Remove(record)
			}
			continue
		}
		timer, service := "jabali-cron-"+id+".timer", "jabali-cron-"+id+".service"
		if p.Hold {
			if rootCronTimerOn(ctx, timer) {
				// Record first: a timer is never off without its record.
				if err := os.MkdirAll(rootCronHeldDir, 0o700); err != nil {
					return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("record %s: %v", timer, err)}
				}
				if err := os.WriteFile(record, nil, 0o600); err != nil {
					return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("record %s: %v", timer, err)}
				}
				if err := execCommandContext(ctx, "systemctl", "disable", "--now", "--quiet", timer).Run(); err != nil {
					return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("%s: %v", timer, err)}
				}
				changed = append(changed, id)
			}
			_ = execCommandContext(ctx, "systemctl", "stop", service).Run()
			continue
		}
		if !fileExists(record) {
			continue // the hold didn't turn it off
		}
		if err := execCommandContext(ctx, "systemctl", "enable", "--now", "--quiet", timer).Run(); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("%s: %v", timer, err)}
		}
		_ = os.Remove(record)
		changed = append(changed, id)
	}
	return map[string]any{"changed": changed}, nil
}

func init() {
	Default.Register("cron.hold_root", cronHoldRootHandler)
	Default.Register("db.accounts.lock", dbAccountsLockHandler)
	Default.Register("app.suspend", appSuspendHandler)
	Default.Register("app.resume", appResumeHandler)
	Default.Register("cron.stop_runs", cronStopRunsHandler)
}
