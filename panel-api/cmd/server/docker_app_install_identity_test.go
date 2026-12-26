package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dockerapp"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// identityRepo is an in-memory docker_apps table: just the calls the admin
// CLI install makes.
type identityRepo struct {
	repository.DockerAppRepository
	rows []*models.DockerApp
}

func (r *identityRepo) FindBySlugName(_ context.Context, slug, name string) (*models.DockerApp, error) {
	for _, a := range r.rows {
		if a.Slug == slug && a.Name == name {
			return a, nil
		}
	}
	return nil, nil
}

func (r *identityRepo) FindLiveByInstanceSlug(_ context.Context, id string) (*models.DockerApp, error) {
	for _, a := range r.rows {
		if a.Status != models.DockerAppStatusDeleted && a.EffectiveSlug() == id {
			return a, nil
		}
	}
	return nil, nil
}

func (r *identityRepo) Create(_ context.Context, a *models.DockerApp) error {
	r.rows = append(r.rows, a)
	return nil
}
func (r *identityRepo) Delete(context.Context, string) error { return nil }
func (r *identityRepo) UpdateStatus(_ context.Context, id, status string, _ *string) error {
	for _, a := range r.rows {
		if a.ID == id {
			a.Status = status
		}
	}
	return nil
}
func (r *identityRepo) CreatePort(context.Context, *models.DockerAppPublishedPort) error { return nil }
func (r *identityRepo) FindFreeHostPort(_ context.Context, _ string, skip func(int) bool) (int, error) {
	for p := 20000; ; p++ {
		if !skip(p) {
			return p, nil
		}
	}
}

// identityAgent answers the port probe and records docker_app.install calls.
type identityAgent struct {
	mu       sync.Mutex
	installs []map[string]any
	calls    int
}

func (a *identityAgent) Call(_ context.Context, command string, params any) (json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	if command == "docker_app.install" {
		a.installs = append(a.installs, params.(map[string]any))
	}
	return json.RawMessage(`{"bound":false}`), nil
}

func identityEntry(t *testing.T) dockerapp.Entry {
	t.Helper()
	cat, errs := dockerapp.LoadDir("../../../install/docker-apps")
	e, ok := cat.Get("dokuwiki")
	if !ok {
		t.Fatalf("dokuwiki not in catalog: %v", errs)
	}
	return e
}

func installAs(t *testing.T, repo *identityRepo, ag *identityAgent, name string) error {
	t.Helper()
	return runAdminDockerInstall(context.Background(), repo, ag, identityEntry(t), "dokuwiki", name,
		models.DockerAppUpdateModeManual, "", "", 0, nil)
}

func TestDockerAppInstall_SecondNameGetsItsOwnIdentity(t *testing.T) {
	repo, ag := &identityRepo{}, &identityAgent{}
	if err := installAs(t, repo, ag, "a"); err != nil {
		t.Fatalf("install a: %v", err)
	}
	if err := installAs(t, repo, ag, "b"); err != nil {
		t.Fatalf("install b: %v", err)
	}
	if len(ag.installs) != 2 {
		t.Fatalf("want 2 install calls, got %d", len(ag.installs))
	}
	for i, want := range []string{"dokuwiki-a", "dokuwiki-b"} {
		if got := ag.installs[i]["slug"]; got != want {
			t.Errorf("install %d agent slug = %v, want %s", i, got, want)
		}
		if repo.rows[i].InstanceSlug != want {
			t.Errorf("row %d instance_slug = %q, want %s", i, repo.rows[i].InstanceSlug, want)
		}
		if !strings.Contains(ag.installs[i]["compose_yml"].(string), "/var/lib/jabali/docker-apps/"+want) {
			t.Errorf("install %d compose does not use data root for %s", i, want)
		}
	}
	if ag.installs[0]["compose_yml"] == ag.installs[1]["compose_yml"] {
		t.Error("both installs rendered the same compose")
	}
}

func TestDockerAppInstall_RefusesAnIdentityAlreadyLive(t *testing.T) {
	for _, instance := range []string{"dokuwiki-x", ""} {
		repo := &identityRepo{rows: []*models.DockerApp{{ID: "legacy1", Slug: "dokuwiki-x", Name: "old", InstanceSlug: instance, Status: models.DockerAppStatusRunning}}}
		ag := &identityAgent{}
		err := installAs(t, repo, ag, "x")
		if err == nil || !strings.Contains(err.Error(), "already installed under that identity: id=legacy1") {
			t.Fatalf("instance_slug %q: want identity refusal, got %v", instance, err)
		}
		if ag.calls != 0 || len(repo.rows) != 1 {
			t.Fatalf("instance_slug %q: refused install still touched the agent (%d) or wrote a row (%d)", instance, ag.calls, len(repo.rows))
		}
	}
}

func TestDockerAppInstall_NameTooLong(t *testing.T) {
	repo, ag := &identityRepo{}, &identityAgent{}
	err := installAs(t, repo, ag, strings.Repeat("n", 32)+"nnnnnnnnnnnn") // "dokuwiki-" + 44 > 52
	if err == nil || !strings.Contains(err.Error(), "exceeds 52 chars") {
		t.Fatalf("want too-long refusal, got %v", err)
	}
	if len(repo.rows) != 0 || ag.calls != 0 {
		t.Fatalf("too-long install wrote a row (%d) or called the agent (%d)", len(repo.rows), ag.calls)
	}
}

func TestDockerAppInstall_DeletedIdentityDoesNotBlock(t *testing.T) {
	repo := &identityRepo{rows: []*models.DockerApp{{ID: "gone", Slug: "dokuwiki-x", Name: "old", InstanceSlug: "dokuwiki-x", Status: models.DockerAppStatusDeleted}}}
	if err := installAs(t, repo, &identityAgent{}, "x"); err != nil {
		t.Fatalf("a deleted row must not block: %v", err)
	}
}
