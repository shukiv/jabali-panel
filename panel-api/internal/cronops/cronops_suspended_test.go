package cronops

import (
	"context"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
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
