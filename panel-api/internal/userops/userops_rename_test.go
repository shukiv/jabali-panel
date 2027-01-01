package userops

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type renameContainments struct {
	repository.AccountContainmentRepository
	row *models.AccountContainment
}

func (r *renameContainments) Get(_ context.Context, _ string) (*models.AccountContainment, error) {
	if r.row != nil {
		return r.row, nil
	}
	return nil, repository.ErrNotFound
}

// --- minimal fakes (embed the interface; only the used methods are real) ---

type renameUsers struct {
	repository.UserRepository
	existing     map[string]*models.User // by username, for FindByUsername
	renamedTo    string
	renameCalled bool
	storedName   string
}

func (f *renameUsers) FindByUsername(_ context.Context, u string) (*models.User, error) {
	if m, ok := f.existing[u]; ok {
		return m, nil
	}
	return nil, repository.ErrNotFound
}
func (f *renameUsers) UpdateUsername(_ context.Context, _ string, username string) error {
	f.renameCalled = true
	f.renamedTo = username
	f.storedName = username
	return nil
}

type renameDomains struct {
	repository.DomainRepository
	rewroteFrom, rewroteTo        string
	aliasUser, aliasFrom, aliasTo string
	rewriteCalled                 bool
}

func (f *renameDomains) RewriteDocRootPrefix(_ context.Context, _ string, oldP, newP string) (int64, error) {
	f.rewriteCalled = true
	f.rewroteFrom, f.rewroteTo = oldP, newP
	return 1, nil
}
func (f *renameDomains) RewriteAliasPrefix(_ context.Context, userID, oldHome, newHome string) (int64, error) {
	f.aliasUser, f.aliasFrom, f.aliasTo = userID, oldHome, newHome
	return 1, nil
}

func (f *renameDomains) ListByUserID(_ context.Context, _ string, _ repository.ListOptions) ([]models.Domain, int64, error) {
	return nil, 0, nil
}

type failOnceRenameDomains struct {
	renameDomains
	fail bool
	path string
}

func (f *failOnceRenameDomains) RewriteDocRootPrefix(ctx context.Context, userID, oldP, newP string) (int64, error) {
	f.rewriteCalled = true
	f.rewroteFrom, f.rewroteTo = oldP, newP
	if f.fail {
		f.fail = false
		return 0, errors.New("rewrite interrupted")
	}
	f.path = newP
	return 1, nil
}

type renameAgent struct {
	called     bool
	lastMethod string
	lastParams map[string]any
	returnErr  error
}

func (a *renameAgent) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	a.called = true
	a.lastMethod = method
	if m, ok := params.(map[string]any); ok {
		a.lastParams = m
	}
	if a.returnErr != nil {
		return nil, a.returnErr
	}
	return json.RawMessage(`{}`), nil
}

type renameFtp struct {
	repository.FtpAccountRepository
	count int64
}

func (f *renameFtp) CountByUserID(_ context.Context, _ string) (int64, error) { return f.count, nil }

type renamePython struct {
	repository.PythonAppRepository
	apps []*models.PythonApp
}

func (f *renamePython) ListByUser(_ context.Context, _ string) ([]*models.PythonApp, error) {
	return f.apps, nil
}

func uidptr(u uint32) *uint32 { return &u }

func baseTarget() *models.User {
	return &models.User{ID: "u1", Username: strptr("alice"), LinuxUID: uidptr(1001)}
}

