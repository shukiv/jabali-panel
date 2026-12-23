package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type cliContainmentStub struct {
	repository.AccountContainmentRepository
	row *models.AccountContainment
	err error
}

func (c cliContainmentStub) Get(context.Context, string) (*models.AccountContainment, error) {
	if c.err != nil {
		return nil, c.err
	}
	if c.row == nil {
		return nil, repository.ErrNotFound
	}
	return c.row, nil
}

// `jabali cron run-now` refuses a contained(cron) account with the API's
// detail, and a containment it can't read.
func TestRefuseContainedCron(t *testing.T) {
	job := &models.CronJob{ID: "job1", UserID: "u1"}
	err := refuseContainedCron(context.Background(), cliContainmentStub{row: &models.AccountContainment{UserID: "u1", Cron: true}}, job)
	if err == nil || !strings.Contains(err.Error(), "the account is contained: its cron jobs don't run until the containment is released") {
		t.Errorf("contained(cron): err = %v", err)
	}
	if err := refuseContainedCron(context.Background(), cliContainmentStub{err: errors.New("db down")}, job); err == nil {
		t.Error("unreadable containment: the run must be refused")
	}
	for name, stub := range map[string]cliContainmentStub{
		"not contained": {},
		"other effect":  {row: &models.AccountContainment{UserID: "u1", Egress: true}},
	} {
		if err := refuseContainedCron(context.Background(), stub, job); err != nil {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestCronRunNowCLI_ChecksTheContainment(t *testing.T) {
	src := stripLineComments(readGoSource(t, "cron_cmd.go"))
	run := src[strings.Index(src, "func newCronRunNowCmd"):]
	if !strings.Contains(run, "refuseContainedCron(ctx, repository.NewAccountContainmentRepository(sharedDB), job)") {
		t.Fatal("run-now must refuse a contained(cron) account")
	}
	if strings.Index(run, "refuseContainedCron(") > strings.Index(run, `"cron.run_now"`) {
		t.Fatal("the containment check must come before the agent call")
	}
}

// The deps the CLI builds carry the containment repository, like the app's.
func TestCLICronDeps_AreWiredForContainment(t *testing.T) {
	saved := sharedDB
	t.Cleanup(func() { sharedDB = saved })
	sharedDB = &gorm.DB{} // repositories are built, never queried

	if cronopsCLIDeps().Containments == nil {
		t.Error("cronopsCLIDeps: Containments is nil")
	}
	d := cliSuspendDeps()
	if d.Suspension == nil || d.Suspension.CronContained == nil {
		t.Error("cliSuspendDeps: Suspension.CronContained is nil")
	}
	if d.Suspension.HoldWorkers == nil || d.Suspension.ReleaseWorkers == nil {
		t.Error("cliSuspendDeps: the worker hooks are nil")
	}
	if !strings.Contains(stripLineComments(readGoSource(t, "serve.go")), "rec.WithBackgroundWorkers(deps.BackgroundWorkers, ssoKeyPtr)") {
		t.Error("serve must hand the worker repository and the sso key to the reconciler's worker pass")
	}
	if !strings.Contains(stripLineComments(readGoSource(t, "serve.go")), "rec.WithAccountContainments(deps.AccountContainments)") {
		t.Error("serve must hand the containment repository to the reconciler's cron pass")
	}
	if !strings.Contains(stripLineComments(readGoSource(t, "cli_app_install.go")), "AccountContainments: repository.NewAccountContainmentRepository(sharedDB)") {
		t.Error("buildAppDeps must wire AccountContainments for the app installers' cron jobs")
	}
}
