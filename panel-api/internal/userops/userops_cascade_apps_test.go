package userops

import (
	"context"
	"encoding/json"
	"reflect"
	"sync"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type appsByUser struct {
	repository.PythonAppRepository
	apps map[string][]*models.PythonApp
}

func (a appsByUser) ListByUser(_ context.Context, userID string) ([]*models.PythonApp, error) {
	return a.apps[userID], nil
}

type appRemoveAgent struct {
	mu      sync.Mutex
	removed []string
}

func (a *appRemoveAgent) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	if method == "app.python.remove" {
		a.mu.Lock()
		a.removed = append(a.removed, params.(map[string]any)["app_id"].(string))
		a.mu.Unlock()
	}
	return json.RawMessage(`{}`), nil
}

// Deleting a user removes the units of its Python and Node.js apps at once.
// Their rows go with the user's domains, and before this the unit stayed
// enabled with User=<deleted name> until the reconciler's sweep, which did
// not run at all with both app runtimes switched off.
func TestDeleteCascade_RemovesTheUsersAppUnits(t *testing.T) {
	ag := &appRemoveAgent{}
	log := &osTeardownLog{}
	users := &osTeardownUsers{log: log}
	apps := appsByUser{apps: map[string][]*models.PythonApp{
		"u1": {{ID: "01APPPY", UserID: "u1"}, {ID: "01APPNODE", UserID: "u1", Runtime: "node"}},
		"u2": {{ID: "01OTHER", UserID: "u2"}},
	}}

	err := DeleteCascade(context.Background(), Deps{Users: users, Agent: ag}, DeleteDeps{PythonApps: apps, SyncOSTeardown: true}, osTarget(), "cli")
	if err != nil {
		t.Fatalf("cascade: %v", err)
	}
	if !reflect.DeepEqual(ag.removed, []string{"01APPPY", "01APPNODE"}) {
		t.Fatalf("removed %v, want the deleted user's two apps and no other", ag.removed)
	}
}
