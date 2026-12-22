package reconciler

import (
	"context"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// holdDomains disables a user's enabled domains the way
// ContainDisableByUserID does.
type holdDomains struct {
	repository.DomainRepository
	rows []*models.Domain
}

func (h *holdDomains) ContainDisableByUserID(_ context.Context, userID string) (int64, error) {
	var n int64
	for _, d := range h.rows {
		if d.UserID == userID && d.IsEnabled {
			d.IsEnabled, d.ContainDisabled = false, true
			n++
		}
	}
	return n, nil
}

type holdPyApps struct {
	repository.PythonAppRepository
	apps []*models.PythonApp
}

func (h *holdPyApps) ListByUser(_ context.Context, userID string) ([]*models.PythonApp, error) {
	var out []*models.PythonApp
	for _, a := range h.apps {
		if a.UserID == userID {
			out = append(out, a)
		}
	}
	return out, nil
}

func (h *holdPyApps) UpdateStatus(_ context.Context, id, status string, _ *string) error {
	for _, a := range h.apps {
		if a.ID == id {
			a.Status = status
		}
	}
	return nil
}

func (h *holdPyApps) SetContainStopped(_ context.Context, id string, v bool) error {
	for _, a := range h.apps {
		if a.ID == id {
			a.ContainStopped = v
		}
	}
	return nil
}

func TestReconcileContainment_ReHoldsSiteOffline(t *testing.T) {
	cont := newMemCont()
	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", SiteOffline: true, Reason: "x", Source: "manual", ContainedAt: now, UpdatedAt: now}
	cont.rows["u2"] = &models.AccountContainment{UserID: "u2", Egress: true, Reason: "x", Source: "manual", ContainedAt: now, UpdatedAt: now}

	doms := &holdDomains{rows: []*models.Domain{
		{ID: "d1", UserID: "u1", IsEnabled: true},
		{ID: "d2", UserID: "u2", IsEnabled: true},
	}}
	apps := &holdPyApps{apps: []*models.PythonApp{
		{ID: "run", UserID: "u1", Status: models.PythonAppStatusRunning},
		{ID: "off", UserID: "u1", Status: models.PythonAppStatusStopped},
		{ID: "other", UserID: "u2", Status: models.PythonAppStatusRunning},
	}}
	mock := agent.NewMockClient()
	mock.On("app.suspend", map[string]any{"was_active": true})
	mock.On("contain.resolver.sync", map[string]any{})

	r := &Reconciler{accountContainments: cont, domains: doms, pythonApps: apps, agent: mock, log: discardLogger()}
	r.containMu.Lock()
	r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	if d := doms.rows[0]; d.IsEnabled || !d.ContainDisabled {
		t.Errorf("contained account's enabled domain: %+v, want disabled and marked", d)
	}
	if d := doms.rows[1]; !d.IsEnabled || d.ContainDisabled {
		t.Errorf("an account without site_offline must be untouched: %+v", d)
	}
	if a := apps.apps[0]; a.Status != models.PythonAppStatusStopped || !a.ContainStopped {
		t.Errorf("running app: %+v, want stopped and contain_stopped", a)
	}
	if a := apps.apps[1]; a.ContainStopped {
		t.Errorf("an already stopped app must not be marked: %+v", a)
	}
	if a := apps.apps[2]; a.Status != models.PythonAppStatusRunning || a.ContainStopped {
		t.Errorf("another account's app must be untouched: %+v", a)
	}
	var suspends []string
	for _, c := range mock.Calls() {
		if c.Command == "app.suspend" {
			suspends = append(suspends, string(c.Params))
		}
	}
	if len(suspends) != 1 || suspends[0] != `{"app_id":"run"}` {
		t.Errorf("app.suspend calls = %v, want only the running app", suspends)
	}
}

// A ListAll failure skips the re-hold with a warning and never panics.
func TestReconcileContainment_ReHoldSkippedOnListError(t *testing.T) {
	cont := newMemCont()
	cont.listErr = context.DeadlineExceeded
	doms := &holdDomains{rows: []*models.Domain{{ID: "d1", UserID: "u1", IsEnabled: true}}}
	r := &Reconciler{accountContainments: cont, domains: doms, agent: agent.NewMockClient(), log: discardLogger()}
	r.containMu.Lock()
	w := r.reconcileContainment(context.Background())
	r.containMu.Unlock()
	if len(w) == 0 || !doms.rows[0].IsEnabled {
		t.Fatalf("warnings %v, domain %+v: want a warning and no change", w, doms.rows[0])
	}
}
