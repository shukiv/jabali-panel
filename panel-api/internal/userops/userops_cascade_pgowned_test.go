package userops

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// ownedDBAgent answers db.postgres.drop_shadow_owned_dbs with the databases it
// dropped, and records every call like recCascadeAgent.
type ownedDBAgent struct{ *recCascadeAgent }

func (a ownedDBAgent) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	raw, err := a.recCascadeAgent.Call(ctx, method, params)
	if err == nil && method == "db.postgres.drop_shadow_owned_dbs" {
		return json.RawMessage(`{"dropped":["x1"]}`), nil
	}
	return raw, err
}

func indexOfCall(calls []string, method string) int {
	for i, c := range calls {
		if c == method {
			return i
		}
	}
	return -1
}

// Databases the Adminer role made (it had CREATEDB) are dropped before the
// role, which owning them would keep from being dropped.
func TestDeleteCascade_DropsShadowOwnedDatabasesBeforeTheRole(t *testing.T) {
	ag := &recCascadeAgent{}
	users := &fakeCascadeUsers{}
	target := &models.User{ID: "u1", Username: strptr("alice"), PgadminUsername: strptr("alice_pgadmin")}

	if err := DeleteCascade(context.Background(), Deps{Users: users, Agent: ownedDBAgent{ag}}, DeleteDeps{}, target, "test"); err != nil {
		t.Fatalf("cascade: %v", err)
	}
	if !cascadeCalledWith(ag, "db.postgres.drop_shadow_owned_dbs", "role", "alice_pgadmin") {
		t.Fatalf("owned databases not dropped; calls=%v", ag.callsSnapshot())
	}
	calls := ag.callsSnapshot()
	owned, role := indexOfCall(calls, "db.postgres.drop_shadow_owned_dbs"), indexOfCall(calls, "db.postgres.drop_role")
	if owned < 0 || role < 0 || owned > role {
		t.Fatalf("owned databases must be dropped before the role; calls=%v", calls)
	}
	if users.deleted != "u1" {
		t.Errorf("user row should be deleted after a clean cascade, got %q", users.deleted)
	}
}

// A failed drop of the owned databases aborts the delete before the role drop.
func TestDeleteCascade_OwnedDatabaseDropFails_AbortsBeforeRoleDrop(t *testing.T) {
	ag := &recCascadeAgent{failOn: map[string]bool{"db.postgres.drop_shadow_owned_dbs": true}}
	users := &fakeCascadeUsers{}
	target := &models.User{ID: "u1", Username: strptr("alice"), PgadminUsername: strptr("alice_pgadmin")}

	err := DeleteCascade(context.Background(), Deps{Users: users, Agent: ag}, DeleteDeps{}, target, "test")
	var ce *DBCleanupError
	if !errors.As(err, &ce) {
		t.Fatalf("expected DBCleanupError, got %v", err)
	}
	if ag.hasCall("db.postgres.drop_role") {
		t.Fatalf("role dropped although its databases were not; calls=%v", ag.callsSnapshot())
	}
	if users.deleted != "" {
		t.Errorf("user row must NOT be deleted, got %q", users.deleted)
	}
}

// A stored role name that is not this account's own is never sent to the
// owned-database verb: it could name another tenant's role.
func TestDeleteCascade_ForeignStoredShadowNameNeverSentToOwnedDropVerb(t *testing.T) {
	ag := &recCascadeAgent{}
	target := &models.User{ID: "u1", Username: strptr("alice"), PgadminUsername: strptr("bob_pgadmin")}

	_ = DeleteCascade(context.Background(), Deps{Users: &fakeCascadeUsers{}, Agent: ag}, DeleteDeps{}, target, "test")
	if ag.hasCall("db.postgres.drop_shadow_owned_dbs") {
		t.Fatalf("a foreign role name reached the owned-database drop; calls=%v", ag.callsSnapshot())
	}
}
