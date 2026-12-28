package userops

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
)

type linkingUsers struct{ createUsers }

func (f *linkingUsers) LinkKratosIdentity(context.Context, string, string) error { return nil }

// kratosRecorder creates identity "idn-1" and records deletes.
type kratosRecorder struct {
	mu      sync.Mutex
	deleted []string
}

func (k *kratosRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	defer k.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/admin/identities":
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"idn-1"}`))
	case r.Method == http.MethodDelete:
		k.deleted = append(k.deleted, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

type failingOSAgent struct {
	*syncAgent
	err error
}

func (a *failingOSAgent) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if method == "user.create" {
		return nil, a.err
	}
	return a.syncAgent.Call(ctx, method, params)
}

func createRefused(t *testing.T, agentErr error) (*linkingUsers, *kratosRecorder, *CreateResult, error) {
	t.Helper()
	k := &kratosRecorder{}
	srv := httptest.NewServer(k)
	t.Cleanup(srv.Close)
	users := &linkingUsers{}
	name := "sharedgrp"
	res, err := Create(context.Background(), Deps{
		Users: users, BcryptCost: 4, KratosClient: kratosclient.NewClient(srv.URL, srv.URL),
		Agent: &failingOSAgent{syncAgent: &syncAgent{}, err: agentErr},
	}, CreateInput{Email: "grp@example.com", Password: "Str0ng-pass-1", Username: &name})
	return users, k, res, err
}

// The agent refuses the NAME (a server group of that name): nothing is kept.
func TestCreate_NameRefusedByAgentRollsBackRowAndIdentity(t *testing.T) {
	for _, code := range []string{agentwire.CodeInvalidArgument, agentwire.CodePermissionDenied} {
		users, k, res, err := createRefused(t, &agentwire.AgentError{Code: code, Message: "the name is used by a server group"})
		if !errors.Is(err, ErrInvalidUsername) || res != nil {
			t.Fatalf("%s: err=%v res=%v, want ErrInvalidUsername and no result", code, err, res)
		}
		if users.deleted != users.created.ID {
			t.Fatalf("%s: panel row not rolled back (deleted=%q)", code, users.deleted)
		}
		if len(k.deleted) != 1 {
			t.Fatalf("%s: Kratos identity not rolled back: %v", code, k.deleted)
		}
	}
}

// A transient agent failure keeps today's saved + warning outcome.
func TestCreate_TransientAgentFailureKeepsAccountWithWarning(t *testing.T) {
	users, k, res, err := createRefused(t, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: "useradd failed"})
	if err != nil || res == nil || res.ProvisionWarning == "" {
		t.Fatalf("err=%v res=%+v, want saved account with a provisioning warning", err, res)
	}
	if users.deleted != "" || len(k.deleted) != 0 {
		t.Fatalf("transient failure rolled back: row=%q identity=%v", users.deleted, k.deleted)
	}
}

func TestCreate_RefusesServerNames(t *testing.T) {
	for _, name := range []string{"pma", "docker", "staff", "ftp", "jabalix"} {
		n := name
		users := &createUsers{}
		_, err := Create(context.Background(), createDeps(users, nil), CreateInput{
			Email: n + "@example.com", Password: "Str0ng-pass", Username: &n,
		})
		if !errors.Is(err, ErrInvalidUsername) || users.created != nil {
			t.Fatalf("%s: err=%v stored=%+v, want refusal before insert", n, err, users.created)
		}
	}
}
