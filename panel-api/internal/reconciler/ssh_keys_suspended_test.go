package reconciler

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestDesiredSSHFullHash_SuspendedChangesHash(t *testing.T) {
	uid := uint32(1001)
	a := desiredSSHFullHash("shop", false, false, "", nil, &uid, false)
	b := desiredSSHFullHash("shop", false, false, "", nil, &uid, true)
	if a == b {
		t.Fatal("suspending a user must change the state hash so the next tick re-applies")
	}
}

func suspendedReconcile(t *testing.T, suspended bool, ag *fakeAgent) error {
	t.Helper()
	uname := "shop"
	pkgID := "pkg1"
	users := &ftpUsersRepo{byID: map[string]*models.User{
		"u1": {ID: "u1", Username: &uname, PackageID: &pkgID, Suspended: suspended},
	}}
	r := New(nil, users, ag, slog.Default(), Config{})
	r.WithSSHKeys(homeModeSSHKeysRepo{})
	r.WithPackages(&homeModePkgRepo{pkg: &models.HostingPackage{ID: pkgID}})
	return r.ReconcileSSHKeysForUser(context.Background(), "u1")
}

func methodIndex(ag *fakeAgent, method string) int {
	for i, c := range ag.calls {
		if c.method == method {
			return i
		}
	}
	return -1
}

func TestSSHSuspended_JoinsBeforeSFTPGroup(t *testing.T) {
	ag := &fakeAgent{resultByMethod: map[string]json.RawMessage{}}
	if err := suspendedReconcile(t, true, ag); err != nil {
		t.Fatal(err)
	}
	join, sftp := methodIndex(ag, "ssh.user.join_suspended_group"), methodIndex(ag, "ssh.user.join_sftp_group")
	if join < 0 || sftp < 0 || join > sftp {
		t.Fatalf("suspended user: join_suspended_group at %d must come before join_sftp_group at %d", join, sftp)
	}
	if methodIndex(ag, "ssh.user.leave_suspended_group") >= 0 {
		t.Fatal("suspended user must not leave the suspended group")
	}
}

func TestSSHSuspended_NotSuspendedLeaves(t *testing.T) {
	ag := &fakeAgent{resultByMethod: map[string]json.RawMessage{}}
	if err := suspendedReconcile(t, false, ag); err != nil {
		t.Fatal(err)
	}
	leave, sftp := methodIndex(ag, "ssh.user.leave_suspended_group"), methodIndex(ag, "ssh.user.join_sftp_group")
	if leave < 0 || sftp < 0 || leave > sftp {
		t.Fatalf("active user: leave_suspended_group at %d must come before join_sftp_group at %d", leave, sftp)
	}
	if methodIndex(ag, "ssh.user.join_suspended_group") >= 0 {
		t.Fatal("active user must not join the suspended group")
	}
}

func TestSSHSuspended_FailingJoinFailsThePass(t *testing.T) {
	ag := &fakeAgent{failMethod: "ssh.user.join_suspended_group"}
	err := suspendedReconcile(t, true, ag)
	if err == nil || !strings.Contains(err.Error(), "ssh.user.join_suspended_group") {
		t.Fatalf("a failing join must fail the pass, got %v", err)
	}
	if methodIndex(ag, "ssh.user.join_sftp_group") >= 0 {
		t.Fatal("nothing may be applied after the gate failed")
	}
}
