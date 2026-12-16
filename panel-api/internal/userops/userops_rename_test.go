package userops

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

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
	rewroteFrom, rewroteTo string
	rewriteCalled          bool
}

func (f *renameDomains) RewriteDocRootPrefix(_ context.Context, _ string, oldP, newP string) (int64, error) {
	f.rewriteCalled = true
	f.rewroteFrom, f.rewroteTo = oldP, newP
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