func TestRenameUser_HappyPath(t *testing.T) {
	users := &renameUsers{existing: map[string]*models.User{}}
	doms := &renameDomains{}
	ag := &renameAgent{}
	d := Deps{Users: users, Domains: doms, Agent: ag}
	rd := RenameDeps{FtpAccounts: &renameFtp{}, PythonApps: &renamePython{}}
	target := baseTarget()

	if err := RenameUser(context.Background(), d, rd, target, "bob"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if !ag.called || ag.lastMethod != "user.rename" {
		t.Fatalf("agent user.rename not called; called=%v method=%q", ag.called, ag.lastMethod)
	}
	if ag.lastParams["old_username"] != "alice" || ag.lastParams["new_username"] != "bob" {
		t.Errorf("agent params wrong: %v", ag.lastParams)
	}
	if !users.renameCalled || users.renamedTo != "bob" {
		t.Errorf("UpdateUsername not applied: called=%v to=%q", users.renameCalled, users.renamedTo)
	}
	if !doms.rewriteCalled || doms.rewroteFrom != "/home/alice" || doms.rewroteTo != "/home/bob" {
		t.Errorf("docroot rewrite wrong: called=%v %q->%q", doms.rewriteCalled, doms.rewroteFrom, doms.rewroteTo)
	}
	if doms.aliasUser != target.ID || doms.aliasFrom != "/home/alice/" || doms.aliasTo != "/home/bob/" {
		t.Errorf("alias rewrite for %q: %q -> %q", doms.aliasUser, doms.aliasFrom, doms.aliasTo)
	}
	if target.Username == nil || *target.Username != "bob" {
		t.Errorf("target.Username not updated: %v", target.Username)
	}
}

func TestRenameUser_Refusals(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Deps, *RenameDeps, **models.User)
		want   string // substring
	}{
		{"name taken", func(d *Deps, _ *RenameDeps, _ **models.User) {
			d.Users.(*renameUsers).existing["bob"] = &models.User{ID: "u2"}
		}, "already taken"},
		{"has ftp subaccounts", func(_ *Deps, rd *RenameDeps, _ **models.User) {
			rd.FtpAccounts.(*renameFtp).count = 3
		}, "FTP/SFTP subaccount"},
		{"has python apps", func(_ *Deps, rd *RenameDeps, _ **models.User) {
			rd.PythonApps.(*renamePython).apps = []*models.PythonApp{{}}
		}, "Python app"},
		{"admin", func(_ *Deps, _ *RenameDeps, tp **models.User) {
			(*tp).IsAdmin = true
		}, "tenant accounts"},
		{"same name", func(_ *Deps, _ *RenameDeps, tp **models.User) {
			(*tp).Username = strptr("bob")
		}, "same as the current"},
		{"no linux_uid", func(_ *Deps, _ *RenameDeps, tp **models.User) {
			(*tp).LinuxUID = nil
		}, "no linux_uid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			users := &renameUsers{existing: map[string]*models.User{}}
			ag := &renameAgent{}
			d := Deps{Users: users, Domains: &renameDomains{}, Agent: ag}
			rd := RenameDeps{FtpAccounts: &renameFtp{}, PythonApps: &renamePython{}}
			target := baseTarget()
			tc.mutate(&d, &rd, &target)

			err := RenameUser(context.Background(), d, rd, target, "bob")
			if err == nil {
				t.Fatalf("expected refusal, got nil")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err.Error(), tc.want)
			}
			if ag.called {
				t.Errorf("agent must NOT be called on a refused rename (box must stay untouched)")
			}
		})
	}
}

func TestRenameUser_AgentFailureStopsBeforeDB(t *testing.T) {
	users := &renameUsers{existing: map[string]*models.User{}}
	ag := &renameAgent{returnErr: errors.New("usermod boom")}
	d := Deps{Users: users, Domains: &renameDomains{}, Agent: ag}
	rd := RenameDeps{FtpAccounts: &renameFtp{}, PythonApps: &renamePython{}}

	if err := RenameUser(context.Background(), d, rd, baseTarget(), "bob"); err == nil {
		t.Fatal("expected agent failure to propagate")
	}
	if users.renameCalled {
		t.Error("DB username must NOT be updated when the agent rename failed")
	}
}

func TestRenameUser_DocrootFailureCanResume(t *testing.T) {
	users := &renameUsers{existing: map[string]*models.User{}, storedName: "alice"}
	doms := &failOnceRenameDomains{fail: true}
	d := Deps{Users: users, Domains: doms, Agent: &renameAgent{}}
	rd := RenameDeps{FtpAccounts: &renameFtp{}, PythonApps: &renamePython{}}
	target := baseTarget()

	if err := RenameUser(context.Background(), d, rd, target, "bob"); err == nil {
		t.Fatal("expected first docroot rewrite to fail")
	}
	// A second command invocation reloads the target from the panel row.
	retryTarget := baseTarget()
	retryTarget.Username = &users.storedName
	if err := RenameUser(context.Background(), d, rd, retryTarget, "bob"); err != nil {
		t.Fatalf("resume rename: %v", err)
	}
	if users.storedName != "bob" || doms.path != "/home/bob" {
		t.Fatalf("resume incomplete: stored username=%q docroot=%q", users.storedName, doms.path)
	}
}

