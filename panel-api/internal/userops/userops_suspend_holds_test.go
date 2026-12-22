package userops

// A suspension stops what the login lock does not reach: the account's cron
// timers and runs, its apps, and its database accounts (suspendops). Lifting
// it starts and unlocks what the suspension recorded.

import (
	"context"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/suspendops"
)

type holdCronJobs struct{}

func (holdCronJobs) ListByUserID(context.Context, string) ([]*models.CronJob, error) {
	return []*models.CronJob{{ID: "job1", UserID: "u1", Enabled: true}}, nil
}

type holdApps struct{ stopped bool }

func (f *holdApps) ListByUser(context.Context, string) ([]*models.PythonApp, error) {
	return []*models.PythonApp{{ID: "app1", UserID: "u1", SuspendStopped: f.stopped}}, nil
}
func (*holdApps) UpdateStatus(context.Context, string, string, *string) error { return nil }
func (f *holdApps) SetSuspendStopped(_ context.Context, _ string, v bool) error {
	f.stopped = v
	return nil
}
func (*holdApps) ListSuspendStopped(context.Context) ([]*models.PythonApp, error) { return nil, nil }

type holdDBUsers struct{ locked bool }

func (f *holdDBUsers) ListByUserID(context.Context, string, repository.ListOptions) ([]models.DatabaseUser, int64, error) {
	return []models.DatabaseUser{{ID: "d1", UserID: "u1", Username: "alice_db", Engine: "mariadb", SuspendLocked: f.locked}}, 1, nil
}
func (*holdDBUsers) CountByEngineAndUsername(context.Context, string, string) (int64, error) {
	return 1, nil
}
func (f *holdDBUsers) SetSuspendLocked(_ context.Context, _ string, v bool) error {
	f.locked = v
	return nil
}
func (*holdDBUsers) ListSuspendLocked(context.Context) ([]models.DatabaseUser, error) {
	return nil, nil
}

func methods(ag *recordingAgent) []string {
	var out []string
	for _, c := range ag.calls {
		out = append(out, c.method)
	}
	return out
}

func hasMethod(ag *recordingAgent, method string) (map[string]any, bool) {
	for _, c := range ag.calls {
		if c.method == method {
			p, _ := c.params.(map[string]any)
			return p, true
		}
	}
	return nil, false
}

func TestSuspend_HoldsCronAppsAndDatabaseAccounts(t *testing.T) {
	ag := &recordingAgent{}
	d := Deps{Users: &fakeSuspendUsers{}, Domains: &fakeSuspendDomains{}, Agent: ag,
		Suspension: &suspendops.Deps{CronJobs: holdCronJobs{}, Apps: &holdApps{}, DBUsers: &holdDBUsers{}}}

	if _, err := Suspend(context.Background(), d, &models.User{ID: "u1", Username: strptr("alice")}, "abuse"); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"cron.remove", "cron.stop_runs", "app.suspend"} {
		if _, ok := hasMethod(ag, m); !ok {
			t.Errorf("Suspend did not send %s; sent %v", m, methods(ag))
		}
	}
	if p, ok := hasMethod(ag, "db.accounts.lock"); !ok || p["lock"] != true {
		t.Errorf("Suspend must lock the database accounts; sent %v (%v)", methods(ag), p)
	}
}

func TestUnsuspend_ReleasesWhatTheSuspensionRecorded(t *testing.T) {
	ag := &recordingAgent{}
	apps, dbs := &holdApps{stopped: true}, &holdDBUsers{locked: true}
	d := Deps{Users: &fakeSuspendUsers{}, Domains: &fakeSuspendDomains{}, Agent: ag,
		Suspension: &suspendops.Deps{CronJobs: holdCronJobs{}, Apps: apps, DBUsers: dbs,
			CronContained: func(context.Context, string) (bool, error) { return false, nil }}}

	if _, err := Unsuspend(context.Background(), d, &models.User{ID: "u1", Username: strptr("alice"), Suspended: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok := hasMethod(ag, "app.resume"); !ok || apps.stopped {
		t.Errorf("Unsuspend must start the app the suspension stopped; sent %v", methods(ag))
	}
	if p, ok := hasMethod(ag, "db.accounts.lock"); !ok || p["lock"] != false || dbs.locked {
		t.Errorf("Unsuspend must unlock the account the suspension locked; sent %v (%v)", methods(ag), p)
	}
}

// Without the suspension wiring the caller is told, not left believing the
// account's jobs, apps and databases stopped.
func TestSuspend_WarnsWhenHoldsAreNotWired(t *testing.T) {
	d := Deps{Users: &fakeSuspendUsers{}, Domains: &fakeSuspendDomains{}, Agent: &recordingAgent{}}
	res, err := Suspend(context.Background(), d, &models.User{ID: "u1", Username: strptr("alice")}, "abuse")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.OSWarning, "suspension_holds_not_wired") {
		t.Errorf("OSWarning = %q", res.OSWarning)
	}
}
