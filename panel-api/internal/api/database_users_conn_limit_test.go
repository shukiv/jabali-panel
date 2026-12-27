package api

import (
	"context"
	"net/http"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type connLimitAcct struct {
	repository.DBConnLimitRepository
	acct *repository.DBConnLimitAccount
}

func (f connLimitAcct) AccountFor(context.Context, string) (*repository.DBConnLimitAccount, error) {
	return f.acct, nil
}

type connLimitSettings struct {
	repository.ServerSettingsRepository
}

func (connLimitSettings) Get(context.Context) (*models.ServerSettings, error) {
	return &models.ServerSettings{PostgresEnabled: true, PostgresMaxConnectionsPerUser: 25}, nil
}

func createWithLimits(t *testing.T, body string, set func(*DatabaseUserHandlerConfig)) *ownerAgent {
	t.Helper()
	ag := &ownerAgent{}
	h := ownerHandler(&ownerDBUsers{}, ag)
	set(&h.cfg)
	w := ownerRequest(http.MethodPost, "/api/v1/database-users", body, h.create)
	if w.Code != http.StatusCreated || len(ag.calls) != 1 {
		t.Fatalf("want 201 and one agent call, got %d %v: %s", w.Code, ag.calls, w.Body.String())
	}
	return ag
}

// The REST create door hands the agent the owner's connection limit
// (package cap 80 + 10), with create_only still set.
func TestDatabaseUser_Create_PassesConnectionLimit(t *testing.T) {
	ag := createWithLimits(t, `{"username":"app"}`, func(c *DatabaseUserHandlerConfig) {
		c.ConnLimits = connLimitAcct{acct: &repository.DBConnLimitAccount{Username: "alice", HasPackage: true, PackageCap: 80}}
	})
	if ag.calls[0] != "db_user.create" || ag.params[0]["connection_limit"] != 90 || ag.params[0]["create_only"] != true {
		t.Fatalf("got %v %v, want db_user.create with connection_limit 90 and create_only", ag.calls, ag.params)
	}
}

func TestDatabaseUser_Create_NoConnLimitsRepoSendsNoLimit(t *testing.T) {
	ag := createWithLimits(t, `{"username":"app"}`, func(c *DatabaseUserHandlerConfig) { c.ConnLimits = nil })
	if _, ok := ag.params[0]["connection_limit"]; ok {
		t.Fatalf("params %v carry a connection_limit", ag.params[0])
	}
}

func TestDatabaseUser_Create_PostgresPassesTheSetting(t *testing.T) {
	ag := createWithLimits(t, `{"username":"app","engine":"postgres"}`, func(c *DatabaseUserHandlerConfig) {
		c.ServerSettings = connLimitSettings{}
	})
	if ag.calls[0] != "db.postgres.create_role" || ag.params[0]["connection_limit"] != 25 {
		t.Fatalf("got %v %v, want db.postgres.create_role with connection_limit 25", ag.calls, ag.params)
	}
}