func TestRenameUser_DBArtifactFailureCanResume(t *testing.T) {
	users := &renameUsers{existing: map[string]*models.User{}, storedName: "alice"}
	doms := &renameDomains{}
	agent := &rdbAgent{}
	dbs := &rdbDatabases{rows: []models.Database{{ID: "db1", UserID: "u1", Name: "alice_wp", Engine: "mariadb"}}}
	dus := &rdbDBUsers{rows: []models.DatabaseUser{{ID: "du1", UserID: "u1", Username: "alice_app", Engine: "mariadb"}}, failUpdates: 1}
	grants := &rdbGrants{rows: []models.DatabaseUserGrant{{ID: "g1", DatabaseID: "db1", DatabaseUserID: "du1", Privileges: "ALL"}}}
	d := Deps{Users: users, Domains: doms, Agent: agent}
	rd := RenameDeps{FtpAccounts: &renameFtp{}, PythonApps: &renamePython{}, Databases: dbs, DatabaseUsers: dus, DBUserGrants: grants}
	target := baseTarget()

	if err := RenameUser(context.Background(), d, rd, target, "bob"); err == nil {
		t.Fatal("expected first database-user persist to fail")
	}
	// Reload the row as a fresh command invocation would; it must still be old.
	retryTarget := baseTarget()
	retryTarget.Username = &users.storedName
	if err := RenameUser(context.Background(), d, rd, retryTarget, "bob"); err != nil {
		t.Fatalf("resume rename: %v", err)
	}
	if users.storedName != "bob" || dbs.rows[0].Name != "bob_wp" || dus.rows[0].Username != "bob_app" {
		t.Fatalf("resume left old prefix: username=%q database=%q db-user=%q", users.storedName, dbs.rows[0].Name, dus.rows[0].Username)
	}
	if c := agent.first("db_user.revoke"); c == nil || c.params["db_name"] != "alice_wp" || c.params["db_user_name"] != "bob_app" {
		t.Fatalf("resume did not revoke the stale old-prefix grant: %+v", c)
	}
}

func TestRenameUser_FailureBeforePersistKeepsStoredUsername(t *testing.T) {
	users := &renameUsers{existing: map[string]*models.User{}, storedName: "alice"}
	doms := &failOnceRenameDomains{fail: true}
	d := Deps{Users: users, Domains: doms, Agent: &renameAgent{}}
	rd := RenameDeps{FtpAccounts: &renameFtp{}, PythonApps: &renamePython{}}

	if err := RenameUser(context.Background(), d, rd, baseTarget(), "bob"); err == nil {
		t.Fatal("expected docroot rewrite to fail")
	}
	if users.storedName != "alice" {
		t.Fatalf("username persisted before docroot rewrite completed: %q", users.storedName)
	}
}

// GH #1238 stub.
func (f *renameUsers) UpdateShadowDBUsernames(context.Context, string, *string, *string) error {
	return nil
}

func TestRenameUser_RefusesContainedAccount(t *testing.T) {
	now := time.Now()
	containments := &renameContainments{
		row: &models.AccountContainment{
			UserID: "u1", Reason: "malware", Source: "manual",
			Egress: true, ContainedAt: now, UpdatedAt: now,
		},
	}
	users := &renameUsers{existing: map[string]*models.User{}}
	d := Deps{Users: users, Domains: &renameDomains{}, Agent: &renameAgent{}, AccountContainments: containments}
	rd := RenameDeps{FtpAccounts: &renameFtp{}, PythonApps: &renamePython{}}

	err := RenameUser(context.Background(), d, rd, baseTarget(), "bob")
	if err == nil {
		t.Fatal("expected contained account to be refused")
	}
	if !errors.Is(err, ErrContainedCannotRename) {
		t.Fatalf("expected ErrContainedCannotRename, got %v", err)
	}

	// The agent must not have been called
	if d.Agent.(*renameAgent).called {
		t.Fatal("agent user.rename must not be called for contained account")
	}
}

// cascadeContainmentRepo records all containment operations for the cascade test.
type cascadeContainmentRepo struct {
	repository.AccountContainmentRepository
	row      *models.AccountContainment
	getCalls int
	delCalls int
	upsCalls int
	upsLast  *models.AccountContainment
}

func (r *cascadeContainmentRepo) Get(_ context.Context, _ string) (*models.AccountContainment, error) {
	r.getCalls++
	if r.row != nil {
		return r.row, nil
	}
	return nil, repository.ErrNotFound
}

func (r *cascadeContainmentRepo) Delete(_ context.Context, _ string) error {
	r.delCalls++
	return nil
}

