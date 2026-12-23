package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/backupmetadata"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type restoreCronJobs struct {
	repository.CronJobRepository
}

func (restoreCronJobs) ListByUserID(context.Context, string) ([]*models.CronJob, error) {
	return []*models.CronJob{{ID: "j1", UserID: "u1", Enabled: true, Name: "n", Command: "php /home/a/x.php", Schedule: "* * * * *"}}, nil
}

type restoreOwner struct {
	repository.UserRepository
	u   *models.User
	err error
}

func (r restoreOwner) FindByID(context.Context, string) (*models.User, error) { return r.u, r.err }

type restoreCronAgentFake struct{ applied int }

func (a *restoreCronAgentFake) Call(_ context.Context, method string, _ any) (json.RawMessage, error) {
	if method == "cron.apply" {
		a.applied++
	}
	return json.RawMessage(`{}`), nil
}

// A restore must not install timers for an account that is suspended or
// whose cron a containment holds, nor when either state can't be read.
func TestProvisionRestoredCronTimers_NeverInstallsOnHoldOrDoubt(t *testing.T) {
	saved := restoreCronAgent
	t.Cleanup(func() { restoreCronAgent = saved })
	active := &models.User{ID: "u1"}
	for _, tc := range []struct {
		name    string
		users   repository.UserRepository
		cont    repository.AccountContainmentRepository
		applies int
		wantErr error
	}{
		{"contained(cron)", restoreOwner{u: active}, cliContainmentStub{row: &models.AccountContainment{UserID: "u1", Cron: true}}, 0, errRestoreCronHeld},
		{"suspended", restoreOwner{u: &models.User{ID: "u1", Suspended: true}}, cliContainmentStub{}, 0, errRestoreCronHeld},
		{"containment unreadable", restoreOwner{u: active}, cliContainmentStub{err: errors.New("db down")}, 0, errRestoreCronStateUnreadable},
		{"owner unreadable", restoreOwner{err: errors.New("db down")}, cliContainmentStub{}, 0, errRestoreCronStateUnreadable},
		{"no containment repo", restoreOwner{u: active}, nil, 0, errRestoreCronStateUnreadable},
		{"other effect only", restoreOwner{u: active}, cliContainmentStub{row: &models.AccountContainment{UserID: "u1", Egress: true}}, 1, nil},
		{"not contained", restoreOwner{u: active}, cliContainmentStub{}, 1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ag := &restoreCronAgentFake{}
			restoreCronAgent = func() interface {
				Call(ctx context.Context, method string, params any) (json.RawMessage, error)
			} {
				return ag
			}
			deps := backupmetadata.Deps{CronJobs: restoreCronJobs{}, Users: tc.users}
			_, err := provisionRestoredCronTimers(context.Background(), "u1", "alice", deps, nil, tc.cont)
			if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
				t.Errorf("err = %v, want %v", err, tc.wantErr)
			}
			if ag.applied != tc.applies {
				t.Errorf("cron.apply calls = %d, want %d", ag.applied, tc.applies)
			}
		})
	}
}
