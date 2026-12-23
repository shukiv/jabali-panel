// Package suspendops holds and releases what an account's suspension stops
// on the host beyond its logins: its cron jobs, its Python/Node.js apps and
// its database accounts.
//
// userops.Suspend and Unsuspend call Hold and Release at once; the reconciler
// calls HoldApps and HoldDB for every suspended account on each pass, and
// ReleaseStale for what a lifted suspension left held, so a failed step is
// retried and a hold outlasts a reboot or a resource created later.
//
// What a hold changed is recorded on the rows (database_users.suspend_locked,
// python_apps.suspend_stopped), so a release undoes exactly that: an app the
// owner had stopped stays stopped, an account locked by anything else stays
// locked. Cron needs no record: a job's enabled flag is untouched, and the
// cron reconciler re-installs the enabled jobs once the owner is active.
package suspendops

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/dbshadow"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Agent is the slice of the agent client suspendops needs.
type Agent interface {
	Call(ctx context.Context, method string, params any) (json.RawMessage, error)
}

// CronJobs lists an owner's cron jobs.
type CronJobs interface {
	ListByUserID(ctx context.Context, userID string) ([]*models.CronJob, error)
}

// DBUsers is the slice of repository.DatabaseUserRepository suspendops needs.
type DBUsers interface {
	ListByUserID(ctx context.Context, userID string, opts repository.ListOptions) ([]models.DatabaseUser, int64, error)
	CountByEngineAndUsername(ctx context.Context, engine, username string) (int64, error)
	SetSuspendLocked(ctx context.Context, id string, locked bool) error
	ListSuspendLocked(ctx context.Context) ([]models.DatabaseUser, error)
}

// Apps is the slice of repository.PythonAppRepository suspendops needs.
type Apps interface {
	ListByUser(ctx context.Context, userID string) ([]*models.PythonApp, error)
	UpdateStatus(ctx context.Context, id, status string, lastError *string) error
	SetSuspendStopped(ctx context.Context, id string, stopped bool) error
	ListSuspendStopped(ctx context.Context) ([]*models.PythonApp, error)
}

// Users finds an owner, to tell whether it is still suspended.
type Users interface {
	FindByID(ctx context.Context, id string) (*models.User, error)
}

// Deps wires suspendops. A nil field skips its part with a warning.
type Deps struct {
	Agent    Agent
	CronJobs CronJobs
	DBUsers  DBUsers
	Apps     Apps
	Log      *slog.Logger
	// CronContained says whether a containment holds the owner's cron jobs,
	// which a lifted suspension must then leave held. Nil keeps the old root
	// jobs held on release (fail closed).
	CronContained func(ctx context.Context, userID string) (bool, error)
	// HoldWorkers stops the owner's background workers (workerops.HoldWorkers);
	// ReleaseWorkers applies them again, which starts none while a suspension
	// or a cron containment still holds the account
	// (workerops.ReleaseWorkers). A nil hook skips its step with a warning.
	HoldWorkers    func(ctx context.Context, userID, username string) []string
	ReleaseWorkers func(ctx context.Context, userID string) []string
}

func (d Deps) log() *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	return slog.Default()
}

// Hold stops everything of the owner's that a suspension holds. It returns
// one warning per step that failed; nothing it does is all-or-nothing.
func Hold(ctx context.Context, d Deps, userID, username string) []string {
	var warns []string
	warns = append(warns, HoldCron(ctx, d, userID, username)...)
	warns = append(warns, HoldApps(ctx, d, userID)...)
	warns = append(warns, HoldDB(ctx, d, userID, username)...)
	if d.HoldWorkers == nil {
		return append(warns, "worker_hold_skipped: not wired")
	}
	return append(warns, d.HoldWorkers(ctx, userID, username)...)
}

// Release undoes what holds recorded on the owner's rows, unlocks the
// owner's phpMyAdmin and Adminer sign-in accounts, and starts the system
// timers of its enabled old root jobs. The user-manager cron timers come back
// through the cron reconciler.
func Release(ctx context.Context, d Deps, userID, username string) []string {
	if d.Agent == nil {
		return []string{"suspension_release_skipped: agent unavailable"}
	}
	var warns []string
	if d.DBUsers == nil {
		warns = append(warns, "db_unlock_skipped: not wired")
	} else if rows, _, err := d.DBUsers.ListByUserID(ctx, userID, repository.ListOptions{}); err != nil {
		warns = append(warns, "db_unlock_failed: "+err.Error())
	} else {
		warns = append(warns, unlockRows(ctx, d, flaggedRows(rows))...)
	}
	if d.Apps == nil {
		warns = append(warns, "app_start_skipped: not wired")
	} else if apps, err := d.Apps.ListByUser(ctx, userID); err != nil {
		warns = append(warns, "app_start_failed: "+err.Error())
	} else {
		warns = append(warns, startApps(ctx, d, flaggedApps(apps))...)
	}
	warns = append(warns, setShadowsLocked(ctx, d.Agent, username, false)...)
	warns = append(warns, releaseRootCronUnlessContained(ctx, d, userID)...)
	if d.ReleaseWorkers == nil {
		return append(warns, "worker_release_skipped: not wired")
	}
	return append(warns, d.ReleaseWorkers(ctx, userID)...)
}

