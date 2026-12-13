package userops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// osTeardownLog is one ordered log of the host and row steps a cascade took,
// shared by the fake agent and the fake user repo.
type osTeardownLog struct {
	mu    sync.Mutex
	steps []string
}

func (l *osTeardownLog) add(s string) {
	l.mu.Lock()
	l.steps = append(l.steps, s)
	l.mu.Unlock()
}

func (l *osTeardownLog) has(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, x := range l.steps {
		if x == s {
			return true
		}
	}
	return false
}

func (l *osTeardownLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.steps...)
}

// osTeardownAgent answers user.delete after delay (so a background call is
// still running when the cascade returns), with err; every other verb succeeds
// at once. A finished user.delete is logged as "user.delete".
type osTeardownAgent struct {
	log   *osTeardownLog
	delay time.Duration
	err   error
	block chan struct{} // when set, user.delete waits for it
}

func (a *osTeardownAgent) Call(ctx context.Context, method string, _ any) (json.RawMessage, error) {
	if method != "user.delete" {
		return json.RawMessage(`{}`), nil
	}
	if a.block != nil {
		<-a.block
	}
	time.Sleep(a.delay)
	if a.err != nil {
		return nil, a.err
	}
	a.log.add("user.delete")
	return json.RawMessage(`{}`), nil
}

type osTeardownUsers struct {
	repository.UserRepository
	log     *osTeardownLog
	deleted string
}

func (u *osTeardownUsers) Update(_ context.Context, user *models.User) error { return nil }

type inspectOwnershipAgent struct{ response string }

func (a inspectOwnershipAgent) Call(_ context.Context, method string, _ any) (json.RawMessage, error) {
	if method != "user.inspect" {
		return json.RawMessage(`{}`), nil
	}
	return json.RawMessage(a.response), nil
}

func (u *osTeardownUsers) Delete(_ context.Context, id string) error {
	u.deleted = id
	u.log.add("row")
	return nil
}

func osTarget() *models.User {
	uid := uint32(1001)
	return &models.User{ID: "u1", Username: strptr("alice"), LinuxUID: &uid}
}

// A short-lived caller (the CLI) sets SyncOSTeardown: the OS account is gone
// before DeleteCascade returns, and it goes before the row does. Without it
// the CLI process exited before the background teardown ran, and the
// tenant's login-capable account and /home survived the delete.
func TestDeleteCascade_SyncOSTeardown_RemovesTheAccountBeforeReturning(t *testing.T) {
	log := &osTeardownLog{}
	ag := &osTeardownAgent{log: log, delay: 50 * time.Millisecond}
	users := &osTeardownUsers{log: log}

	err := DeleteCascade(context.Background(), Deps{Users: users, Agent: ag}, DeleteDeps{SyncOSTeardown: true}, osTarget(), "cli")
	if err != nil {
		t.Fatalf("cascade: %v", err)
	}
	got := log.snapshot()
	if len(got) != 2 || got[0] != "user.delete" || got[1] != "row" {
		t.Fatalf("steps = %v, want [user.delete row]: the OS account must be removed before the row, and before returning", got)
	}
}

func TestDeleteCascade_NoRecordedUID_LeavesOSAccountAndDeletesRow(t *testing.T) {
	log := &osTeardownLog{}
	ag := &osTeardownAgent{log: log}
	users := &osTeardownUsers{log: log}
	target := &models.User{ID: "u1", Username: strptr("alice")}
	if err := DeleteCascade(context.Background(), Deps{Users: users, Agent: ag}, DeleteDeps{SyncOSTeardown: true}, target, "cli"); err != nil {
		t.Fatalf("cascade: %v", err)
	}
	if log.has("user.delete") || users.deleted != "u1" {
		t.Fatalf("steps=%v deleted=%q, want row removed without user.delete", log.snapshot(), users.deleted)
	}
}

