package reconciler

// A suspended account's cron jobs, apps and database accounts stay held for
// as long as the suspension lasts: the reconciler never installs its timers
// or applies its apps, and its suspension pass keeps the apps stopped and the
// database accounts locked. It also releases what a lifted suspension left
// held.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func TestReconcileCron_SuspendedOwnerGetsNoTimers(t *testing.T) {
	alice := cronSweepUser("u-alice", "alice", false)
	alice.Suspended = true
	on := &models.CronJob{ID: "01JR00TJ0B0000000000SUSP01", UserID: "u-alice", Enabled: true, Command: "php /home/alice/public_html/cron.php"}
	off := &models.CronJob{ID: "01JR00TJ0B0000000000SUSP02", UserID: "u-alice", Enabled: false, Command: "php /home/alice/public_html/cron.php"}
	// A job made before root jobs became admin-only: a system unit runs it.
	root := &models.CronJob{ID: "01JR00TJ0B0000000000SUSP03", UserID: "u-alice", Enabled: true, RunAsRoot: true, Command: "php /home/alice/public_html/cron.php"}
	jobs := []*models.CronJob{on, off, root}
	ag := &cronParamsAgent{}
	r := newCronSweepReconciler(nil, &fakeCronRepo{listed: jobs, byID: map[string]*models.CronJob{on.ID: on, off.ID: off, root.ID: root}}, alice)
	r.agent = ag

	r.reconcileCronJobs(context.Background())

	for _, j := range jobs {
		if p, ok := ag.call("cron.apply", j.ID); ok {
			t.Errorf("job %s of a suspended account was applied: %v", j.ID, p)
		}
		if _, ok := ag.call("cron.remove", j.ID); !ok {
			t.Errorf("job %s: its timer must come off while the account is suspended", j.ID)
		}
	}
	if !on.Enabled || off.Enabled {
		t.Error("the rows keep their enabled flag, so unsuspend restores them as they were")
	}
	if p, ok := ag.call("cron.hold_root", ""); !ok || p["hold"] != true {
		t.Errorf("the old root job's system timer must be held too: %v (sent=%v)", p, ok)
	}
}

// appApplyAgent records every method the reconciler sends.
type appApplyAgent struct {
	mu      sync.Mutex
	methods []string
}

func (a *appApplyAgent) Call(_ context.Context, method string, _ interface{}) (json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.methods = append(a.methods, method)
	return json.RawMessage(`{"active":true}`), nil
}