// releaseRootCronUnlessContained starts the old root jobs again, unless a
// containment still holds the account's cron jobs.
func releaseRootCronUnlessContained(ctx context.Context, d Deps, userID string) []string {
	if d.CronJobs == nil {
		return nil
	}
	if d.CronContained == nil {
		return []string{"cron_root_release_skipped: containment not wired"}
	}
	if held, err := d.CronContained(ctx, userID); err != nil {
		return []string{"cron_root_release_skipped: containment unreadable"}
	} else if held {
		return nil
	}
	return ReleaseRootCron(ctx, d, userID)
}

// ReleaseRootCron starts the system timers of the owner's enabled old root
// jobs, which HoldRootCron stopped. Callers check first that no other hold
// (a suspension, a cron containment) still applies.
func ReleaseRootCron(ctx context.Context, d Deps, userID string) []string {
	if d.CronJobs == nil || d.Agent == nil {
		return nil
	}
	jobs, err := d.CronJobs.ListByUserID(ctx, userID)
	if err != nil {
		return []string{"cron_release_failed: " + err.Error()}
	}
	ids := rootJobIDs(jobs, true)
	if len(ids) == 0 {
		return nil
	}
	if _, err := d.Agent.Call(ctx, "cron.hold_root", map[string]any{"job_ids": ids, "hold": false}); err != nil {
		return []string{"cron_root_release_failed: " + err.Error()}
	}
	return nil
}

// HoldCron takes every one of the owner's cron timers off the host and stops
// the runs still going. The rows keep their enabled flag.
func HoldCron(ctx context.Context, d Deps, userID, username string) []string {
	if d.Agent == nil || d.CronJobs == nil {
		return []string{"cron_hold_skipped: not wired"}
	}
	jobs, err := d.CronJobs.ListByUserID(ctx, userID)
	if err != nil {
		return []string{"cron_hold_failed: " + err.Error()}
	}
	var warns []string
	if _, err := d.Agent.Call(ctx, "cron.stop_runs", map[string]any{"username": username}); err != nil {
		warns = append(warns, "cron_stop_runs_failed: "+err.Error())
	}
	for _, job := range jobs {
		if _, err := d.Agent.Call(ctx, "cron.remove", map[string]any{
			"user_id": userID, "username": username, "job_id": job.ID, "run_as_root": false,
		}); err != nil {
			warns = append(warns, fmt.Sprintf("cron_remove_failed(%s): %v", job.ID, err))
		}
	}
	warns = append(warns, HoldRootCron(ctx, d, jobs)...)
	return warns
}

// HoldRootCron stops and disables the system timers of the owner's old root
// jobs: a tenant job made before root jobs became admin-only can still run
// as root from a system unit, which the user-manager steps don't reach. The
// unit files stay, so Release starts them again.
func HoldRootCron(ctx context.Context, d Deps, jobs []*models.CronJob) []string {
	ids := rootJobIDs(jobs, false)
	if len(ids) == 0 || d.Agent == nil {
		return nil
	}
	if _, err := d.Agent.Call(ctx, "cron.hold_root", map[string]any{"job_ids": ids, "hold": true}); err != nil {
		return []string{"cron_root_hold_failed: " + err.Error()}
	}
	return nil
}

// rootJobIDs lists the jobs that run as root; enabledOnly keeps only the
// enabled ones (what a release starts again).
func rootJobIDs(jobs []*models.CronJob, enabledOnly bool) []string {
	var ids []string
	for _, j := range jobs {
		if j.RunAsRoot && (j.Enabled || !enabledOnly) {
			ids = append(ids, j.ID)
		}
	}
	return ids
}

