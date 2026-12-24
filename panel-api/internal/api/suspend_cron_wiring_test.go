package api

import (
	"context"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/suspendops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

type cronContainmentStub struct {
	repository.AccountContainmentRepository
	row *models.AccountContainment
	err error
}

func (c cronContainmentStub) Get(context.Context, string) (*models.AccountContainment, error) {
	if c.err != nil {
		return nil, c.err
	}
	if c.row == nil {
		return nil, repository.ErrNotFound
	}
	return c.row, nil
}

// The suspend and unsuspend doors tell suspendops whether a containment
// holds the account's cron, so a lifted suspension leaves the old root cron
// jobs held while it does.
func TestSuspendDeps_CarryTheCronContainmentCheck(t *testing.T) {
	stub := cronContainmentStub{row: &models.AccountContainment{UserID: "u1", Cron: true}}
	for _, tc := range []struct {
		name string
		fn   func(context.Context, string) (bool, error)
	}{
		{"admin suspend", (&userHandler{cfg: UserHandlerConfig{AccountContainments: stub}}).suspendDeps().Suspension.CronContained},
		{"automation suspend", billingUserOpsDeps(AutomationConfig{AccountContainments: stub}).Suspension.CronContained},
	} {
		if tc.fn == nil {
			t.Errorf("%s: suspendops.Deps.CronContained is nil", tc.name)
			continue
		}
		if held, err := tc.fn(context.Background(), "u1"); err != nil || !held {
			t.Errorf("%s: CronContained = (%v, %v), want (true, nil)", tc.name, held, err)
		}
	}
}

// Both suspend doors carry the worker hooks. A nil hook would leave a
// suspended account's background workers running.
func TestSuspendDeps_CarryTheWorkerHooks(t *testing.T) {
	for name, sd := range map[string]*suspendops.Deps{
		"admin suspend":      (&userHandler{cfg: UserHandlerConfig{}}).suspendDeps().Suspension,
		"automation suspend": billingUserOpsDeps(AutomationConfig{}).Suspension,
	} {
		if sd == nil || sd.HoldWorkers == nil || sd.ReleaseWorkers == nil {
			t.Errorf("%s: suspendops.Deps worker hooks are not wired", name)
		}
	}
}

// Both suspend doors carry the FTP and package repositories, so a suspend or
// unsuspend re-renders the account's FTP/SFTP access at once. Nil ones make
// userops skip that sync and leave the aliases stale until the reconciler.
func TestSuspendDeps_CarryTheFtpSyncRepos(t *testing.T) {
	for name, d := range map[string]userops.Deps{
		"admin suspend": (&userHandler{cfg: UserHandlerConfig{
			FtpAccounts: &suspendFtpStub{}, Packages: &suspendPkgStub{},
		}}).suspendDeps(),
		"automation suspend": billingUserOpsDeps(AutomationConfig{
			FtpAccounts: &suspendFtpStub{}, Packages: &suspendPkgStub{},
		}),
	} {
		if d.FtpAccounts == nil || d.Packages == nil {
			t.Errorf("%s: FtpAccounts = %v, Packages = %v, want both wired", name, d.FtpAccounts, d.Packages)
		}
	}
}

type suspendFtpStub struct {
	repository.FtpAccountRepository
}
type suspendPkgStub struct{ repository.PackageRepository }
