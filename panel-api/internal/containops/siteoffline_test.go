package containops

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

type fakeSiteDomains struct {
	disabled, released []string
	err                error
}

func (f *fakeSiteDomains) ContainDisableByUserID(_ context.Context, u string) (int64, error) {
	f.disabled = append(f.disabled, u)
	return 1, f.err
}

func (f *fakeSiteDomains) ContainReleaseByUserID(_ context.Context, u string) (int64, error) {
	f.released = append(f.released, u)
	return 1, f.err
}

type fakeSiteApps struct{ apps map[string]*models.PythonApp }

func (f *fakeSiteApps) ListByUser(_ context.Context, _ string) ([]*models.PythonApp, error) {
	var out []*models.PythonApp
	for _, a := range f.apps {
		out = append(out, a)
	}
	return out, nil
}

func (f *fakeSiteApps) UpdateStatus(_ context.Context, id, st string, _ *string) error {
	f.apps[id].Status = st
	return nil
}

func (f *fakeSiteApps) SetSuspendStopped(_ context.Context, id string, v bool) error {
	f.apps[id].SuspendStopped = v
	return nil
}

func (f *fakeSiteApps) SetContainStopped(_ context.Context, id string, v bool) error {
	f.apps[id].ContainStopped = v
	return nil
}

type fakeSiteAgent struct {
	wasActive map[string]bool
	calls     []string
	failOn    string
}

func (f *fakeSiteAgent) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	id := params.(map[string]any)["app_id"].(string)
	f.calls = append(f.calls, method+":"+id)
	if f.failOn == method {
		return nil, errors.New("boom")
	}
	b, _ := json.Marshal(map[string]bool{"was_active": f.wasActive[id]})
	return b, nil
}

// garbageSiteAgent answers app.suspend with a body that is not JSON.
type garbageSiteAgent struct{}

func (garbageSiteAgent) Call(context.Context, string, any) (json.RawMessage, error) {
	return json.RawMessage("not json"), nil
}

type fakeSiteUsers struct{ suspended bool }

func (f fakeSiteUsers) FindByID(_ context.Context, id string) (*models.User, error) {
	return &models.User{ID: id, Suspended: f.suspended}, nil
}

func newSite(suspended bool) (SiteEffects, *fakeSiteDomains, *fakeSiteApps, *fakeSiteAgent) {
	dom := &fakeSiteDomains{}
	apps := &fakeSiteApps{apps: map[string]*models.PythonApp{
		"running":  {ID: "running", Status: models.PythonAppStatusRunning},
		"stopped":  {ID: "stopped", Status: models.PythonAppStatusStopped},
		"suspstop": {ID: "suspstop", Status: models.PythonAppStatusStopped, SuspendStopped: true},
	}}
	ag := &fakeSiteAgent{wasActive: map[string]bool{"running": true}}
	return SiteEffects{Domains: dom, Apps: apps, Agent: ag, Users: fakeSiteUsers{suspended}}, dom, apps, ag
}

func TestContain_SiteOfflineRunsItsSteps(t *testing.T) {
	site, dom, apps, _ := newSite(false)
	off, on := NewSiteEffects(site)
	repo := newMemContainmentRepo()
	d := Deps{Containments: repo, SiteOffline: off, SiteOnline: on, Apply: func(context.Context) []string { return nil }}
	u := mustUser("alice", 1000, false)

	res, err := Contain(context.Background(), d, u, ContainRequest{Reason: "x", Effects: Effects{SiteOffline: true}, Source: "manual"})
	if err != nil {
		t.Fatalf("site_offline must be supported: %v", err)
	}
	if !slices.Equal(dom.disabled, []string{u.ID}) {
		t.Fatalf("domains not disabled: %v", dom.disabled)
	}
	if !apps.apps["running"].ContainStopped || !apps.apps["suspstop"].ContainStopped || apps.apps["stopped"].ContainStopped {
		t.Fatalf("contain_stopped wrong: %+v %+v %+v", apps.apps["running"], apps.apps["suspstop"], apps.apps["stopped"])
	}
	if apps.apps["running"].Status != models.PythonAppStatusStopped {
		t.Fatal("running app status not stopped")
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("warnings: %v", res.Warnings)
	}

	// Release brings back only what the containment held.
	if _, err := Release(context.Background(), d, u, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(dom.released, []string{u.ID}) {
		t.Fatalf("domains not released: %v", dom.released)
	}
	for id, a := range apps.apps {
		if a.ContainStopped {
			t.Fatalf("%s still contain_stopped", id)
		}
	}
}

func TestSiteOnline_StartsOnlyWhatNoOtherHoldKeepsOff(t *testing.T) {
	site, _, apps, ag := newSite(false)
	site.Offline(context.Background(), "u")
	ag.calls = nil
	if w := site.Online(context.Background(), "u"); len(w) != 0 {
		t.Fatalf("warnings: %v", w)
	}
	if !slices.Equal(ag.calls, []string{"app.resume:running"}) {
		t.Fatalf("resume calls: %v (an app a suspension holds or one stopped before must not start)", ag.calls)
	}
	if !apps.apps["suspstop"].SuspendStopped {
		t.Fatal("suspension record lost")
	}
}

func TestSiteOnline_SuspendedOwnerHandsAppToSuspension(t *testing.T) {
	site, _, apps, ag := newSite(true)
	site.Offline(context.Background(), "u")
	ag.calls = nil
	site.Online(context.Background(), "u")
	if len(ag.calls) != 0 {
		t.Fatalf("a suspended owner's app must not start: %v", ag.calls)
	}
	if !apps.apps["running"].SuspendStopped || apps.apps["running"].ContainStopped {
		t.Fatalf("app not handed to the suspension: %+v", apps.apps["running"])
	}
}

func TestSiteOffline_WarningsSurfaceWithoutAborting(t *testing.T) {
	site, dom, apps, ag := newSite(false)
	dom.err = errors.New("db down")
	ag.failOn = "app.suspend"
	w := site.Offline(context.Background(), "u")
	if len(w) < 2 || !strings.Contains(strings.Join(w, ";"), "site_domains_failed") || !strings.Contains(strings.Join(w, ";"), "site_app_stop_failed") {
		t.Fatalf("warnings: %v", w)
	}
	if apps.apps["running"].ContainStopped {
		t.Fatal("an app whose stop failed must not be recorded")
	}
}

func TestContain_SiteOfflineUnwiredWarns(t *testing.T) {
	d := Deps{Containments: newMemContainmentRepo()}
	res, err := Contain(context.Background(), d, mustUser("bob", 1001, false), ContainRequest{Reason: "x", Effects: Effects{SiteOffline: true}, Source: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(res.Warnings, "site_offline_skipped: not wired") {
		t.Fatalf("warnings: %v", res.Warnings)
	}
}

func TestNewSiteEffects_ReturnsBothFuncs(t *testing.T) {
	off, on := NewSiteEffects(SiteEffects{})
	if off == nil || on == nil {
		t.Fatal("NewSiteEffects returned a nil func")
	}
}

func TestSiteOffline_UnreadableSuspendReplyCountsAsWasActive(t *testing.T) {
	site, _, apps, _ := newSite(false)
	site.Agent = garbageSiteAgent{}
	w := site.Offline(context.Background(), "u")
	if !apps.apps["running"].ContainStopped {
		t.Fatal("an app with an unreadable reply must be marked contain_stopped")
	}
	if !strings.Contains(strings.Join(w, ";"), "site_app_reply_unreadable(running)") {
		t.Fatalf("warnings: %v", w)
	}
}
