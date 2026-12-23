package suspendops

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// fakeAgent answers app.suspend with was_active from active, and
// db.accounts.lock with the accounts in moves.
type fakeAgent struct {
	calls  []string
	active map[string]bool
	moves  map[string]bool
}

func (a *fakeAgent) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	p, _ := params.(map[string]any)
	switch method {
	case "app.suspend", "app.resume":
		id := p["app_id"].(string)
		a.calls = append(a.calls, method+" "+id)
		return json.Marshal(map[string]any{"was_active": a.active[id]})
	case "db.accounts.lock":
		verb := "unlock"
		if p["lock"] == true {
			verb = "lock"
		}
		var changed []string
		for _, n := range p["accounts"].([]string) {
			a.calls = append(a.calls, verb+" "+p["engine"].(string)+" "+n)
			if a.moves[n] {
				changed = append(changed, n)
			}
		}
		return json.Marshal(map[string]any{"changed": changed})
	case "cron.remove":
		a.calls = append(a.calls, "cron.remove "+p["job_id"].(string))
	default:
		a.calls = append(a.calls, method)
	}
	return json.RawMessage(`{}`), nil
}

type fakeDBUsers struct {
	rows   []models.DatabaseUser
	shared map[string]bool
	flags  map[string]bool
}

func (f *fakeDBUsers) ListByUserID(_ context.Context, userID string, _ repository.ListOptions) ([]models.DatabaseUser, int64, error) {
	var out []models.DatabaseUser
	for _, r := range f.rows {
		if r.UserID == userID {
			r.SuspendLocked = f.flags[r.ID]
			out = append(out, r)
		}
	}
	return out, int64(len(out)), nil
}

func (f *fakeDBUsers) CountByEngineAndUsername(_ context.Context, _, username string) (int64, error) {
	if f.shared[username] {
		return 2, nil
	}
	return 1, nil
}

func (f *fakeDBUsers) SetSuspendLocked(_ context.Context, id string, v bool) error {
	f.flags[id] = v
	return nil
}

func (f *fakeDBUsers) ListSuspendLocked(context.Context) ([]models.DatabaseUser, error) {
	var out []models.DatabaseUser
	for _, r := range f.rows {
		if f.flags[r.ID] {
			r.SuspendLocked = true
			out = append(out, r)
		}
	}
	return out, nil
}

type fakeApps struct {
	apps    []*models.PythonApp
	flags   map[string]bool
	contain map[string]bool
}

func (f *fakeApps) ListByUser(_ context.Context, userID string) ([]*models.PythonApp, error) {
	var out []*models.PythonApp
	for _, a := range f.apps {
		if a.UserID == userID {
			c := *a
			c.SuspendStopped = f.flags[a.ID]
			c.ContainStopped = f.contain[a.ID]
			out = append(out, &c)
		}
	}
	return out, nil
}

func (f *fakeApps) UpdateStatus(context.Context, string, string, *string) error { return nil }

func (f *fakeApps) SetSuspendStopped(_ context.Context, id string, v bool) error {
	f.flags[id] = v
	return nil
}

func (f *fakeApps) ListSuspendStopped(context.Context) ([]*models.PythonApp, error) {
	var out []*models.PythonApp
	for _, a := range f.apps {
		if f.flags[a.ID] {
			c := *a
			c.SuspendStopped = true
			c.ContainStopped = f.contain[a.ID]
			out = append(out, &c)
		}
	}
	return out, nil
}

type fakeCron struct{ jobs []*models.CronJob }

func (f fakeCron) ListByUserID(_ context.Context, userID string) ([]*models.CronJob, error) {
	var out []*models.CronJob
	for _, j := range f.jobs {
		if j.UserID == userID {
			out = append(out, j)
		}
	}
	return out, nil
}

type fakeUsers map[string]*models.User

func (f fakeUsers) FindByID(_ context.Context, id string) (*models.User, error) {
	if u, ok := f[id]; ok {
		return u, nil
	}
	return nil, repository.ErrNotFound
}

