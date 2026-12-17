package userops

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type cascadeListUsers struct {
	repository.UserRepository
	deleted int
}

func (u *cascadeListUsers) Delete(context.Context, string) error { u.deleted++; return nil }

type cascadeListDomains struct {
	repository.DomainRepository
	err     error
	deleted int
}

func (r *cascadeListDomains) ListByUserID(context.Context, string, repository.ListOptions) ([]models.Domain, int64, error) {
	return nil, 0, r.err
}
func (r *cascadeListDomains) Delete(context.Context, string) error { r.deleted++; return nil }

type cascadeListDatabases struct {
	repository.DatabaseRepository
	err error
}

func (r *cascadeListDatabases) ListByUserID(context.Context, string, repository.ListOptions) ([]models.Database, int64, error) {
	return nil, 0, r.err
}

type cascadeListDatabaseUsers struct {
	repository.DatabaseUserRepository
	err error
}

func (r *cascadeListDatabaseUsers) ListByUserID(context.Context, string, repository.ListOptions) ([]models.DatabaseUser, int64, error) {
	return nil, 0, r.err
}

type cascadeListDockerApps struct {
	repository.DockerAppRepository
	err error
}

func (r *cascadeListDockerApps) ListByUserID(context.Context, string) ([]*models.DockerApp, error) {
	return nil, r.err
}

type cascadeListPythonApps struct{ repository.PythonAppRepository }

func (cascadeListPythonApps) ListByUser(context.Context, string) ([]*models.PythonApp, error) {
	return nil, errors.New("list unavailable")
}

type cascadeListAgent struct{ calls []string }

func (a *cascadeListAgent) Call(_ context.Context, method string, _ any) (json.RawMessage, error) {
	a.calls = append(a.calls, method)
	return json.RawMessage(`{}`), nil
}

func TestDeleteCascade_DomainListFailureAbortsImmediately(t *testing.T) {
	listErr := errors.New("domains unavailable")
	users := &cascadeListUsers{}
	domains := &cascadeListDomains{err: listErr}
	agent := &cascadeListAgent{}
	log := &osTeardownLog{}
	tombstones := &fakeUserTeardowns{log: log}
	target := &models.User{ID: "u1", Username: strptr("alice")}

	err := DeleteCascade(context.Background(), Deps{Users: users, Domains: domains, Agent: agent, UserTeardowns: tombstones}, DeleteDeps{}, target, "test")
	if !errors.Is(err, ErrInternal) || err == nil {
		t.Fatalf("want wrapped ErrInternal, got %v", err)
	}
	if users.deleted != 0 || len(log.snapshot()) != 0 || len(tombstones.deletedNames()) != 0 {
		t.Fatalf("delete continued after domain list failure: user deletes=%d steps=%v tombstones=%v", users.deleted, log.snapshot(), tombstones.deletedNames())
	}
	if domains.deleted != 0 || len(agent.calls) != 0 {
		t.Fatalf("cleanup ran after domain list failure: domain deletes=%d agent calls=%v", domains.deleted, agent.calls)
	}
}

func TestDeleteCascade_DatabaseListFailuresRetainUserRow(t *testing.T) {
	tests := []struct {
		name string
		dd   func(error) DeleteDeps
		want string
	}{
		{name: "databases", dd: func(err error) DeleteDeps { return DeleteDeps{Databases: &cascadeListDatabases{err: err}} }, want: "databases (list failed)"},
		{name: "database users", dd: func(err error) DeleteDeps { return DeleteDeps{DatabaseUsers: &cascadeListDatabaseUsers{err: err}} }, want: "database users (list failed)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			users := &cascadeListUsers{}
			err := DeleteCascade(context.Background(), Deps{Users: users, Agent: &cascadeListAgent{}}, tt.dd(errors.New("list unavailable")), &models.User{ID: "u1", Username: strptr("alice")}, "test")
			var cleanupErr *DBCleanupError
			if !errors.As(err, &cleanupErr) {
				t.Fatalf("want DBCleanupError, got %v", err)
			}
			found := false
			for _, obj := range cleanupErr.Objects {
				if obj == tt.want {
					found = true
				}
			}
			if !found || users.deleted != 0 {
				t.Fatalf("objects=%v deleted=%d; want %q and retained row", cleanupErr.Objects, users.deleted, tt.want)
			}
		})
	}
}

func TestDeleteCascade_DockerListFailureRetainsRowAndKratosIdentity(t *testing.T) {
	deletedIdentity := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && r.URL.Path == "/admin/identities/identity-1" {
			deletedIdentity = true
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	users := &cascadeListUsers{}
	target := &models.User{ID: "u1", KratosIdentityID: strptr("identity-1")}
	err := DeleteCascade(context.Background(), Deps{
		Users:        users,
		Agent:        &cascadeListAgent{},
		DockerApps:   &cascadeListDockerApps{err: errors.New("list unavailable")},
		KratosClient: kratosclient.NewClient(server.URL, server.URL),
	}, DeleteDeps{}, target, "test")
	var teardownErr *DockerTeardownError
	if !errors.As(err, &teardownErr) || len(teardownErr.Slugs) != 1 || teardownErr.Slugs[0] != "list" {
		t.Fatalf("want DockerTeardownError Slugs=[list], got %v", err)
	}
	if deletedIdentity || users.deleted != 0 {
		t.Fatalf("delete continued after docker list failure: identity deleted=%v user deletes=%d", deletedIdentity, users.deleted)
	}
}

func TestDeleteCascade_PythonAppsListFailureRemainsNonFatal(t *testing.T) {
	users := &cascadeListUsers{}
	err := DeleteCascade(context.Background(), Deps{Users: users}, DeleteDeps{PythonApps: cascadeListPythonApps{}}, &models.User{ID: "u1"}, "test")
	if err != nil || users.deleted != 1 {
		t.Fatalf("Python app list failure should remain non-fatal: err=%v deleted=%d", err, users.deleted)
	}
}
