package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// A domain row a Docker app created takes its mail with it when it goes for
// good, as domainops.Delete's teardown does for any other domain: the mail
// server's accounts under the name (the sendmail relay's noreply@), its DKIM
// signatures and the mail server's domain. Before, the row and the vhost went
// and those stayed on the mail server.

type mailPurgeCall struct {
	Domain       string `json:"domain"`
	RemoveDomain bool   `json:"remove_domain"`
}

func mailPurges(t *testing.T, mock *agent.MockClient) []mailPurgeCall {
	t.Helper()
	var out []mailPurgeCall
	for _, c := range mock.Calls() {
		if c.Command != "mail.domain.purge_accounts" {
			continue
		}
		var v mailPurgeCall
		if err := json.Unmarshal(c.Params, &v); err != nil {
			t.Fatalf("decode purge params: %v", err)
		}
		out = append(out, v)
	}
	return out
}

func wantMailPurged(t *testing.T, mock *agent.MockClient, names ...string) {
	t.Helper()
	got := mailPurges(t, mock)
	if len(got) != len(names) {
		t.Fatalf("mail purges %+v, want %v", got, names)
	}
	for i, n := range names {
		if got[i].Domain != n || !got[i].RemoveDomain {
			t.Fatalf("mail purge %d = %+v, want %s with remove_domain", i, got[i], n)
		}
	}
}

func purgeMock() *agent.MockClient {
	mock := agent.NewMockClient()
	mock.On("docker_app.vhost_remove", map[string]any{"ok": true})
	mock.On("mail.domain.purge_accounts", map[string]any{"destroyed": 1})
	return mock
}

func TestRemoveManagedDockerDomain_PurgesTheDomainsMail(t *testing.T) {
	mock := purgeMock()
	RemoveManagedDockerDomain(context.Background(), &fakeDomainRepo{}, nil, mock, managedDomain("d1", "app.example.com", "a1"))
	wantMailPurged(t, mock, "app.example.com")
}

type dockerDomainTeardowns struct {
	repository.DomainTeardownRepository
	name, lastError string
}

func (t *dockerDomainTeardowns) Ensure(_ context.Context, name string) error {
	t.name = name
	return nil
}

func (t *dockerDomainTeardowns) MarkAttempt(_ context.Context, name, lastError string) error {
	if name != t.name {
		return errors.New("missing teardown")
	}
	t.lastError = lastError
	return nil
}

func TestRemoveManagedDockerDomain_QueuesFailedMailPurge(t *testing.T) {
	const name = "app.example.com"
	const message = "purge incomplete: 1 account, 0 mailing lists"
	dom := managedDomain("d1", name, "a1")
	domains := &fakeDomainRepo{}
	tombs := &dockerDomainTeardowns{}
	mock := purgeMock().OnError("mail.domain.purge_accounts", &agent.AgentError{Code: agent.CodeInternal, Message: message})

	RemoveManagedDockerDomain(context.Background(), domains, tombs, mock, dom)

	if !domains.deleted[dom.ID] || tombs.name != name || !strings.Contains(tombs.lastError, message) {
		t.Fatalf("expected a deleted row and a teardown for %s with the mail purge error, got %v, %q, %q", name, domains.deleted, tombs.name, tombs.lastError)
	}
}

// deleteFailsRepo can't delete the row.
type deleteFailsRepo struct {
	*fakeDomainRepo
	err error
}

func (d deleteFailsRepo) Delete(context.Context, string) error { return d.err }

// The host-side cleanup is for a row that is gone. A row the delete could
// not remove still names its vhost, certificate and mail.
func TestRemoveManagedDockerDomain_ARowThatStaysKeepsItsVhostAndMail(t *testing.T) {
	mock := purgeMock()
	repo := deleteFailsRepo{&fakeDomainRepo{}, errors.New("database is down")}
	RemoveManagedDockerDomain(context.Background(), repo, nil, mock, managedDomain("d1", "app.example.com", "a1"))
	if calls := mock.Calls(); len(calls) != 0 {
		t.Fatalf("the agent was called %+v for a row the delete did not remove", calls)
	}
}

