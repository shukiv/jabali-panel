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
	log     *osTeardownLog
	delay   time.Duration
	err     error
	block   chan struct{} // when set, user.delete waits for it
	timeout time.Duration
}

func (a *osTeardownAgent) Call(ctx context.Context, method string, _ any) (json.RawMessage, error) {
	if method != "user.delete" {
		return json.RawMessage(`{}`), nil
	}
	if deadline, ok := ctx.Deadline(); ok {
		a.timeout = time.Until(deadline)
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

func (u *osTeardownUsers) SetLinuxUID(context.Context, string, *uint32) error { return nil }

type inspectOwnershipAgent struct{ response string }

type rootCronCleanupAgent struct {
	log    *osTeardownLog
	failID string
}

func (a *rootCronCleanupAgent) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	if method == "cron.remove" {
		p := params.(map[string]any)
		id := p["job_id"].(string)
		a.log.add("cron:" + id)
		if id == a.failID {
			return nil, errors.New("remove failed")
		}
	}
	if method == "user.delete" {
		a.log.add("user.delete")
	}
	return json.RawMessage(`{}`), nil
}

type rootCronCleanupRepo struct {
	repository.CronJobRepository
	jobs []*models.CronJob
}

func (r *rootCronCleanupRepo) ListByUserID(context.Context, string) ([]*models.CronJob, error) {
	return r.jobs, nil
}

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

type fakeUserTeardowns struct {
	mu         sync.Mutex
	log        *osTeardownLog
	deleted    []string
	attemptErr string
	deleteErr  error
}

func (f *fakeUserTeardowns) DeleteUserAndEnsure(_ context.Context, id, username string, _ uint32, _ *repository.TeardownContainment) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.log.add("row")
	return nil
}
func (f *fakeUserTeardowns) List(context.Context) ([]models.UserTeardown, error) { return nil, nil }
func (f *fakeUserTeardowns) Delete(_ context.Context, username string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, username)
	return nil
}
func (f *fakeUserTeardowns) MarkAttempt(_ context.Context, _, err string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attemptErr = err
	return nil
}
func (f *fakeUserTeardowns) deletedNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deleted...)
}

func osTarget() *models.User {
	uid := uint32(1001)
	return &models.User{ID: "u1", Username: strptr("alice"), LinuxUID: &uid}
}

func TestDeleteCascadeRemovesAllAdminRootJobsBeforeRowAndAbortsOnFailure(t *testing.T) {
	for _, fail := range []string{"", "job2"} {
		t.Run("failure="+fail, func(t *testing.T) {
			log := &osTeardownLog{}
			target := osTarget()
			target.IsAdmin = true
			ag := &rootCronCleanupAgent{log: log, failID: fail}
			users := &osTeardownUsers{log: log}
			dd := DeleteDeps{CronJobs: &rootCronCleanupRepo{jobs: []*models.CronJob{{ID: "job1", RunAsRoot: true}, {ID: "job2", RunAsRoot: true}}}, SyncOSTeardown: true}
			err := DeleteCascade(context.Background(), Deps{Users: users, Agent: ag}, dd, target, "test")
			steps := log.snapshot()
			if fail != "" {
				var ce *CronCleanupError
				if !errors.As(err, &ce) || users.deleted != "" {
					t.Fatalf("err=%v deleted=%q steps=%v", err, users.deleted, steps)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(steps) < 3 || steps[0] != "cron:job1" || steps[1] != "cron:job2" || steps[len(steps)-1] != "row" {
				t.Fatalf("steps=%v", steps)
			}
		})
	}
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
		done <- DeleteCascade(context.Background(), Deps{Users: users, Agent: ag, UserTeardowns: &fakeUserTeardowns{log: log}}, DeleteDeps{}, osTarget(), "api")
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("cascade: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the default cascade waited for user.delete; the REST delete must not block on the OS teardown")
	}
	if !log.has("row") {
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

func TestDeleteCascade_AsyncTeardownQueuesAtomicallyAndDeletesTombstoneOnSuccess(t *testing.T) {
	log := &osTeardownLog{}
	ag := &osTeardownAgent{log: log}
	tombs := &fakeUserTeardowns{log: log}
	err := DeleteCascade(context.Background(), Deps{Users: &osTeardownUsers{log: log}, Agent: ag, UserTeardowns: tombs}, DeleteDeps{}, osTarget(), "api")
	if err != nil {
		t.Fatalf("cascade: %v", err)
	}
	deadline := time.Now().Add(time.Second)
	for len(tombs.deletedNames()) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := tombs.deletedNames(); len(got) != 1 || got[0] != "alice" {
		t.Fatalf("tombstones deleted=%v", got)
	}
	if ag.timeout < 9*time.Minute {
		t.Fatalf("teardown timeout %s, want 10 minutes", ag.timeout)
	}
}

func TestDeleteCascade_AsyncTeardownTransactionFailureDoesNotStartAgent(t *testing.T) {
	log := &osTeardownLog{}
	ag := &osTeardownAgent{log: log}
	tombs := &fakeUserTeardowns{log: log, deleteErr: errors.New("commit failed")}
	err := DeleteCascade(context.Background(), Deps{Users: &osTeardownUsers{log: log}, Agent: ag, UserTeardowns: tombs}, DeleteDeps{}, osTarget(), "api")
	if err == nil {
		t.Fatal("expected atomic delete failure")
	}
	time.Sleep(20 * time.Millisecond)
	if log.has("user.delete") {
		t.Fatal("agent teardown ran after transaction failed")
	}
}
