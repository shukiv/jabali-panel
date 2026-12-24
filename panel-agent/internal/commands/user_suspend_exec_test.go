package commands

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// fakeSuspendExec records every command and lets a test script the shell
// snippet a given command runs. Unlisted commands succeed silently.
func fakeSuspendExec(t *testing.T, scripts map[string]string) *[]string {
	t.Helper()
	var calls []string
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		line := strings.Join(append([]string{name}, args...), " ")
		calls = append(calls, line)
		for prefix, script := range scripts {
			if strings.HasPrefix(line, prefix) {
				return exec.CommandContext(ctx, "/bin/sh", "-c", script)
			}
		}
		return exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	}
	t.Cleanup(func() { execCommandContext = prev })
	return &calls
}

func sawSuspendCall(calls []string, want string) bool {
	for _, c := range calls {
		if c == want {
			return true
		}
	}
	return false
}

func suspendParams(t *testing.T, user string) []byte {
	t.Helper()
	raw, err := json.Marshal(userSuspendParams{Username: user})
	require.NoError(t, err)
	return raw
}

func TestUserSuspend_JoinsSuspendedGroupKeepsSFTP(t *testing.T) {
	calls := fakeSuspendExec(t, nil)
	_, err := userSuspendHandler(context.Background(), suspendParams(t, "tenant"))
	require.NoError(t, err)
	require.True(t, sawSuspendCall(*calls, "groupadd -r -f jabali-suspended"), "%v", *calls)
	require.True(t, sawSuspendCall(*calls, "usermod -aG jabali-suspended tenant"), "%v", *calls)
	require.True(t, sawSuspendCall(*calls, "usermod -L tenant"), "%v", *calls)
	require.True(t, sawSuspendCall(*calls, "loginctl terminate-user tenant"), "%v", *calls)
	require.False(t, sawSuspendCall(*calls, "gpasswd -d tenant jabali-sftp"), "must stay in jabali-sftp: %v", *calls)
}

func TestUserSuspend_LoginctlNotLoggedInIsNotAnError(t *testing.T) {
	fakeSuspendExec(t, map[string]string{
		"loginctl": "echo 'Failed to terminate user: User 1001 is not logged in or lingering.' >&2; exit 1",
	})
	res, err := userSuspendHandler(context.Background(), suspendParams(t, "tenant"))
	require.NoError(t, err)
	resp := res.(*userSuspendResponse)
	require.True(t, resp.PasswordLocked)
	require.Empty(t, resp.Note)
}

func TestUserSuspend_LoginctlOtherFailureIsANote(t *testing.T) {
	fakeSuspendExec(t, map[string]string{"loginctl": "echo 'boom' >&2; exit 1"})
	res, err := userSuspendHandler(context.Background(), suspendParams(t, "tenant"))
	require.NoError(t, err)
	require.Contains(t, res.(*userSuspendResponse).Note, "loginctl terminate-user")
}

func TestUserSuspend_RefusesReservedAccount(t *testing.T) {
	calls := fakeSuspendExec(t, nil)
	_, err := userSuspendHandler(context.Background(), suspendParams(t, "root"))
	require.Error(t, err)
	require.Empty(t, *calls)
}

func TestUserUnsuspend_LeavesSuspendedGroupLeavesSFTPAlone(t *testing.T) {
	calls := fakeSuspendExec(t, nil)
	_, err := userUnsuspendHandler(context.Background(), suspendParams(t, "tenant"))
	require.NoError(t, err)
	require.True(t, sawSuspendCall(*calls, "gpasswd -d tenant jabali-suspended"), "%v", *calls)
	require.True(t, sawSuspendCall(*calls, "usermod -U tenant"), "%v", *calls)
	require.False(t, sawSuspendCall(*calls, "usermod -aG jabali-sftp tenant"), "%v", *calls)
}

