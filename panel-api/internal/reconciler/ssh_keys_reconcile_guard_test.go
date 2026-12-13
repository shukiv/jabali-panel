package reconciler

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type sshGuardUsersRepo struct {
	repository.UserRepository
	users []models.User
}

func (r *sshGuardUsersRepo) FindByID(_ context.Context, id string) (*models.User, error) {
	for i := range r.users {
		if r.users[i].ID == id {
			return &r.users[i], nil
		}
	}
	return nil, repository.ErrNotFound
}

func (r *sshGuardUsersRepo) List(context.Context, repository.ListOptions) ([]models.User, int64, error) {
	return r.users, int64(len(r.users)), nil
}

type sshGuardAgent struct{ calls []fakeCall }

func (a *sshGuardAgent) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	a.calls = append(a.calls, fakeCall{method: method, params: params})
	if method == "ssh.user.set_shell" && params.(map[string]any)["username"] == "alice" {
		return nil, &agent.AgentError{Code: agent.CodeFailedPrecondition, Message: "tenant account verification failed: UID mismatch"}
	}
	return nil, nil
}

func TestSSHKeysGuardRefusalSkipsUserAndSweepContinues(t *testing.T) {
	aliceName, bobName := "alice", "bob"
	aliceUID, bobUID := uint32(1001), uint32(1002)
	users := &sshGuardUsersRepo{users: []models.User{
		{ID: "u1", Username: &aliceName, LinuxUID: &aliceUID},
		{ID: "u2", Username: &bobName, LinuxUID: &bobUID},
	}}
	ag := &sshGuardAgent{}
	r := New(nil, users, ag, slog.Default(), Config{})
	r.WithSSHKeys(homeModeSSHKeysRepo{})
	r.reconcileSSHKeysForAllUsers(context.Background())

	methodsByUser := map[string][]string{}
	for _, call := range ag.calls {
		params, ok := call.params.(map[string]any)
		if !ok {
			continue
		}
		name, _ := params["username"].(string)
		methodsByUser[name] = append(methodsByUser[name], call.method)
	}
	if got := methodsByUser["alice"]; len(got) != 1 || got[0] != "ssh.user.set_shell" {
		t.Fatalf("refused user calls = %v, want only set_shell", got)
	}
	if got := methodsByUser["bob"]; len(got) != 7 {
		t.Fatalf("next user calls = %v, want all 7 per-user verbs", got)
	}
}