// HoldApps stops and disables each of the owner's apps, and records the ones
// that were running.
func HoldApps(ctx context.Context, d Deps, userID string) []string {
	if d.Agent == nil || d.Apps == nil {
		return []string{"app_hold_skipped: not wired"}
	}
	apps, err := d.Apps.ListByUser(ctx, userID)
	if err != nil {
		return []string{"app_hold_failed: " + err.Error()}
	}
	var warns []string
	for _, app := range apps {
		raw, err := d.Agent.Call(ctx, "app.suspend", map[string]any{"app_id": app.ID})
		if err != nil {
			warns = append(warns, fmt.Sprintf("app_stop_failed(%s): %v", app.ID, err))
			continue
		}
		var res struct {
			WasActive bool `json:"was_active"`
		}
		_ = json.Unmarshal(raw, &res)
		// An app a containment stopped was running before it: record it too, so
		// a release of the containment alone leaves it stopped while suspended.
		if (res.WasActive || app.ContainStopped) && !app.SuspendStopped {
			if err := d.Apps.SetSuspendStopped(ctx, app.ID, true); err != nil {
				warns = append(warns, fmt.Sprintf("app_record_failed(%s): %v", app.ID, err))
			}
		}
		if app.Status != models.PythonAppStatusStopped {
			if err := d.Apps.UpdateStatus(ctx, app.ID, models.PythonAppStatusStopped, nil); err != nil {
				d.log().Warn("suspend: app status update failed", "app_id", app.ID, "err", err)
			}
		}
	}
	return warns
}

// HoldDB locks each of the owner's database accounts and ends their
// connections, and records the ones it locked. An account another panel user
// also points at is left alone: locking it would lock that user out too. The
// owner's phpMyAdmin and Adminer sign-in accounts are locked as well, so an
// open phpMyAdmin or Adminer session ends with the suspension.
func HoldDB(ctx context.Context, d Deps, userID, username string) []string {
	if d.Agent == nil || d.DBUsers == nil {
		return []string{"db_lock_skipped: not wired"}
	}
	rows, _, err := d.DBUsers.ListByUserID(ctx, userID, repository.ListOptions{})
	if err != nil {
		return []string{"db_lock_failed: " + err.Error()}
	}
	var warns []string
	byEngine := map[string][]models.DatabaseUser{}
	for _, row := range rows {
		if n, err := d.DBUsers.CountByEngineAndUsername(ctx, row.Engine, row.Username); err == nil && n > 1 {
			warns = append(warns, fmt.Sprintf("db_lock_skipped(%s): another account shares it", row.Username))
			continue
		}
		byEngine[engineOf(row)] = append(byEngine[engineOf(row)], row)
	}
	for _, engine := range sortedEngines(byEngine) {
		group := byEngine[engine]
		changed, err := setLocked(ctx, d.Agent, engine, group, true)
		if err != nil {
			warns = append(warns, fmt.Sprintf("db_lock_failed(%s): %v", engine, err))
			continue
		}
		for _, row := range group {
			if changed[row.Username] && !row.SuspendLocked {
				if err := d.DBUsers.SetSuspendLocked(ctx, row.ID, true); err != nil {
					warns = append(warns, fmt.Sprintf("db_record_failed(%s): %v", row.Username, err))
				}
			}
		}
	}
	return append(warns, setShadowsLocked(ctx, d.Agent, username, true)...)
}

// setShadowsLocked locks or unlocks the owner's sign-in accounts for
// phpMyAdmin (<user>_mysqladmin) and Adminer (<user>_pgadmin). Only the panel
// makes and uses them, so they need no record: a release unlocks them, and
// opening phpMyAdmin or Adminer (which re-sets their password) does too.
func setShadowsLocked(ctx context.Context, agent Agent, username string, lock bool) []string {
	var warns []string
	for _, s := range []struct {
		engine string
		name   func(string) (string, bool)
	}{{"mariadb", dbshadow.MysqladminUser}, {"postgres", dbshadow.PgadminUser}} {
		name, ok := s.name(username)
		if !ok {
			continue
		}
		if _, err := agent.Call(ctx, "db.accounts.lock", map[string]any{"engine": s.engine, "accounts": []string{name}, "lock": lock}); err != nil {
			warns = append(warns, fmt.Sprintf("db_signin_account_failed(%s): %v", name, err))
		}
	}
	return warns
}

// HoldDBIfSuspended locks the owner's database accounts when the owner is
// suspended, so an account created during a suspension starts locked. The
// doors that create accounts call it right after creating one; the
// reconciler covers the others on its next pass.
func HoldDBIfSuspended(ctx context.Context, d Deps, users Users, userID string) []string {
	if users == nil {
		return nil
	}
	u, err := users.FindByID(ctx, userID)
	if err != nil || u == nil || !u.Suspended || u.Username == nil {
		return nil
	}
	return HoldDB(ctx, d, userID, *u.Username)
}