func (r *cascadeContainmentRepo) Upsert(_ context.Context, c *models.AccountContainment) error {
	r.upsCalls++
	r.upsLast = c
	return nil
}

func (r *cascadeContainmentRepo) MergeEffects(_ context.Context, row *models.AccountContainment) (*models.AccountContainment, error) {
	if r.row != nil {
		row.Egress = r.row.Egress || row.Egress
		row.Mail = r.row.Mail || row.Mail
		row.Cron = r.row.Cron || row.Cron
		row.SiteOffline = r.row.SiteOffline || row.SiteOffline
		row.Docker = r.row.Docker || row.Docker
		row.ContainedAt = r.row.ContainedAt
	}
	copy := *row
	r.row = &copy
	return &copy, nil
}

func (r *cascadeContainmentRepo) ClearEffects(_ context.Context, userID string, effects *repository.ClearableEffects) (bool, error) {
	if effects == nil {
		had := r.row != nil
		r.row = nil
		return had, nil
	}
	if r.row == nil {
		return false, nil
	}
	if effects.Egress {
		r.row.Egress = false
	}
	if effects.Cron {
		r.row.Cron = false
	}
	if effects.Mail {
		r.row.Mail = false
	}
	if effects.SiteOffline {
		r.row.SiteOffline = false
	}
	if effects.Docker {
		r.row.Docker = false
	}
	if !r.row.Egress && !r.row.Cron && !r.row.Mail && !r.row.SiteOffline && !r.row.Docker {
		r.row = nil
		return true, nil
	}
	return false, nil
}

func (r *cascadeContainmentRepo) ListAll(_ context.Context) ([]models.AccountContainment, error) {
	return nil, nil
}

// cascadeDeleteUsers records Delete calls.
type cascadeDeleteUsers struct {
	repository.UserRepository
	deletedIDs []string
}

func (u *cascadeDeleteUsers) Delete(_ context.Context, id string) error {
	u.deletedIDs = append(u.deletedIDs, id)
	return nil
}

func (u *cascadeDeleteUsers) Update(_ context.Context, _ *models.User) error { return nil }

// cascadeDeleteFailedUsers deletes nothing and returns an error.
type cascadeDeleteFailedUsers struct {
	repository.UserRepository
	deleteErr error
}

func (u *cascadeDeleteFailedUsers) Delete(_ context.Context, id string) error      { return u.deleteErr }
func (u *cascadeDeleteFailedUsers) Update(_ context.Context, _ *models.User) error { return nil }

// cascadeAgent records methods and can be told to fail a specific one.
type cascadeAgent struct {
	mu       sync.Mutex // the async teardown goroutine calls Call
	calls    []string
	failFor  map[string]error
	teardown func(string) // called when user.delete is attempted (for teardown log)
}

func (a *cascadeAgent) Call(_ context.Context, method string, _ any) (json.RawMessage, error) {
	a.mu.Lock()
	a.calls = append(a.calls, method)
	a.mu.Unlock()
	if a.teardown != nil && method == "user.delete" {
		a.teardown(method)
	}
	if err, ok := a.failFor[method]; ok {
		return nil, err
	}
	return json.RawMessage(`{}`), nil
}

// calledMethod reports whether method is in calls.
func calledMethod(calls []string, method string) bool {
	for _, c := range calls {
		if c == method {
			return true
		}
	}
	return false
}

// snapshot returns a copy of the methods called so far.
func (a *cascadeAgent) snapshot() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.calls...)
}

type cascadeTeardowns struct {
	repository.UserTeardownRepository
	mu                    sync.Mutex
	deleteAndEnsureCalled bool
	contain               *repository.TeardownContainment
	events                []string
	// closeOnDelete: the tombstone Delete is the goroutine's last step (an
	// uncontained delete); otherwise the test closes done from the last step
	// it expects (the Apply of a contained one), and MarkAttempt always does.
	closeOnDelete bool
	doneOnce      sync.Once
	done          chan struct{}
}

func (r *cascadeTeardowns) finish() {
	if r.done != nil {
		r.doneOnce.Do(func() { close(r.done) })
	}
}

func (r *cascadeTeardowns) event(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, name)
}

func (r *cascadeTeardowns) eventList() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events...)
}

// waitDone waits for the async teardown goroutine to finish.
func (r *cascadeTeardowns) waitDone(t *testing.T) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Fatal("async teardown goroutine never finished")
	}
}