func TestUserUnsuspend_NotAMemberIsFine(t *testing.T) {
	fakeSuspendExec(t, map[string]string{
		"gpasswd": "echo \"gpasswd: user 'tenant' is not a member of 'jabali-suspended'\" >&2; exit 3",
	})
	res, err := userUnsuspendHandler(context.Background(), suspendParams(t, "tenant"))
	require.NoError(t, err)
	require.True(t, res.(*userSuspendResponse).PasswordUnlocked)
}

func suspendedGroupParams(t *testing.T, user string, uid *uint32) []byte {
	t.Helper()
	raw, err := json.Marshal(sshUserSuspendedGroupParams{Username: user, ExpectedUID: uid})
	require.NoError(t, err)
	return raw
}

func TestSuspendedGroupCommands_JoinThenLeave(t *testing.T) {
	setTenantGuardUID(t, 1001)
	uid := uint32(1001)
	calls := fakeSuspendExec(t, map[string]string{"id -nG": "echo tenant"})
	res, err := sshUserJoinSuspendedGroupHandler(context.Background(), suspendedGroupParams(t, "tenant", &uid))
	require.NoError(t, err)
	require.True(t, res.(*sshUserSuspendedGroupResponse).Joined)
	require.True(t, sawSuspendCall(*calls, "groupadd -r -f jabali-suspended"), "%v", *calls)
	require.True(t, sawSuspendCall(*calls, "usermod -aG jabali-suspended tenant"), "%v", *calls)

	// Not a member: leave is a no-op.
	*calls = nil
	res, err = sshUserLeaveSuspendedGroupHandler(context.Background(), suspendedGroupParams(t, "tenant", &uid))
	require.NoError(t, err)
	require.True(t, res.(*sshUserSuspendedGroupResponse).NotMember)
	require.False(t, sawSuspendCall(*calls, "gpasswd -d tenant jabali-suspended"))
}

func TestSuspendedGroupCommands_Idempotent(t *testing.T) {
	setTenantGuardUID(t, 1001)
	uid := uint32(1001)
	calls := fakeSuspendExec(t, map[string]string{"id -nG": "echo tenant jabali-suspended"})
	res, err := sshUserJoinSuspendedGroupHandler(context.Background(), suspendedGroupParams(t, "tenant", &uid))
	require.NoError(t, err)
	require.True(t, res.(*sshUserSuspendedGroupResponse).AlreadyMember)
	require.False(t, sawSuspendCall(*calls, "usermod -aG jabali-suspended tenant"))

	res, err = sshUserLeaveSuspendedGroupHandler(context.Background(), suspendedGroupParams(t, "tenant", &uid))
	require.NoError(t, err)
	require.True(t, res.(*sshUserSuspendedGroupResponse).Left)
	require.True(t, sawSuspendCall(*calls, "gpasswd -d tenant jabali-suspended"))
}

func TestSuspendedGroupCommands_RefuseBadInput(t *testing.T) {
	setTenantGuardUID(t, 1001)
	wrong := uint32(1002)
	calls := fakeSuspendExec(t, nil)
	for name, h := range map[string]func(context.Context, json.RawMessage) (any, error){
		"join":  sshUserJoinSuspendedGroupHandler,
		"leave": sshUserLeaveSuspendedGroupHandler,
	} {
		_, err := h(context.Background(), suspendedGroupParams(t, "tenant", &wrong))
		ae, ok := err.(*agentwire.AgentError)
		require.True(t, ok, name)
		require.Equal(t, agentwire.CodeFailedPrecondition, ae.Code, name+" uid mismatch")

		_, err = h(context.Background(), suspendedGroupParams(t, "bad user", nil))
		ae, ok = err.(*agentwire.AgentError)
		require.True(t, ok, name)
		require.Equal(t, agentwire.CodeInvalidArgument, ae.Code, name+" bad username")
	}
	require.False(t, sawSuspendCall(*calls, "usermod -aG jabali-suspended tenant"))
}
