package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// fakeID replaces the id command with a shell snippet.
func fakeID(t *testing.T, script string) {
	t.Helper()
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", script)
	}
	t.Cleanup(func() { execCommandContext = prev })
}

func lookupCode(t *testing.T, ctx context.Context) string {
	t.Helper()
	_, err := verifyOwnedUser(ctx, "alice", uint32Ptr(1001))
	var ae *agentwire.AgentError
	require.True(t, errors.As(err, &ae), "want AgentError, got %v", err)
	return ae.Code
}

func TestVerifyOwnedUser_LookupErrorCodes(t *testing.T) {
	t.Run("id exit 1 is not found", func(t *testing.T) {
		fakeID(t, "exit 1")
		require.Equal(t, agentwire.CodeNotFound, lookupCode(t, context.Background()))
	})
	t.Run("id exit 2 is internal", func(t *testing.T) {
		fakeID(t, "exit 2")
		require.Equal(t, agentwire.CodeInternal, lookupCode(t, context.Background()))
	})
	t.Run("cancelled ctx is internal", func(t *testing.T) {
		fakeID(t, "exit 1")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		require.Equal(t, agentwire.CodeInternal, lookupCode(t, ctx))
	})
	t.Run("non-numeric output is internal", func(t *testing.T) {
		fakeID(t, "echo notanumber")
		require.Equal(t, agentwire.CodeInternal, lookupCode(t, context.Background()))
	})
}

// A gone account still gets its username-keyed leftovers removed, and nothing
// keyed by the old UID.
func TestUserDelete_GoneAccountRemovesUsernameKeyedLeftovers(t *testing.T) {
	cmds := setupUserDeleteLockTest(t, false)
	currentOwnedUID = func(context.Context, string) (uint32, error) { return 0, errUserNotFound }

	cronDir := t.TempDir()
	prevCron, prevRestore := rootCronUnitDir, malRestoreRoot
	rootCronUnitDir, malRestoreRoot = cronDir, t.TempDir()
	t.Cleanup(func() { rootCronUnitDir, malRestoreRoot = prevCron, prevRestore })

	unit := filepath.Join(cronDir, cronUnitName(cronTestJob))
	require.NoError(t, os.WriteFile(unit, []byte("[Service]\nUser=alice\n"), 0o644))
	restoreDir := filepath.Join(malRestoreRoot, "alice")
	require.NoError(t, os.MkdirAll(restoreDir, 0o700))
	mask := filepath.Join(systemdRoot(), "user@1001.service")
	require.NoError(t, os.Symlink("/dev/null", mask))

	params, _ := json.Marshal(userDeleteParams{Username: "alice", RemoveHome: true, ExpectedUID: uint32Ptr(1001)})
	_, err := userDeleteHandler(context.Background(), params)

	var ae *agentwire.AgentError
	require.True(t, errors.As(err, &ae) && ae.Code == agentwire.CodeNotFound, "err = %v", err)
	require.NoFileExists(t, unit)
	require.NoDirExists(t, restoreDir)
	target, lerr := os.Readlink(mask)
	require.NoError(t, lerr, "UID-keyed mask must stay")
	require.Equal(t, "/dev/null", target)
	for _, c := range *cmds {
		require.NotContains(t, c, "userdel")
		require.NotContains(t, c, "loginctl")
	}
}

// A transient lookup failure must not trigger any cleanup.
func TestUserDelete_TransientLookupFailureLeavesLeftovers(t *testing.T) {
	setupUserDeleteLockTest(t, false)
	currentOwnedUID = func(context.Context, string) (uint32, error) { return 0, errors.New("boom") }

	cronDir := t.TempDir()
	prevCron := rootCronUnitDir
	rootCronUnitDir = cronDir
	t.Cleanup(func() { rootCronUnitDir = prevCron })
	unit := filepath.Join(cronDir, cronUnitName(cronTestJob))
	require.NoError(t, os.WriteFile(unit, []byte("[Service]\nUser=alice\n"), 0o644))

	params, _ := json.Marshal(userDeleteParams{Username: "alice", RemoveHome: true, ExpectedUID: uint32Ptr(1001)})
	_, err := userDeleteHandler(context.Background(), params)

	var ae *agentwire.AgentError
	require.True(t, errors.As(err, &ae) && ae.Code == agentwire.CodeInternal, "err = %v", err)
	require.FileExists(t, unit)
}