// A row someone else removed first still gets its host-side cleanup.
func TestRemoveManagedDockerDomain_ARowAlreadyGoneStillCleansUp(t *testing.T) {
	mock := purgeMock()
	repo := deleteFailsRepo{&fakeDomainRepo{}, repository.ErrNotFound}
	RemoveManagedDockerDomain(context.Background(), repo, nil, mock, managedDomain("d1", "app.example.com", "a1"))
	wantPurged(t, mock, "app.example.com")
	wantMailPurged(t, mock, "app.example.com")
}

// The name an edit drops loses its mail; the name it keeps does not.
func TestEditDomainPorts_ANameTheAppDropsGoesWithItsMail(t *testing.T) {
	h, repo, mock := trackHandler(t, "nextcloud", "34.0.3")
	mock.On("docker_app.vhost_remove", map[string]any{"ok": true})
	mock.On("mail.domain.purge_accounts", map[string]any{"destroyed": 1})
	dom := &fakeDomainRepo{owned: []models.Domain{managedDomain("old", "old.example.com", repo.app.ID)}}
	h.cfg.Domains = listingDomainRepo{dom}

	newDomain := "new.example.com"
	if err := h.editDomainPorts(context.Background(), repo.app, &newDomain, nil, "admin", true); err != nil {
		t.Fatalf("edit: %v", err)
	}
	wantMailPurged(t, mock, "old.example.com")
}

func TestEditDomainPorts_TheSameNameKeepsItsMail(t *testing.T) {
	h, repo, mock := trackHandler(t, "nextcloud", "34.0.3")
	mock.On("docker_app.vhost_remove", map[string]any{"ok": true})
	mock.On("mail.domain.purge_accounts", map[string]any{"destroyed": 1})
	dom := &fakeDomainRepo{owned: []models.Domain{managedDomain("same", "same.example.com", repo.app.ID)}}
	h.cfg.Domains = listingDomainRepo{dom}

	sameDomain := "Same.example.com "
	if err := h.editDomainPorts(context.Background(), repo.app, &sameDomain, nil, "admin", true); err != nil {
		t.Fatalf("edit: %v", err)
	}
	if got := mailPurges(t, mock); len(got) != 0 {
		t.Fatalf("mail purge %+v for a name the app keeps", got)
	}
}

func TestClearDockerAppCorpse_PurgesTheMailOfNamesNotReused(t *testing.T) {
	mock := purgeMock()
	dom := &fakeDomainRepo{}
	h := &dockerAppHandler{cfg: DockerAppHandlerConfig{Repo: &fakeDockerRepo{}, Domains: dom, Agent: mock}}
	scope := []models.Domain{
		managedDomain("reuse", "reuse.example.com", "a1"),
		managedDomain("gone", "gone.example.com", "a1"),
	}

	if err := h.clearDockerAppCorpse(context.Background(), &models.DockerApp{ID: "a1"}, scope, "reuse.example.com"); err != nil {
		t.Fatalf("clear: %v", err)
	}
	wantMailPurged(t, mock, "gone.example.com")
}

// The delete goes by id, the cleanup by name. A name added again since (here
// by another account, after the row was already gone) keeps its vhost,
// certificate and mail.
func TestRemoveManagedDockerDomain_ANameInUseAgainKeepsEverything(t *testing.T) {
	mock := purgeMock()
	fake := &fakeDomainRepo{byName: map[string]*models.Domain{
		"app.example.com": {ID: "new", UserID: "u2", Name: "app.example.com"},
	}}
	RemoveManagedDockerDomain(context.Background(), deleteFailsRepo{fake, repository.ErrNotFound}, nil, mock, managedDomain("d1", "app.example.com", "a1"))
	if calls := mock.Calls(); len(calls) != 0 {
		t.Fatalf("the agent was called %+v for a name another row holds", calls)
	}
}

// nameLookupFails can't tell whether the name is held.
type nameLookupFails struct{ *fakeDomainRepo }

func (nameLookupFails) FindByName(context.Context, string) (*models.Domain, error) {
	return nil, errors.New("database is down")
}

func TestRemoveManagedDockerDomain_AnUncheckableNameKeepsEverything(t *testing.T) {
	mock := purgeMock()
	RemoveManagedDockerDomain(context.Background(), nameLookupFails{&fakeDomainRepo{}}, nil, mock, managedDomain("d1", "app.example.com", "a1"))
	if calls := mock.Calls(); len(calls) != 0 {
		t.Fatalf("the agent was called %+v though the name could not be checked", calls)
	}
}