func (r *cascadeTeardowns) DeleteUserAndEnsure(_ context.Context, _, _ string, _ uint32, c *repository.TeardownContainment) error {
	r.mu.Lock()
	r.deleteAndEnsureCalled = true
	r.contain = c
	r.mu.Unlock()
	return nil
}

func (r *cascadeTeardowns) Delete(_ context.Context, _ string) error {
	r.event("tombstone_delete")
	if r.closeOnDelete {
		r.finish()
	}
	return nil
}
func (r *cascadeTeardowns) MarkAttempt(_ context.Context, _ string, _ string) error {
	r.event("mark_attempt")
	r.finish()
	return nil
}

func TestDeleteCascade_SyncContained_TeardownFailKeepsRowAndNoApply(t *testing.T) {
	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	contRepo := &cascadeContainmentRepo{
		row: &models.AccountContainment{
			UserID: "u1", Reason: "malware", Source: "auto",
			Egress: true, Mail: true, ContainedAt: now, UpdatedAt: now,
		},
	}
	applyCalls := 0
	agent := &cascadeAgent{
		failFor: map[string]error{"user.delete": errors.New("agent refused")},
	}

	target := &models.User{
		ID: "u1", Username: strptr("testuser"), LinuxUID: uidptr(1001),
	}
	delUsers := &cascadeDeleteUsers{}

	err := DeleteCascade(context.Background(), Deps{
		Users:               delUsers,
		Agent:               agent,
		AccountContainments: contRepo,
		ApplyContainment: func(ctx context.Context) []string {
			applyCalls++
			return nil
		},
	}, DeleteDeps{SyncOSTeardown: true}, target, "admin-actor")

	var osErr *OSTeardownError
	if !errors.As(err, &osErr) {
		t.Fatalf("expected OSTeardownError, got %v", err)
	}
	if contRepo.getCalls < 1 {
		t.Fatal("Get was never called")
	}
	if contRepo.delCalls > 0 {
		t.Fatal("Delete must not be called — row stays untouched")
	}
	if contRepo.upsCalls > 0 {
		t.Fatal("row must not be restored — it was never deleted")
	}
	if applyCalls > 0 {
		t.Fatalf("Apply must NOT run when user.delete fails, got %d calls", applyCalls)
	}
	if len(delUsers.deletedIDs) > 0 {
		t.Fatal("user row must not be deleted when teardown fails")
	}
}

func TestDeleteCascade_SyncContained_TeardownSuccessDeletesRowAndApplies(t *testing.T) {
	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	contRepo := &cascadeContainmentRepo{
		row: &models.AccountContainment{
			UserID: "u1", Reason: "malware", Source: "auto",
			Egress: true, Mail: true, ContainedAt: now, UpdatedAt: now,
		},
	}
	applyCalls := 0
	agent := &cascadeAgent{} // no failures

	target := &models.User{
		ID: "u1", Username: strptr("testuser"), LinuxUID: uidptr(1001),
	}
	delUsers := &cascadeDeleteUsers{}

	err := DeleteCascade(context.Background(), Deps{
		Users:               delUsers,
		Agent:               agent,
		AccountContainments: contRepo,
		ApplyContainment: func(ctx context.Context) []string {
			applyCalls++
			return nil
		},
	}, DeleteDeps{SyncOSTeardown: true}, target, "admin-actor")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(delUsers.deletedIDs) != 1 || delUsers.deletedIDs[0] != "u1" {
		t.Fatalf("user row must be deleted: %v", delUsers.deletedIDs)
	}
	if contRepo.getCalls < 1 {
		t.Fatal("Get was never called")
	}
	if contRepo.delCalls > 0 {
		t.Fatal("row must not be explicitly deleted — FK cascade handles it")
	}
	if applyCalls != 1 {
		t.Fatalf("Apply must run once after row delete, got %d calls", applyCalls)
	}
}