func trueKeys(m map[string]bool) []string {
	var out []string
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// A hold records only what it changed: a running app it stopped, an unlocked
// account it locked. An app the owner had stopped and an account that was
// already locked stay unrecorded, so the release leaves them as they were.
// An account another panel user shares is never locked.
func TestHoldThenRelease_UndoesOnlyWhatTheHoldChanged(t *testing.T) {
	ag := &fakeAgent{
		active: map[string]bool{"app-run": true},
		moves:  map[string]bool{"bob_db": true, "bob_pg": true},
	}
	dbs := &fakeDBUsers{
		rows: []models.DatabaseUser{
			{ID: "d1", UserID: "u-bob", Username: "bob_db", Engine: "mariadb"},
			{ID: "d2", UserID: "u-bob", Username: "bob_old", Engine: "mariadb"}, // already locked by someone else
			{ID: "d3", UserID: "u-bob", Username: "bob_pg", Engine: "postgres"},
			{ID: "d4", UserID: "u-bob", Username: "bob_shared", Engine: "mariadb"},
		},
		shared: map[string]bool{"bob_shared": true},
		flags:  map[string]bool{},
	}
	apps := &fakeApps{
		apps: []*models.PythonApp{
			{ID: "app-run", UserID: "u-bob", Status: models.PythonAppStatusRunning},
			{ID: "app-off", UserID: "u-bob", Status: models.PythonAppStatusStopped},
		},
		flags: map[string]bool{},
	}
	d := Deps{Agent: ag, DBUsers: dbs, Apps: apps, CronJobs: fakeCron{jobs: []*models.CronJob{
		{ID: "job1", UserID: "u-bob", Enabled: true},
		{ID: "job2", UserID: "u-bob", Enabled: false},
		{ID: "job3", UserID: "u-bob", Enabled: true, RunAsRoot: true}, // an old root job
	}}, CronContained: func(context.Context, string) (bool, error) { return false, nil }}
	var workerCalls []string
	d.HoldWorkers = func(_ context.Context, id, name string) []string {
		workerCalls = append(workerCalls, "hold "+id+" "+name)
		return nil
	}
	d.ReleaseWorkers = func(_ context.Context, id string) []string {
		workerCalls = append(workerCalls, "release "+id)
		return nil
	}
	ctx := context.Background()

	warns := Hold(ctx, d, "u-bob", "bob")
	if len(warns) != 1 || warns[0] != "db_lock_skipped(bob_shared): another account shares it" {
		t.Errorf("warnings = %v", warns)
	}
	for _, want := range []string{"cron.stop_runs", "cron.remove job1", "cron.remove job2", "cron.hold_root", "app.suspend app-run", "app.suspend app-off", "lock mariadb bob_db", "lock mariadb bob_old", "lock postgres bob_pg", "lock mariadb bob_mysqladmin", "lock postgres bob_pgadmin"} {
		if !contains(ag.calls, want) {
			t.Errorf("hold did not send %q; sent %v", want, ag.calls)
		}
	}
	if contains(ag.calls, "lock mariadb bob_shared") {
		t.Error("a shared account must not be locked")
	}
	if got := trueKeys(apps.flags); !reflect.DeepEqual(got, []string{"app-run"}) {
		t.Errorf("recorded apps = %v, want only the one that was running", got)
	}
	if got := trueKeys(dbs.flags); !reflect.DeepEqual(got, []string{"d1", "d3"}) {
		t.Errorf("recorded accounts = %v, want only the ones the hold locked", got)
	}

	ag.calls = nil
	if warns := Release(ctx, d, "u-bob", "bob"); len(warns) != 0 {
		t.Errorf("release warnings = %v", warns)
	}
	if !reflect.DeepEqual(workerCalls, []string{"hold u-bob bob", "release u-bob"}) {
		t.Errorf("worker hooks = %v", workerCalls)
	}
	sort.Strings(ag.calls)
	want := []string{"app.resume app-run", "cron.hold_root", "unlock mariadb bob_db", "unlock mariadb bob_mysqladmin", "unlock postgres bob_pg", "unlock postgres bob_pgadmin"}
	if !reflect.DeepEqual(ag.calls, want) {
		t.Errorf("release sent %v, want %v", ag.calls, want)
	}
	if len(trueKeys(apps.flags)) != 0 || len(trueKeys(dbs.flags)) != 0 {
		t.Errorf("release must clear the records: apps %v, dbs %v", apps.flags, dbs.flags)
	}
}

// A later hold, with an account already recorded, keeps the record.
func TestHoldDB_KeepsAnEarlierRecord(t *testing.T) {
	ag := &fakeAgent{moves: map[string]bool{}}
	dbs := &fakeDBUsers{rows: []models.DatabaseUser{{ID: "d1", UserID: "u-bob", Username: "bob_db"}}, flags: map[string]bool{"d1": true}}
	HoldDB(context.Background(), Deps{Agent: ag, DBUsers: dbs}, "u-bob", "bob")
	if !dbs.flags["d1"] {
		t.Error("a hold that finds the account already locked must keep the suspension's record")
	}
}

// ReleaseStale releases only for owners that are no longer suspended.
func TestReleaseStale_OnlyActiveOwners(t *testing.T) {
	ag := &fakeAgent{}
	dbs := &fakeDBUsers{
		rows: []models.DatabaseUser{
			{ID: "d1", UserID: "u-active", Username: "act_db"},
			{ID: "d2", UserID: "u-susp", Username: "sus_db"},
		},
		flags: map[string]bool{"d1": true, "d2": true},
	}
	apps := &fakeApps{
		apps:  []*models.PythonApp{{ID: "a1", UserID: "u-active"}, {ID: "a2", UserID: "u-susp"}},
		flags: map[string]bool{"a1": true, "a2": true},
	}
	users := fakeUsers{"u-active": {ID: "u-active"}, "u-susp": {ID: "u-susp", Suspended: true}}
	ReleaseStale(context.Background(), Deps{Agent: ag, DBUsers: dbs, Apps: apps}, users)
	if got := trueKeys(dbs.flags); !reflect.DeepEqual(got, []string{"d2"}) {
		t.Errorf("accounts still recorded = %v, want only the suspended owner's", got)
	}
	if got := trueKeys(apps.flags); !reflect.DeepEqual(got, []string{"a2"}) {
		t.Errorf("apps still recorded = %v, want only the suspended owner's", got)
	}
	if contains(ag.calls, "unlock mariadb sus_db") || contains(ag.calls, "app.resume a2") {
		t.Errorf("a suspended owner's holds must stay: sent %v", ag.calls)
	}
}

// An account created for a suspended owner is locked at once; one created
// for an active owner is left alone.
func TestHoldDBIfSuspended(t *testing.T) {
	ag := &fakeAgent{moves: map[string]bool{"bob_new": true}}
	dbs := &fakeDBUsers{rows: []models.DatabaseUser{{ID: "d1", UserID: "u-bob", Username: "bob_new"}}, flags: map[string]bool{}}
	d := Deps{Agent: ag, DBUsers: dbs}
	bob := "bob"
	HoldDBIfSuspended(context.Background(), d, fakeUsers{"u-bob": {ID: "u-bob", Username: &bob}}, "u-bob")
	if len(ag.calls) != 0 {
		t.Fatalf("active owner: sent %v", ag.calls)
	}
	HoldDBIfSuspended(context.Background(), d, fakeUsers{"u-bob": {ID: "u-bob", Username: &bob, Suspended: true}}, "u-bob")
	if !contains(ag.calls, "lock mariadb bob_new") || !dbs.flags["d1"] {
		t.Errorf("suspended owner: sent %v, flags %v", ag.calls, dbs.flags)
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func TestSuspendStopsCronBeforeRemovingServiceFiles(t *testing.T) {
	ag := &fakeAgent{}
	job := &models.CronJob{ID: "job", UserID: "u", Enabled: true}
	d := Deps{Agent: ag, CronJobs: fakeCron{jobs: []*models.CronJob{job}}}
	if warns := HoldCron(context.Background(), d, "u", "alice"); len(warns) != 0 || !job.Enabled || !reflect.DeepEqual(ag.calls, []string{"cron.stop_runs", "cron.remove job"}) {
		t.Fatalf("hold calls %v, warnings %v, enabled %v", ag.calls, warns, job.Enabled)
	}
}

// A containment and a suspension never undo each other: an app both hold
// comes back only when neither does.
func TestStartApps_LayeringWithContainment(t *testing.T) {
	ag := &fakeAgent{}
	apps := &fakeApps{
		apps:    []*models.PythonApp{{ID: "a1", UserID: "u"}},
		flags:   map[string]bool{"a1": true},
		contain: map[string]bool{"a1": true},
	}
	d := Deps{Agent: ag, Apps: apps}

	// Unsuspend while contained: the app stays stopped, the containment owns it.
	Release(context.Background(), d, "u", "alice")
	if contains(ag.calls, "app.resume a1") {
		t.Fatalf("a contained app must not start on unsuspend: %v", ag.calls)
	}
	if apps.flags["a1"] || !apps.contain["a1"] {
		t.Fatalf("suspend_stopped must hand over to the containment: flags %v contain %v", apps.flags, apps.contain)
	}
}

// ReleaseStale is the reconciler's every-pass release: it must keep a
// contained app stopped as well.
func TestReleaseStale_KeepsContainedAppStopped(t *testing.T) {
	ag := &fakeAgent{}
	apps := &fakeApps{
		apps:    []*models.PythonApp{{ID: "a1", UserID: "u"}, {ID: "a2", UserID: "u"}},
		flags:   map[string]bool{"a1": true, "a2": true},
		contain: map[string]bool{"a1": true},
	}
	ReleaseStale(context.Background(), Deps{Agent: ag, Apps: apps}, fakeUsers{"u": {ID: "u"}})
	if contains(ag.calls, "app.resume a1") {
		t.Fatalf("contained app started by ReleaseStale: %v", ag.calls)
	}
	if !contains(ag.calls, "app.resume a2") {
		t.Fatalf("an app only the suspension held must start: %v", ag.calls)
	}
	if apps.flags["a1"] || apps.flags["a2"] {
		t.Fatalf("suspend_stopped must be cleared on both: %v", apps.flags)
	}
}

// An app a containment stopped is recorded by a suspension too, even though
// it is no longer active.
func TestHoldApps_RecordsContainStoppedApp(t *testing.T) {
	ag := &fakeAgent{}
	apps := &fakeApps{
		apps:    []*models.PythonApp{{ID: "a1", UserID: "u", Status: models.PythonAppStatusStopped}},
		flags:   map[string]bool{},
		contain: map[string]bool{"a1": true},
	}
	HoldApps(context.Background(), Deps{Agent: ag, Apps: apps}, "u")
	if !apps.flags["a1"] {
		t.Fatalf("suspension must record a contain-stopped app: %v", apps.flags)
	}
}

func rootCronDeps(ag *fakeAgent, contained func(context.Context, string) (bool, error)) Deps {
	return Deps{Agent: ag, CronContained: contained, CronJobs: fakeCron{jobs: []*models.CronJob{
		{ID: "root1", UserID: "u", Enabled: true, RunAsRoot: true},
	}}}
}

func TestRelease_LeavesRootCronHeldWhileCronContained(t *testing.T) {
	ag := &fakeAgent{}
	d := rootCronDeps(ag, func(context.Context, string) (bool, error) { return true, nil })
	warns := Release(context.Background(), d, "u", "alice")
	if contains(ag.calls, "cron.hold_root") {
		t.Errorf("release started root cron while contained: %v", ag.calls)
	}
	for _, w := range warns {
		if strings.HasPrefix(w, "cron_") {
			t.Errorf("contained is no failure, got warning %q", w)
		}
	}
}

func TestRelease_StartsRootCronWhenNotContained(t *testing.T) {
	ag := &fakeAgent{}
	d := rootCronDeps(ag, func(context.Context, string) (bool, error) { return false, nil })
	Release(context.Background(), d, "u", "alice")
	if !contains(ag.calls, "cron.hold_root") {
		t.Errorf("release did not start root cron: %v", ag.calls)
	}
}

func TestRelease_FailsClosedWhenContainmentUnknown(t *testing.T) {
	for name, fn := range map[string]func(context.Context, string) (bool, error){
		"not wired":  nil,
		"read error": func(context.Context, string) (bool, error) { return true, errors.New("db down") },
	} {
		ag := &fakeAgent{}
		warns := Release(context.Background(), rootCronDeps(ag, fn), "u", "alice")
		if contains(ag.calls, "cron.hold_root") {
			t.Errorf("%s: root cron started: %v", name, ag.calls)
		}
		var skipped int
		for _, w := range warns {
			if strings.HasPrefix(w, "cron_root_release_skipped: containment") {
				skipped++
			}
		}
		if skipped != 1 {
			t.Errorf("%s: warnings = %v", name, warns)
		}
	}
}

func TestReleaseRootCron_StartsEnabledRootJobsOnly(t *testing.T) {
	ag := &fakeAgent{}
	d := Deps{Agent: ag, CronJobs: fakeCron{jobs: []*models.CronJob{
		{ID: "a", UserID: "u", Enabled: true, RunAsRoot: true},
		{ID: "b", UserID: "u", Enabled: false, RunAsRoot: true},
		{ID: "c", UserID: "u", Enabled: true},
	}}}
	if warns := ReleaseRootCron(context.Background(), d, "u"); len(warns) != 0 || !reflect.DeepEqual(ag.calls, []string{"cron.hold_root"}) {
		t.Errorf("calls %v, warnings %v", ag.calls, warns)
	}
}

// A hold or release with no worker hook says so, and its warnings from the
// hook come through.
func TestHoldAndRelease_WorkerHookWarnings(t *testing.T) {
	d := Deps{Agent: &fakeAgent{}}
	ctx := context.Background()
	if warns := Hold(ctx, d, "u", "alice"); !contains(warns, "worker_hold_skipped: not wired") {
		t.Errorf("hold warnings = %v", warns)
	}
	if warns := Release(ctx, d, "u", "alice"); !contains(warns, "worker_release_skipped: not wired") {
		t.Errorf("release warnings = %v", warns)
	}
	d.HoldWorkers = func(context.Context, string, string) []string { return []string{"worker_hold_failed(x): down"} }
	d.ReleaseWorkers = func(context.Context, string) []string { return []string{"worker_release_failed(x): down"} }
	if warns := Hold(ctx, d, "u", "alice"); !contains(warns, "worker_hold_failed(x): down") {
		t.Errorf("hold warnings = %v", warns)
	}
	if warns := Release(ctx, d, "u", "alice"); !contains(warns, "worker_release_failed(x): down") {
		t.Errorf("release warnings = %v", warns)
	}
}
