package userops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type passwordOwnershipAgent struct {
	inspect string
	calls   []string
	params  []any
}

func (a *passwordOwnershipAgent) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	a.calls = append(a.calls, method)
	a.params = append(a.params, params)
	if method == "user.inspect" {
		return json.RawMessage(a.inspect), nil
	}
	return json.RawMessage(`{}`), nil
}

type passwordOwnershipUsers struct {
	repository.UserRepository
	updates int
	hashes  []string
	uids    []uint32
}

func (u *passwordOwnershipUsers) Update(context.Context, *models.User) error {
	u.updates++
	return nil
}

func (u *passwordOwnershipUsers) SetPasswordHash(_ context.Context, _ string, hash string) error {
	u.hashes = append(u.hashes, hash)
	return nil
}

func (u *passwordOwnershipUsers) SetLinuxUID(_ context.Context, _ string, uid *uint32) error {
	if uid != nil {
		u.uids = append(u.uids, *uid)
	}
	return nil
}

func passwordOwnershipDeps(t *testing.T, inspect string) (Deps, *passwordOwnershipAgent, *passwordOwnershipUsers, *bytes.Buffer) {
	t.Helper()
	agent := &passwordOwnershipAgent{inspect: inspect}
	users := &passwordOwnershipUsers{}
	var logBuf bytes.Buffer
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)
	return Deps{
		Users: users, Agent: agent, BcryptCost: 4,
		KratosClient: kratosclient.NewClient(server.URL, server.URL),
		Log:          slog.New(slog.NewTextHandler(&logBuf, nil)),
	}, agent, users, &logBuf
}

func TestCheckPasswordLength(t *testing.T) {
	for _, tc := range []struct {
		name     string
		password string
		tooLong  bool
	}{
		{"72 ASCII bytes", strings.Repeat("a", 72), false},
		{"73 ASCII bytes", strings.Repeat("a", 73), true},
		{"36 two-byte letters (72 bytes)", strings.Repeat("ש", 36), false},
		{"25 three-byte letters (75 bytes)", strings.Repeat("日", 25), true},
	} {
		err := CheckPasswordLength(tc.password)
		if tc.tooLong != errors.Is(err, ErrPasswordTooLong) {
			t.Errorf("%s: err = %v, want too long = %v", tc.name, err, tc.tooLong)
		}
	}
}

// A password bcrypt cannot hash is the caller's input: Create says so, and
// says it before anything is created.
func TestCreate_PasswordOverBcryptLimitIsRefusedFirst(t *testing.T) {
	name := "tenant1"
	users := &createUsers{}
	agent := &syncAgent{}
	_, err := Create(context.Background(), createDeps(users, agent), CreateInput{
		Email: "t1@example.com", Password: strings.Repeat("p", 73), Username: &name,
	})
	if !errors.Is(err, ErrPasswordTooLong) {
		t.Fatalf("err = %v, want ErrPasswordTooLong", err)
	}
	if users.created != nil {
		t.Fatalf("a user row was created: %+v", users.created)
	}
	if len(agent.methods) != 0 {
		t.Fatalf("agent was called: %v", agent.methods)
	}
}

func TestRotatePassword_PasswordOverBcryptLimitIsRefused(t *testing.T) {
	kid := "kratos-id"
	user := &models.User{ID: "u1", KratosIdentityID: &kid}
	deps := Deps{Users: &createUsers{}, BcryptCost: 4}

	err := RotatePassword(context.Background(), deps, user, strings.Repeat("日", 25))
	if !errors.Is(err, ErrPasswordTooLong) {
		t.Fatalf("75-byte password: err = %v, want ErrPasswordTooLong", err)
	}
	// 72 bytes still hashes; with no Kratos client wired it stops there.
	err = RotatePassword(context.Background(), deps, user, strings.Repeat("a", 72))
	if !errors.Is(err, ErrKratosUnavailable) {
		t.Fatalf("72-byte password: err = %v, want ErrKratosUnavailable (hashed, then no Kratos)", err)
	}
}

func TestRotatePassword_BackfillsVerifiedUIDBeforeOSSync(t *testing.T) {
	deps, agent, users, _ := passwordOwnershipDeps(t, `{"uid":1010,"home":"/home/alice","shell":"/usr/local/bin/jabali-ssh-shell","uid_min":1000}`)
	kid, username := "kratos-id", "alice"
	user := &models.User{ID: "u1", Username: &username, KratosIdentityID: &kid}
	if err := RotatePassword(context.Background(), deps, user, "new-password-123"); err != nil {
		t.Fatalf("RotatePassword: %v", err)
	}
	if user.LinuxUID == nil || *user.LinuxUID != 1010 {
		t.Fatalf("linux_uid=%v, want 1010", user.LinuxUID)
	}
	if len(agent.calls) != 2 || agent.calls[0] != "user.inspect" || agent.calls[1] != "user.password" {
		t.Fatalf("agent calls=%v, want inspect then password", agent.calls)
	}
	passwordParams, ok := agent.params[1].(map[string]any)
	if !ok || passwordParams["expected_uid"] != uint32(1010) {
		t.Fatalf("user.password params=%v, want expected_uid=1010", agent.params[1])
	}
	if len(users.uids) != 1 || users.uids[0] != 1010 || len(users.hashes) != 1 {
		t.Fatalf("uid writes=%v hash writes=%d, want the UID backfill and one hash write", users.uids, len(users.hashes))
	}
	if users.updates != 0 {
		t.Fatalf("full-row updates=%d, want none", users.updates)
	}
}