func TestReconcileOnePythonApp_SuspendedOwnerIsNotApplied(t *testing.T) {
	uname := "tenant"
	port := 8123
	for _, runtime := range []string{"python", "node"} {
		ag := &appApplyAgent{}
		r := &Reconciler{
			agent:      ag,
			pythonApps: &statusCaptureRepo{},
			users:      notActiveUsers{u: &models.User{ID: "01USER", Username: &uname, Suspended: true}},
			log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		app := &models.PythonApp{
			ID: "01APP", UserID: "01USER", AppRoot: "/home/tenant/app", Runtime: runtime,
			PythonVersion: "3.12", AppType: "wsgi", Entrypoint: "wsgi:app",
			Status: models.PythonAppStatusRunning, LoopbackPort: &port,
		}
		r.reconcileOnePythonApp(context.Background(), app)
		if len(ag.methods) != 0 {
			t.Errorf("%s app of a suspended owner: sent %v, want nothing (an apply enables and may start the unit)", runtime, ag.methods)
		}
	}
}

// holdUsers lists and finds users for the suspension pass.
type holdUsers struct {
	repository.UserRepository
	byID map[string]*models.User
}

func (f holdUsers) FindByID(_ context.Context, id string) (*models.User, error) {
	if u, ok := f.byID[id]; ok {
		return u, nil
	}
	return nil, repository.ErrNotFound
}

func (f holdUsers) List(_ context.Context, opts repository.ListOptions) ([]models.User, int64, error) {
	var out []models.User
	for _, u := range f.byID {
		if opts.Suspended == nil || u.Suspended == *opts.Suspended {
			out = append(out, *u)
		}
	}
	return out, int64(len(out)), nil
}

type holdApps struct {
	repository.PythonAppRepository
	byUser  map[string][]*models.PythonApp
	stopped map[string]bool
}

func (f *holdApps) ListByUser(_ context.Context, userID string) ([]*models.PythonApp, error) {
	return f.byUser[userID], nil
}

func (f *holdApps) UpdateStatus(context.Context, string, string, *string) error { return nil }

func (f *holdApps) SetSuspendStopped(_ context.Context, id string, v bool) error {
	f.stopped[id] = v
	return nil
}

func (f *holdApps) ListSuspendStopped(context.Context) ([]*models.PythonApp, error) {
	var out []*models.PythonApp
	for _, apps := range f.byUser {
		for _, a := range apps {
			if f.stopped[a.ID] {
				out = append(out, a)
			}
		}
	}
	return out, nil
}

type holdDBUsers struct {
	repository.DatabaseUserRepository
	byUser map[string][]models.DatabaseUser
	locked map[string]bool
}

func (f *holdDBUsers) ListByUserID(_ context.Context, userID string, _ repository.ListOptions) ([]models.DatabaseUser, int64, error) {
	rows := f.byUser[userID]
	return rows, int64(len(rows)), nil
}

func (f *holdDBUsers) CountByEngineAndUsername(context.Context, string, string) (int64, error) {
	return 1, nil
}

func (f *holdDBUsers) SetSuspendLocked(_ context.Context, id string, v bool) error {
	f.locked[id] = v
	return nil
}

func (f *holdDBUsers) ListSuspendLocked(context.Context) ([]models.DatabaseUser, error) {
	var out []models.DatabaseUser
	for _, rows := range f.byUser {
		for _, row := range rows {
			if f.locked[row.ID] {
				out = append(out, row)
			}
		}
	}
	return out, nil
}

// holdAgent answers the suspension methods: every app was running, every
// lock or unlock moved every account it was given.
type holdAgent struct {
	mu    sync.Mutex
	calls []string
}

func (a *holdAgent) Call(_ context.Context, method string, params interface{}) (json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, _ := params.(map[string]any)
	switch method {
	case "app.suspend", "app.resume":
		a.calls = append(a.calls, method+" "+p["app_id"].(string))
		return json.RawMessage(`{"was_active":true}`), nil
	case "db.accounts.lock":
		names, _ := p["accounts"].([]string)
		verb := "unlock"
		if p["lock"] == true {
			verb = "lock"
		}
		for _, n := range names {
			a.calls = append(a.calls, verb+" "+n)
		}
		b, _ := json.Marshal(map[string]any{"changed": names})
		return b, nil
	}
	a.calls = append(a.calls, method)
	return json.RawMessage(`{}`), nil
}

func (a *holdAgent) sent(call string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.calls {
		if c == call {
			return true
		}
	}
	return false
}

func TestReconcileSuspensionHolds_HoldsSuspendedAndReleasesLifted(t *testing.T) {
	bob, carol := "bob", "carol"
	users := holdUsers{byID: map[string]*models.User{
		"u-bob":   {ID: "u-bob", Username: &bob, Suspended: true},
		"u-carol": {ID: "u-carol", Username: &carol}, // suspension lifted, release failed earlier
	}}
	apps := &holdApps{
		byUser: map[string][]*models.PythonApp{
			"u-bob":   {{ID: "app-bob", UserID: "u-bob", Status: models.PythonAppStatusRunning}},
			"u-carol": {{ID: "app-carol", UserID: "u-carol", SuspendStopped: true}},
		},
		stopped: map[string]bool{"app-carol": true},
	}
	dbs := &holdDBUsers{
		byUser: map[string][]models.DatabaseUser{
			"u-bob":   {{ID: "du-bob", UserID: "u-bob", Username: "bob_db", Engine: "mariadb"}},
			"u-carol": {{ID: "du-carol", UserID: "u-carol", Username: "carol_db", Engine: "mariadb", SuspendLocked: true}},
		},
		locked: map[string]bool{"du-carol": true},
	}
	ag := &holdAgent{}
	r := &Reconciler{agent: ag, users: users, pythonApps: apps, dbUsers: dbs, log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	r.reconcileSuspensionHolds(context.Background())

	if !ag.sent("app.suspend app-bob") || !ag.sent("lock bob_db") {
		t.Errorf("the suspended account's app and database account must be held; sent %v", ag.calls)
	}
	if !apps.stopped["app-bob"] || !dbs.locked["du-bob"] {
		t.Errorf("what the hold changed must be recorded: apps %v, dbs %v", apps.stopped, dbs.locked)
	}
	if !ag.sent("app.resume app-carol") || !ag.sent("unlock carol_db") {
		t.Errorf("an active account's held app and database account must be released; sent %v", ag.calls)
	}
	if apps.stopped["app-carol"] || dbs.locked["du-carol"] {
		t.Errorf("a release clears the record: apps %v, dbs %v", apps.stopped, dbs.locked)
	}
	if ag.sent("app.suspend app-carol") || ag.sent("lock carol_db") {
		t.Errorf("an active account is never held; sent %v", ag.calls)
	}
}