// ReleaseStale releases what holds recorded for owners that are no longer
// suspended: an unsuspend whose release failed, or a held resource that moved
// to another owner. The reconciler calls it on every pass.
func ReleaseStale(ctx context.Context, d Deps, users Users) []string {
	if d.Agent == nil || users == nil {
		return nil
	}
	active := func(userID string) bool {
		u, err := users.FindByID(ctx, userID)
		return err == nil && u != nil && !u.Suspended
	}
	var warns []string
	if d.DBUsers != nil {
		rows, err := d.DBUsers.ListSuspendLocked(ctx)
		if err != nil {
			warns = append(warns, "db_unlock_failed: "+err.Error())
		}
		var free []models.DatabaseUser
		for _, row := range rows {
			if active(row.UserID) {
				free = append(free, row)
			}
		}
		warns = append(warns, unlockRows(ctx, d, free)...)
	}
	if d.Apps != nil {
		apps, err := d.Apps.ListSuspendStopped(ctx)
		if err != nil {
			warns = append(warns, "app_start_failed: "+err.Error())
		}
		var free []*models.PythonApp
		for _, app := range apps {
			if active(app.UserID) {
				free = append(free, app)
			}
		}
		warns = append(warns, startApps(ctx, d, free)...)
	}
	return warns
}

// unlockRows unlocks the accounts of rows and clears their record. A row is
// cleared once the agent answered for its engine, whether or not the account
// still needed unlocking (one that is gone, or unlocked by hand, needs
// nothing more).
func unlockRows(ctx context.Context, d Deps, rows []models.DatabaseUser) []string {
	if len(rows) == 0 {
		return nil
	}
	var warns []string
	byEngine := map[string][]models.DatabaseUser{}
	for _, row := range rows {
		byEngine[engineOf(row)] = append(byEngine[engineOf(row)], row)
	}
	for _, engine := range sortedEngines(byEngine) {
		group := byEngine[engine]
		if _, err := setLocked(ctx, d.Agent, engine, group, false); err != nil {
			warns = append(warns, fmt.Sprintf("db_unlock_failed(%s): %v", engine, err))
			continue
		}
		for _, row := range group {
			if err := d.DBUsers.SetSuspendLocked(ctx, row.ID, false); err != nil {
				warns = append(warns, fmt.Sprintf("db_record_failed(%s): %v", row.Username, err))
			}
		}
	}
	return warns
}

// startApps starts the apps a hold stopped and clears their record. An app
// an account containment also holds stays stopped: the containment now owns
// it and starts it when it is released.
func startApps(ctx context.Context, d Deps, apps []*models.PythonApp) []string {
	var warns []string
	for _, app := range apps {
		if app.ContainStopped {
			if err := d.Apps.SetSuspendStopped(ctx, app.ID, false); err != nil {
				warns = append(warns, fmt.Sprintf("app_record_failed(%s): %v", app.ID, err))
			}
			continue
		}
		if _, err := d.Agent.Call(ctx, "app.resume", map[string]any{"app_id": app.ID}); err != nil {
			warns = append(warns, fmt.Sprintf("app_start_failed(%s): %v", app.ID, err))
			continue
		}
		if err := d.Apps.SetSuspendStopped(ctx, app.ID, false); err != nil {
			warns = append(warns, fmt.Sprintf("app_record_failed(%s): %v", app.ID, err))
		}
	}
	return warns
}

// setLocked asks the agent to lock or unlock rows' accounts of one engine and
// returns the names it moved.
func setLocked(ctx context.Context, agent Agent, engine string, rows []models.DatabaseUser, lock bool) (map[string]bool, error) {
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.Username)
	}
	raw, err := agent.Call(ctx, "db.accounts.lock", map[string]any{"engine": engine, "accounts": names, "lock": lock})
	if err != nil {
		return nil, err
	}
	var res struct {
		Changed []string `json:"changed"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	changed := make(map[string]bool, len(res.Changed))
	for _, n := range res.Changed {
		changed[n] = true
	}
	return changed, nil
}

func engineOf(row models.DatabaseUser) string {
	if row.Engine == "postgres" {
		return "postgres"
	}
	return "mariadb"
}

func sortedEngines(m map[string][]models.DatabaseUser) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func flaggedRows(rows []models.DatabaseUser) []models.DatabaseUser {
	var out []models.DatabaseUser
	for _, row := range rows {
		if row.SuspendLocked {
			out = append(out, row)
		}
	}
	return out
}

func flaggedApps(apps []*models.PythonApp) []*models.PythonApp {
	var out []*models.PythonApp
	for _, app := range apps {
		if app.SuspendStopped {
			out = append(out, app)
		}
	}
	return out
}
