package cronops

import (
	"context"
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// A job an admin adds or enables for a suspended account is saved, but its
// timer is not installed: it stays off until the suspension is lifted, when
// the reconciler installs it.
func TestCreateUpdate_SuspendedOwnerIsSavedNotInstalled(t *testing.T) {
	u := &models.User{ID: "u1", Username: uname("alice"), Suspended: true}

	ag := &fakeAgent{}
	cr := &fakeCronRepo{}
	job, err := Create(context.Background(), deps(u, ag, cr), CreateInput{
		UserID: "u1", Name: "nightly", Schedule: "*/5 * * * *",
		Command: "/usr/bin/php -v", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if ag.called {
		t.Fatalf("a suspended account's job must not be installed; agent got %s", ag.method)
	}
	if cr.created == nil || cr.deleted != "" || !cr.created.Enabled {
		t.Fatal("the job is saved as asked, enabled, and not rolled back")
	}

	cr.created.Enabled = false
	on := true
	if _, err := Update(context.Background(), deps(u, ag, cr), job.ID, UpdatePatch{Enabled: &on}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if ag.called {
		t.Fatalf("enabling a suspended account's job must not install it; agent got %s", ag.method)
	}
}

type containmentStub struct {
	repository.AccountContainmentRepository
	row *models.AccountContainment
	err error
}

func (c containmentStub) Get(context.Context, string) (*models.AccountContainment, error) {
	if c.err != nil {
		return nil, c.err
	}
	if c.row == nil {
		return nil, repository.ErrNotFound
	}
	return c.row, nil
}

// A job for an account whose cron a containment holds is saved but not
// installed; one that can't be read counts as held; one contained for another
// effect, or not at all, is installed as usual.
func TestCreate_ContainedCronOwnerIsSavedNotInstalled(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stub    containmentStub
		install bool
	}{
		{"cron contained", containmentStub{row: &models.AccountContainment{UserID: "u1", Cron: true}}, false},
		{"unreadable", containmentStub{err: errors.New("db down")}, false},
		{"other effect", containmentStub{row: &models.AccountContainment{UserID: "u1", Egress: true}}, true},
		{"not contained", containmentStub{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &models.User{ID: "u1", Username: uname("alice")}
			ag := &fakeAgent{}
			cr := &fakeCronRepo{}
			d := deps(u, ag, cr)
			d.Containments = tc.stub
			_, err := Create(context.Background(), d, CreateInput{
				UserID: "u1", Name: "nightly", Schedule: "*/5 * * * *",
				Command: "/usr/bin/php -v", Enabled: true,
			})
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			if ag.called != tc.install {
				t.Fatalf("agent called = %v (%s), want %v", ag.called, ag.method, tc.install)
			}
			if cr.created == nil || cr.deleted != "" {
				t.Fatal("the job must be saved and not rolled back")
			}
		})
	}
}