func TestDeleteCascade_AsyncContained_ApplyInsideGoroutineAfterTeardown(t *testing.T) {
	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	contRepo := &cascadeContainmentRepo{
		row: &models.AccountContainment{
			UserID: "u1", Reason: "malware", Source: "auto",
			Egress: true, Mail: true, ContainedAt: now, UpdatedAt: now,
		},
	}
	var applyCalls int
	var applyMu sync.Mutex
	teardowns := &cascadeTeardowns{done: make(chan struct{})}
	applyDone := make(chan struct{})
	var deleteSeen bool

	target := &models.User{
		ID: "u1", Username: strptr("testuser"), LinuxUID: uidptr(1001),
	}
	delUsers := &cascadeDeleteUsers{}
	agent := &cascadeAgent{} // no failures

	err := DeleteCascade(context.Background(), Deps{
		Domains:             &cascadeDomains{},
		WebDomainAliases:    &cascadeAliases{},
		Users:               delUsers,
		Agent:               agent,
		AccountContainments: contRepo,
		ApplyContainment: func(ctx context.Context) []string {
			applyMu.Lock()
			applyCalls++
			deleteSeen = calledMethod(agent.snapshot(), "user.delete")
			applyMu.Unlock()
			teardowns.event("apply")
			close(applyDone)
			teardowns.finish() // Apply is the goroutine's last step for a contained user
			return nil
		},
		UserTeardowns: teardowns,
	}, DeleteDeps{SyncOSTeardown: false}, target, "admin-actor")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !teardowns.deleteAndEnsureCalled {
		t.Fatal("DeleteUserAndEnsure should be called")
	}
	teardowns.waitDone(t)
	select {
	case <-applyDone:
	default:
		t.Fatal("ApplyContainment never ran inside the goroutine")
	}
	applyMu.Lock()
	c, seen := applyCalls, deleteSeen
	applyMu.Unlock()
	if c != 1 {
		t.Fatalf("Apply must run exactly once after async OS teardown succeeds, got %d calls", c)
	}
	if !seen {
		t.Fatal("Apply ran before user.delete: the account must stay contained until it is gone")
	}
	// The tombstone is deleted first, so the apply already drops the account
	// from the lists; the other order leaves it contained until the next pass.
	if ev := teardowns.eventList(); len(ev) != 2 || ev[0] != "tombstone_delete" || ev[1] != "apply" {
		t.Fatalf("goroutine order = %v, want [tombstone_delete apply]", ev)
	}
}

func TestDeleteCascade_AsyncContained_TeardownFailNoApply(t *testing.T) {
	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	contRepo := &cascadeContainmentRepo{
		row: &models.AccountContainment{
			UserID: "u1", Reason: "malware", Source: "auto",
			Egress: true, Mail: true, ContainedAt: now, UpdatedAt: now,
		},
	}
	var applyCalls int
	var applyMu sync.Mutex
	teardowns := &cascadeTeardowns{done: make(chan struct{})}

	target := &models.User{
		ID: "u1", Username: strptr("testuser"), LinuxUID: uidptr(1001),
	}
	delUsers := &cascadeDeleteUsers{}
	agent := &cascadeAgent{
		failFor: map[string]error{"user.delete": errors.New("teardown failed")},
	}

	err := DeleteCascade(context.Background(), Deps{
		Domains:             &cascadeDomains{},
		WebDomainAliases:    &cascadeAliases{},
		Users:               delUsers,
		Agent:               agent,
		AccountContainments: contRepo,
		ApplyContainment: func(ctx context.Context) []string {
			applyMu.Lock()
			applyCalls++
			applyMu.Unlock()
			return nil
		},
		UserTeardowns: teardowns,
	}, DeleteDeps{SyncOSTeardown: false}, target, "admin-actor")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !teardowns.deleteAndEnsureCalled {
		t.Fatal("DeleteUserAndEnsure should be called")
	}
	// The goroutine's last step (MarkAttempt) closes done: no Apply can follow.
	teardowns.waitDone(t)
	if !calledMethod(agent.snapshot(), "user.delete") {
		t.Fatal("the async teardown never called user.delete")
	}
	applyMu.Lock()
	c := applyCalls
	applyMu.Unlock()
	if c > 0 {
		t.Fatalf("Apply must NOT run when async teardown fails, got %d calls", c)
	}
}

func TestDeleteCascade_AsyncUncontainedNoApply(t *testing.T) {
	contRepo := &cascadeContainmentRepo{} // no row — not contained
	applyCalls := 0
	teardowns := &cascadeTeardowns{done: make(chan struct{}), closeOnDelete: true}

	target := &models.User{
		ID: "u1", Username: strptr("testuser"), LinuxUID: uidptr(1001),
	}
	delUsers := &cascadeDeleteUsers{}
	agent := &cascadeAgent{} // no failures

	err := DeleteCascade(context.Background(), Deps{
		Users:               delUsers,
		Agent:               agent,
		AccountContainments: contRepo,
		ApplyContainment: func(ctx context.Context) []string {
			applyCalls++
			return nil
		},
		UserTeardowns: teardowns,
	}, DeleteDeps{SyncOSTeardown: false}, target, "admin-actor")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !teardowns.deleteAndEnsureCalled {
		t.Fatal("DeleteUserAndEnsure should be called")
	}
	if contRepo.getCalls != 1 {
		t.Fatalf("async path must Get the containment row even for uncontained, got %d calls", contRepo.getCalls)
	}
	teardowns.waitDone(t)
	if teardowns.contain != nil {
		t.Fatalf("an uncontained delete must pass a nil containment, got %+v", teardowns.contain)
	}
	if applyCalls != 0 {
		t.Fatalf("ApplyContainment must NOT run for uncontained user, got %d calls", applyCalls)
	}
}