func TestDeleteCascade_AuditReportsOSAccountLeftInPlace(t *testing.T) {
	var logOutput bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logOutput, nil))
	users := &osTeardownUsers{log: &osTeardownLog{}}
	target := &models.User{ID: "u1", Username: strptr("alice")}

	if err := DeleteCascade(context.Background(), Deps{Users: users, Log: logger}, DeleteDeps{SyncOSTeardown: true}, target, "cli"); err != nil {
		t.Fatalf("cascade: %v", err)
	}
	got := logOutput.String()
	if !strings.Contains(got, `event=user_deleted`) || !strings.Contains(got, `os_account_left_in_place=true`) {
		t.Fatalf("audit does not accurately report account disposition: %s", got)
	}
}

func TestBackfillLinuxUID_OnlyRecordsPanelMadeTenantAccount(t *testing.T) {
	uid := uint32(1007)
	user := &models.User{ID: "u1", Username: strptr("alice")}
	users := &osTeardownUsers{}
	BackfillLinuxUID(context.Background(), Deps{Users: users, Agent: inspectOwnershipAgent{response: `{"uid":1007,"home":"/home/alice","shell":"/usr/local/bin/jabali-ssh-shell","uid_min":1000}`}}, user)
	if user.LinuxUID == nil || *user.LinuxUID != uid {
		t.Fatalf("linux_uid=%v, want %d", user.LinuxUID, uid)
	}

	user.LinuxUID = nil
	BackfillLinuxUID(context.Background(), Deps{Users: users, Agent: inspectOwnershipAgent{response: `{"uid":1007,"home":"/var/lib/alice","shell":"/usr/local/bin/jabali-ssh-shell","uid_min":1000}`}}, user)
	if user.LinuxUID != nil {
		t.Fatalf("linux_uid=%v, want nil for non-panel home", user.LinuxUID)
	}
}

// When the OS teardown fails, the row stays: it is the only handle the
// operator has to re-run the delete. The error says what happened.
func TestDeleteCascade_SyncOSTeardown_FailureKeepsTheRow(t *testing.T) {
	log := &osTeardownLog{}
	ag := &osTeardownAgent{log: log, err: errors.New("agent unavailable")}
	users := &osTeardownUsers{log: log}

	err := DeleteCascade(context.Background(), Deps{Users: users, Agent: ag}, DeleteDeps{SyncOSTeardown: true}, osTarget(), "cli")
	var ote *OSTeardownError
	if !errors.As(err, &ote) || ote.Username != "alice" {
		t.Fatalf("err = %v, want *OSTeardownError for alice", err)
	}
	if users.deleted != "" {
		t.Fatal("row deleted although the OS account is still on the host")
	}
}

// An account that is already gone (never provisioned, or removed by an earlier
// run whose row delete failed) counts as removed, so a re-run completes.
func TestDeleteCascade_SyncOSTeardown_MissingAccountCountsAsRemoved(t *testing.T) {
	log := &osTeardownLog{}
	ag := &osTeardownAgent{log: log, err: &agentwire.AgentError{Code: agentwire.CodeNotFound, Message: `user "alice" does not exist`}}
	users := &osTeardownUsers{log: log}

	if err := DeleteCascade(context.Background(), Deps{Users: users, Agent: ag}, DeleteDeps{SyncOSTeardown: true}, osTarget(), "cli"); err != nil {
		t.Fatalf("cascade: %v", err)
	}
	if users.deleted != "u1" {
		t.Fatal("row kept although the OS account does not exist")
	}
}

// The long-running panel keeps the background teardown: a large home must not
// hold the HTTP request past its write timeout. The cascade returns while
// user.delete is still running, and the teardown still happens.
func TestDeleteCascade_DefaultOSTeardownRunsInTheBackground(t *testing.T) {
	log := &osTeardownLog{}
	ag := &osTeardownAgent{log: log, block: make(chan struct{})}
	users := &osTeardownUsers{log: log}

	done := make(chan error, 1)
	go func() {
		done <- DeleteCascade(context.Background(), Deps{Users: users, Agent: ag}, DeleteDeps{}, osTarget(), "api")
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("cascade: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the default cascade waited for user.delete; the REST delete must not block on the OS teardown")
	}
	if users.deleted != "u1" {
		t.Fatal("row not deleted")
	}
	close(ag.block)
	deadline := time.Now().Add(2 * time.Second)
	for !log.has("user.delete") {
		if time.Now().After(deadline) {
			t.Fatal("background OS teardown never ran")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
