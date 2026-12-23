package userops

// A suspension stops the account's background workers and a lifted one starts
// them again, unless a cron containment still holds the account (GH #2878).

import (
	"context"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/suspendops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/workerops"
)

type oneWorker struct {
	repository.BackgroundWorkerRepository
}

func (oneWorker) ListByUserID(context.Context, string) ([]*models.BackgroundWorker, error) {
	return []*models.BackgroundWorker{{
		ID: "01JR00TJ0B0000000000WORK01", UserID: "u1", Name: "queue", Argv: []string{"php", "artisan", "queue:work"},
		Workdir: "/home/alice", Restart: "on-failure", RestartSec: 5, Enabled: true,
	}}, nil
}
func (oneWorker) SetLastError(context.Context, string, *string) error { return nil }

type workerOwner struct{ u *models.User }

func (f workerOwner) FindByID(context.Context, string) (*models.User, error) { return f.u, nil }

type workerPkgs struct{}

func (workerPkgs) FindByID(context.Context, string) (*models.HostingPackage, error) {
	return &models.HostingPackage{SSHEnabled: true}, nil
}

type cronContained struct {
	repository.AccountContainmentRepository
	held bool
}

func (c cronContained) Get(context.Context, string) (*models.AccountContainment, error) {
	if !c.held {
		return nil, repository.ErrNotFound
	}
	return &models.AccountContainment{UserID: "u1", Cron: true}, nil
}

func workerSuspension(ag *recordingAgent, owner *models.User, held bool) Deps {
	wd := workerops.Deps{
		Users: workerOwner{owner}, Packages: workerPkgs{}, Workers: oneWorker{},
		Agent: ag, Containments: cronContained{held: held},
	}
	return Deps{Users: &fakeSuspendUsers{}, Domains: &fakeSuspendDomains{}, Agent: ag,
		Suspension: &suspendops.Deps{
			CronContained:  func(context.Context, string) (bool, error) { return held, nil },
			HoldWorkers:    workerops.HoldFunc(wd),
			ReleaseWorkers: workerops.ReleaseFunc(wd),
		}}
}

func workerApplies(ag *recordingAgent) (enabled, disabled int) {
	for _, c := range ag.calls {
		if p, ok := c.params.(agentwire.WorkerApplyParams); ok && c.method == "worker.apply" {
			if p.Enabled {
				enabled++
			} else {
				disabled++
			}
		}
	}
	return
}

func TestSuspend_StopsBackgroundWorkers(t *testing.T) {
	ag := &recordingAgent{}
	user := &models.User{ID: "u1", Username: strptr("alice"), PackageID: strptr("p1")}
	if _, err := Suspend(context.Background(), workerSuspension(ag, user, false), user, "abuse"); err != nil {
		t.Fatal(err)
	}
	if en, dis := workerApplies(ag); en != 0 || dis != 1 {
		t.Errorf("Suspend sent %d enabled and %d disabled worker.apply, want 0 and 1", en, dis)
	}
}

func TestUnsuspend_StartsWorkersUnlessCronContained(t *testing.T) {
	for name, tc := range map[string]struct {
		held bool
		want int
	}{"free": {false, 1}, "cron contained": {true, 0}} {
		t.Run(name, func(t *testing.T) {
			ag := &recordingAgent{}
			// The row is already unsuspended when the release reads it.
			user := &models.User{ID: "u1", Username: strptr("alice"), PackageID: strptr("p1")}
			susp := *user
			susp.Suspended = true
			if _, err := Unsuspend(context.Background(), workerSuspension(ag, user, tc.held), &susp); err != nil {
				t.Fatal(err)
			}
			if en, dis := workerApplies(ag); en != tc.want || en+dis != 1 {
				t.Errorf("Unsuspend sent %d enabled and %d disabled worker.apply, want %d enabled of 1", en, dis, tc.want)
			}
		})
	}
}