// fakes for the tombstone-carrying delete tests

type cascadeDomains struct {
	repository.DomainRepository
	mu    sync.Mutex
	calls int
	list  []models.Domain
	err   error
	total int64 // when set, reported as the total instead of len(list)
}

// ListByUserID returns the domains on the first call (the name collection at
// the top of the delete) and none after, so the domain cascade has nothing to
// delete.
func (d *cascadeDomains) ListByUserID(_ context.Context, _ string, _ repository.ListOptions) ([]models.Domain, int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	if d.err != nil {
		return nil, 0, d.err
	}
	if d.calls > 1 {
		return nil, 0, nil
	}
	if d.total != 0 {
		return d.list, d.total, nil
	}
	return d.list, int64(len(d.list)), nil
}

type cascadeAliases struct {
	repository.WebDomainAliasRepository
	byDomain map[string][]string
}

func (a *cascadeAliases) ListHostnamesByDomainID(_ context.Context, id string) ([]string, error) {
	return a.byDomain[id], nil
}

func runAsyncContainedDelete(t *testing.T, row *models.AccountContainment, getErr error, d Deps) (*cascadeTeardowns, *cascadeAgent, error) {
	t.Helper()
	teardowns := &cascadeTeardowns{done: make(chan struct{})}
	agent := &cascadeAgent{}
	d.Users = &cascadeDeleteUsers{}
	d.Agent = agent
	d.UserTeardowns = teardowns
	if getErr != nil {
		d.AccountContainments = &cascadeContainmentErrRepo{err: getErr}
	} else {
		d.AccountContainments = &cascadeContainmentRepo{row: row}
	}
	d.ApplyContainment = func(context.Context) []string { teardowns.finish(); return nil }
	target := &models.User{ID: "u1", Username: strptr("testuser"), LinuxUID: uidptr(1001)}
	err := DeleteCascade(context.Background(), d, DeleteDeps{SyncOSTeardown: false}, target, "admin-actor")
	return teardowns, agent, err
}

type cascadeContainmentErrRepo struct {
	repository.AccountContainmentRepository
	err error
}

func (r *cascadeContainmentErrRepo) Get(context.Context, string) (*models.AccountContainment, error) {
	return nil, r.err
}