func TestRotatePassword_UnverifiedAccountSkipsOSSyncWithWarning(t *testing.T) {
	for _, tc := range []struct {
		name    string
		inspect string
	}{
		{"other home", `{"uid":1010,"home":"/var/lib/alice","shell":"/usr/local/bin/jabali-ssh-shell","uid_min":1000}`},
		{"other shell", `{"uid":1010,"home":"/home/alice","shell":"/bin/bash","uid_min":1000}`},
		{"system UID", `{"uid":999,"home":"/home/alice","shell":"/usr/local/bin/jabali-ssh-shell","uid_min":1000}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, agent, _, logBuf := passwordOwnershipDeps(t, tc.inspect)
			kid, username := "kratos-id", "alice"
			user := &models.User{ID: "u1", Username: &username, KratosIdentityID: &kid}
			if err := RotatePassword(context.Background(), deps, user, "new-password-123"); err != nil {
				t.Fatalf("RotatePassword: %v", err)
			}
			if len(agent.calls) != 1 || agent.calls[0] != "user.inspect" {
				t.Fatalf("agent calls=%v, want inspect only", agent.calls)
			}
			if user.LinuxUID != nil {
				t.Fatalf("linux_uid=%v, want nil for unverified account", user.LinuxUID)
			}
			if !strings.Contains(logBuf.String(), "OS password sync skipped") {
				t.Fatalf("missing OS sync warning: %s", logBuf.String())
			}
		})
	}
}

type relockAgent struct {
	passwordOwnershipAgent
	failLock     bool
	failPassword bool
}

func (a *relockAgent) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if method == "user.suspend" && a.failLock {
		a.calls = append(a.calls, method)
		return nil, errors.New("usermod failed")
	}
	if method == "user.password" && a.failPassword {
		a.calls = append(a.calls, method)
		return nil, errors.New("chpasswd failed")
	}
	return a.passwordOwnershipAgent.Call(ctx, method, params)
}

func relockUser(suspended bool) *models.User {
	kid, username, uid := "kratos-id", "alice", uint32(1010)
	return &models.User{ID: "u1", Username: &username, KratosIdentityID: &kid, LinuxUID: &uid, Suspended: suspended}
}

func TestRotatePassword_SuspendedAccountIsLockedAgain(t *testing.T) {
	deps, _, _, _ := passwordOwnershipDeps(t, `{}`)
	agent := &relockAgent{}
	deps.Agent = agent
	if err := RotatePassword(context.Background(), deps, relockUser(true), "new-password-123"); err != nil {
		t.Fatalf("RotatePassword: %v", err)
	}
	if len(agent.calls) != 2 || agent.calls[0] != "user.password" || agent.calls[1] != "user.suspend" {
		t.Fatalf("agent calls=%v, want password then lock", agent.calls)
	}
}

func TestRotatePassword_LockFailureIsAnError(t *testing.T) {
	deps, _, _, _ := passwordOwnershipDeps(t, `{}`)
	deps.Agent = &relockAgent{failLock: true}
	err := RotatePassword(context.Background(), deps, relockUser(true), "new-password-123")
	if !errors.Is(err, ErrAgentRelock) {
		t.Fatalf("err = %v, want ErrAgentRelock", err)
	}
}

func TestRotatePassword_ActiveAccountIsNotLocked(t *testing.T) {
	deps, _, _, _ := passwordOwnershipDeps(t, `{}`)
	agent := &relockAgent{}
	deps.Agent = agent
	if err := RotatePassword(context.Background(), deps, relockUser(false), "new-password-123"); err != nil {
		t.Fatalf("RotatePassword: %v", err)
	}
	if len(agent.calls) != 1 || agent.calls[0] != "user.password" {
		t.Fatalf("agent calls=%v, want only the password call", agent.calls)
	}
}

// A failed password call may still have changed the hash, so a suspended
// account is locked again anyway.
func TestRotatePassword_SuspendedAccountIsLockedAfterAFailedPasswordCall(t *testing.T) {
	deps, _, _, _ := passwordOwnershipDeps(t, `{}`)
	agent := &relockAgent{failPassword: true}
	deps.Agent = agent
	err := RotatePassword(context.Background(), deps, relockUser(true), "new-password-123")
	if !errors.Is(err, ErrAgentPassword) {
		t.Fatalf("err = %v, want ErrAgentPassword", err)
	}
	if len(agent.calls) != 2 || agent.calls[1] != "user.suspend" {
		t.Fatalf("agent calls=%v, want password then lock", agent.calls)
	}
}

// RotatePassword writes the hash column alone: the full-row Update would put a
// stale package or UID back over a newer one.
func TestRotatePassword_WritesOnlyTheHash(t *testing.T) {
	deps, _, users, _ := passwordOwnershipDeps(t, `{"uid":1010,"home":"/home/alice","shell":"/usr/local/bin/jabali-ssh-shell","uid_min":1000}`)
	kid, username, uid := "kratos-id", "alice", uint32(1010)
	user := &models.User{ID: "u1", Username: &username, KratosIdentityID: &kid, LinuxUID: &uid}
	if err := RotatePassword(context.Background(), deps, user, "new-password-123"); err != nil {
		t.Fatalf("RotatePassword: %v", err)
	}
	if len(users.hashes) != 1 || users.hashes[0] != user.PasswordHash || users.updates != 0 {
		t.Fatalf("hash writes=%v updates=%d, want one hash write and no full-row update", users.hashes, users.updates)
	}
}
