package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type userTeardownRepoFake struct {
	mu       sync.Mutex
	rows     []models.UserTeardown
	deleted  []string
	attempts []string
	listErr  error
}

func (f *userTeardownRepoFake) DeleteUserAndEnsure(context.Context, string, string, uint32, *repository.TeardownContainment) error {
	return nil
}
func (f *userTeardownRepoFake) List(context.Context) ([]models.UserTeardown, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]models.UserTeardown(nil), f.rows...), nil
}
func (f *userTeardownRepoFake) Delete(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, name)
	for i, row := range f.rows {
		if row.Username == name {
			f.rows = append(f.rows[:i:i], f.rows[i+1:]...)
			break
		}
	}
	return nil
}
func (f *userTeardownRepoFake) MarkAttempt(_ context.Context, name, err string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attempts = append(f.attempts, name+":"+err)
	return nil
}

type userTeardownAgentFake struct {
	mu      sync.Mutex
	calls   int
	err     error
	entered chan struct{}
	release chan struct{}
}

func (f *userTeardownAgentFake) Call(ctx context.Context, method string, _ any) (json.RawMessage, error) {
	if method == "user.delete" {
		f.mu.Lock()
		f.calls++
		f.mu.Unlock()
		if f.entered != nil {
			select {
			case f.entered <- struct{}{}:
			default:
			}
		}
		if f.release != nil {
			select {
			case <-f.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return nil, f.err
	}
	return json.RawMessage(`{}`), nil
}
func (f *userTeardownAgentFake) callCount() int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls }

func newUserTeardownReconciler(ag *userTeardownAgentFake, tombs *userTeardownRepoFake, users ...*models.User) *Reconciler {
	byID := map[string]*models.User{}
	for _, u := range users {
		byID[u.ID] = u
	}
	return New(&fakeDomainRepo{}, &fakeUserRepo{users: byID}, ag, slog.New(slog.NewTextHandler(io.Discard, nil)), Config{}).WithUserTeardowns(tombs)
}

func waitTeardown(t *testing.T, done func() bool) {
	t.Helper()
	until := time.Now().Add(time.Second)
	for !done() && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if !done() {
		t.Fatal("user teardown did not finish")
	}
}

func TestProcessUserTeardownsSuccessDeletesTombstone(t *testing.T) {
	tombs := &userTeardownRepoFake{rows: []models.UserTeardown{{Username: "alice", LinuxUID: 1001}}}
	ag := &userTeardownAgentFake{}
	r := newUserTeardownReconciler(ag, tombs)
	r.processUserTeardowns(context.Background())
	waitTeardown(t, func() bool { tombs.mu.Lock(); defer tombs.mu.Unlock(); return len(tombs.deleted) == 1 })
	if ag.callCount() != 1 {
		t.Fatalf("calls=%d", ag.callCount())
	}
}

func TestProcessUserTeardownsLiveUsernameDropsWithoutAgent(t *testing.T) {
	tombs := &userTeardownRepoFake{rows: []models.UserTeardown{{Username: "alice", LinuxUID: 1001}}}
	ag := &userTeardownAgentFake{}
	other := uint32(2002)
	u := &models.User{ID: "u1", Username: strptr("alice"), LinuxUID: &other}
	r := newUserTeardownReconciler(ag, tombs, u)
	r.processUserTeardowns(context.Background())
	if ag.callCount() != 0 || len(tombs.deleted) != 1 {
		t.Fatalf("calls=%d deleted=%v", ag.callCount(), tombs.deleted)
	}
}

func TestProcessUserTeardownsRefusalDropsTombstone(t *testing.T) {
	tombs := &userTeardownRepoFake{rows: []models.UserTeardown{{Username: "alice", LinuxUID: 1001}}}
	ag := &userTeardownAgentFake{err: &agentwire.AgentError{Code: agentwire.CodePermissionDenied, Message: "uid mismatch"}}
	r := newUserTeardownReconciler(ag, tombs)
	r.processUserTeardowns(context.Background())
	waitTeardown(t, func() bool { tombs.mu.Lock(); defer tombs.mu.Unlock(); return len(tombs.deleted) == 1 })
	if len(tombs.attempts) != 0 {
		t.Fatalf("refusal marked retry: %v", tombs.attempts)
	}
}

func TestProcessUserTeardownsOtherFailureRecordsAttempt(t *testing.T) {
	tombs := &userTeardownRepoFake{rows: []models.UserTeardown{{Username: "alice", LinuxUID: 1001}}}
	ag := &userTeardownAgentFake{err: errors.New("agent unavailable")}
	r := newUserTeardownReconciler(ag, tombs)
	r.processUserTeardowns(context.Background())
	waitTeardown(t, func() bool { tombs.mu.Lock(); defer tombs.mu.Unlock(); return len(tombs.attempts) == 1 })
	if tombs.deleted != nil {
		t.Fatalf("failed teardown deleted tombstone: %v", tombs.deleted)
	}
}

func TestProcessUserTeardownsOnlyOneInflight(t *testing.T) {
	tombs := &userTeardownRepoFake{rows: []models.UserTeardown{{Username: "alice", LinuxUID: 1001}}}
	ag := &userTeardownAgentFake{entered: make(chan struct{}, 1), release: make(chan struct{})}
	r := newUserTeardownReconciler(ag, tombs)
	r.processUserTeardowns(context.Background())
	<-ag.entered
	r.processUserTeardowns(context.Background())
	if ag.callCount() != 1 {
		t.Fatalf("calls while in flight=%d", ag.callCount())
	}
	close(ag.release)
	waitTeardown(t, func() bool { tombs.mu.Lock(); defer tombs.mu.Unlock(); return len(tombs.deleted) == 1 })
}

var _ repository.UserTeardownRepository = (*userTeardownRepoFake)(nil)

func TestProcessUserTeardownsLiveUsernameWithoutUIDKeepsTombstone(t *testing.T) {
	tombs := &userTeardownRepoFake{rows: []models.UserTeardown{{Username: "alice", LinuxUID: 1001, ContainEgress: true}}}
	ag := &userTeardownAgentFake{}
	r := newUserTeardownReconciler(ag, tombs, &models.User{ID: "u1", Username: strptr("alice")})
	r.processUserTeardowns(context.Background())
	rows, _ := tombs.List(context.Background())
	if len(rows) != 1 || len(tombs.deleted) != 0 || ag.callCount() != 0 {
		t.Fatalf("rows=%v deleted=%v calls=%d", rows, tombs.deleted, ag.callCount())
	}
}

func TestProcessUserTeardownsLiveUsernameSameUIDKeepsTombstone(t *testing.T) {
	tombs := &userTeardownRepoFake{rows: []models.UserTeardown{{Username: "alice", LinuxUID: 1001, ContainEgress: true}}}
	ag := &userTeardownAgentFake{}
	same := uint32(1001)
	r := newUserTeardownReconciler(ag, tombs, &models.User{ID: "u1", Username: strptr("alice"), LinuxUID: &same})
	r.processUserTeardowns(context.Background())
	rows, _ := tombs.List(context.Background())
	if len(rows) != 1 || len(tombs.deleted) != 0 || ag.callCount() != 0 {
		t.Fatalf("rows=%v deleted=%v calls=%d", rows, tombs.deleted, ag.callCount())
	}
}

func TestProcessUserTeardownsLiveUsernameOtherUIDDropsTombstone(t *testing.T) {
	tombs := &userTeardownRepoFake{rows: []models.UserTeardown{{Username: "alice", LinuxUID: 1001, ContainEgress: true}}}
	ag := &userTeardownAgentFake{}
	other := uint32(2002)
	r := newUserTeardownReconciler(ag, tombs, &models.User{ID: "u1", Username: strptr("alice"), LinuxUID: &other})
	r.processUserTeardowns(context.Background())
	rows, _ := tombs.List(context.Background())
	if len(rows) != 0 || len(tombs.deleted) != 1 || ag.callCount() != 0 {
		t.Fatalf("rows=%v deleted=%v calls=%d", rows, tombs.deleted, ag.callCount())
	}
}

func TestProcessUserTeardownsRefusalKeepsContainedTombstone(t *testing.T) {
	for name, row := range map[string]models.UserTeardown{
		"egress": {Username: "alice", LinuxUID: 1001, ContainEgress: true},
		"mail":   {Username: "alice", LinuxUID: 1001, ContainMailDomains: []string{"a.example"}},
	} {
		t.Run(name, func(t *testing.T) {
			tombs := &userTeardownRepoFake{rows: []models.UserTeardown{row}}
			ag := &userTeardownAgentFake{err: &agentwire.AgentError{Code: agentwire.CodePermissionDenied, Message: "uid mismatch"}}
			r := newUserTeardownReconciler(ag, tombs)
			r.processUserTeardowns(context.Background())
			waitTeardown(t, func() bool { tombs.mu.Lock(); defer tombs.mu.Unlock(); return len(tombs.attempts) == 1 })
			rows, _ := tombs.List(context.Background())
			if len(rows) != 1 || len(tombs.deleted) != 0 {
				t.Fatalf("contained tombstone dropped: rows=%v deleted=%v", rows, tombs.deleted)
			}
		})
	}
}