func TestDeleteCascade_AsyncContained_TombstoneCarriesEgressAndMailNames(t *testing.T) {
	row := &models.AccountContainment{UserID: "u1", Reason: "malware", Source: "auto", Egress: true, Mail: true}
	teardowns, _, err := runAsyncContainedDelete(t, row, nil, Deps{
		Domains:          &cascadeDomains{list: []models.Domain{{ID: "d1", Name: "Shop.Example.com"}}},
		WebDomainAliases: &cascadeAliases{byDomain: map[string][]string{"d1": {"www.shop.example.com"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	teardowns.waitDone(t)
	c := teardowns.contain
	if c == nil || !c.Egress {
		t.Fatalf("tombstone containment = %+v, want egress", c)
	}
	want := []string{"shop.example.com", "www.shop.example.com"}
	if !reflect.DeepEqual(c.MailDomains, want) {
		t.Fatalf("tombstone mail names = %v, want %v", c.MailDomains, want)
	}
}

func TestDeleteCascade_AsyncContained_MailNameFailureAbortsBeforeAnyChange(t *testing.T) {
	row := &models.AccountContainment{UserID: "u1", Reason: "malware", Source: "auto", Egress: true, Mail: true}
	teardowns, agent, err := runAsyncContainedDelete(t, row, nil, Deps{
		Domains:          &cascadeDomains{err: errors.New("db down")},
		WebDomainAliases: &cascadeAliases{},
	})
	if !errors.Is(err, ErrInternal) || !strings.Contains(err.Error(), "could not record the contained mail domains; retry the delete") {
		t.Fatalf("err = %v", err)
	}
	if teardowns.deleteAndEnsureCalled || len(agent.snapshot()) != 0 {
		t.Fatalf("the delete changed something: tombstone=%v agent=%v", teardowns.deleteAndEnsureCalled, agent.snapshot())
	}
}

func TestDeleteCascade_AsyncContained_TooManyMailNamesSaysHowToGetOut(t *testing.T) {
	row := &models.AccountContainment{UserID: "u1", Reason: "malware", Source: "auto", Mail: true}
	big := &cascadeDomains{list: make([]models.Domain, 1)}
	big.total = containops.MaxMailNames + 1
	teardowns, agent, err := runAsyncContainedDelete(t, row, nil, Deps{Domains: big, WebDomainAliases: &cascadeAliases{}})
	if !errors.Is(err, ErrInternal) || !strings.Contains(err.Error(), "release its mail containment first, then delete") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "retry the delete") {
		t.Fatalf("a retry cannot fix this: %v", err)
	}
	if teardowns.deleteAndEnsureCalled || len(agent.snapshot()) != 0 {
		t.Fatalf("the delete changed something: tombstone=%v agent=%v", teardowns.deleteAndEnsureCalled, agent.snapshot())
	}
}

func TestDeleteCascade_AsyncContained_MailWithoutAliasRepoAborts(t *testing.T) {
	row := &models.AccountContainment{UserID: "u1", Reason: "malware", Source: "auto", Mail: true}
	teardowns, _, err := runAsyncContainedDelete(t, row, nil, Deps{Domains: &cascadeDomains{}})
	if err == nil || teardowns.deleteAndEnsureCalled {
		t.Fatalf("a delete without the alias repository must stop, err=%v tombstone=%v", err, teardowns.deleteAndEnsureCalled)
	}
}

func TestDeleteCascade_AsyncContained_UnreadableRowCountsAsContainedEgress(t *testing.T) {
	teardowns, _, err := runAsyncContainedDelete(t, nil, errors.New("db down"), Deps{})
	if err != nil {
		t.Fatal(err)
	}
	teardowns.waitDone(t)
	if c := teardowns.contain; c == nil || !c.Egress || len(c.MailDomains) != 0 {
		t.Fatalf("tombstone containment = %+v, want egress and no mail names", c)
	}
}

func TestRenameUser_PoolShapedNames(t *testing.T) {
	shaped := "a-s01hz3x5k7m9n2p4q6r8s0t1v2w"
	ag := &renameAgent{}
	d := Deps{Users: &renameUsers{existing: map[string]*models.User{}}, Domains: &renameDomains{}, Agent: ag}
	rd := RenameDeps{FtpAccounts: &renameFtp{}, PythonApps: &renamePython{}}
	err := RenameUser(context.Background(), d, rd, baseTarget(), shaped)
	if !errors.Is(err, ErrReservedPoolSuffix) || ag.called {
		t.Fatalf("new pool-shaped name: err=%v called=%v, want refusal before the agent", err, ag.called)
	}
	// An account that already has such a name can be renamed away.
	old := baseTarget()
	old.Username = strptr(shaped)
	if err := RenameUser(context.Background(), d, rd, old, "bob"); err != nil {
		t.Fatalf("rename away from a pool-shaped name: %v", err)
	}
}

// A rename must hold the same name rules as account creation: reserved
// server names are refused before the agent or the database is touched.
func TestRenameUser_RefusesReservedNames(t *testing.T) {
	for _, name := range []string{"pma", "docker", "jabalix", "staff"} {
		t.Run(name, func(t *testing.T) {
			users := &renameUsers{existing: map[string]*models.User{}}
			doms := &renameDomains{}
			ag := &renameAgent{}
			d := Deps{Users: users, Domains: doms, Agent: ag}
			rd := RenameDeps{FtpAccounts: &renameFtp{}, PythonApps: &renamePython{}}
			target := baseTarget()

			err := RenameUser(context.Background(), d, rd, target, name)
			if !errors.Is(err, ErrInvalidUsername) {
				t.Fatalf("err = %v, want ErrInvalidUsername", err)
			}
			if ag.called || users.renameCalled || doms.rewriteCalled {
				t.Errorf("refused rename must not write: agent=%v user=%v docroots=%v", ag.called, users.renameCalled, doms.rewriteCalled)
			}
			if target.Username == nil || *target.Username != "alice" {
				t.Errorf("row changed: %v", target.Username)
			}
		})
	}
}
