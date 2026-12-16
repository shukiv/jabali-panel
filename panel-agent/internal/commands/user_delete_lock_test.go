package commands

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"github.com/stretchr/testify/require"
)

func setupUserDeleteLockTest(t *testing.T, lockFails bool) *[]string {
	t.Helper()
	prevExec, prevRun, prevRoot, prevLookup, prevDefs := execCommandContext, runCmd, systemdRoot, currentOwnedUID, loginDefsPath
	prevPhpver, prevRules, prevEtc, prevLocks := userPhpverDir, phpDefensePoolRulesDir, phpEtcRoot, poolApplyLockDir
	cmds := []string{}
	root := t.TempDir()
	t.Setenv("JABALI_FPM_CONFIG_ROOT", root)
	t.Setenv("JABALI_SYSTEMD_ROOT", root)
	t.Setenv("JABALI_PHP_RUN_ROOT", root+"/runtime")
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "1")
	userPhpverDir, phpDefensePoolRulesDir, phpEtcRoot = root, root, root
	poolApplyLockDir = root
	loginDefsPath = root + "/login.defs"
	currentOwnedUID = func(context.Context, string) (uint32, error) { return 1001, nil }
	systemdRoot = func() string { return root }
	runCmd = func(context.Context, string, ...string) ([]byte, []byte, error) { return nil, nil, nil }
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		cmds = append(cmds, strings.Join(append([]string{name}, args...), " "))
		if name == "usermod" && lockFails {
			return exec.CommandContext(ctx, "sh", "-c", "exit 9")
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() {
		execCommandContext, runCmd, systemdRoot, currentOwnedUID, loginDefsPath = prevExec, prevRun, prevRoot, prevLookup, prevDefs
		userPhpverDir, phpDefensePoolRulesDir, phpEtcRoot = prevPhpver, prevRules, prevEtc
		poolApplyLockDir = prevLocks
	})
	return &cmds
}

func TestUserDeleteLocksAccountBeforeTeardown(t *testing.T) {
	cmds := setupUserDeleteLockTest(t, false)
	params, _ := json.Marshal(userDeleteParams{Username: "alice", RemoveHome: true, ExpectedUID: uint32Ptr(1001)})
	_, err := userDeleteHandler(context.Background(), params)
	require.NoError(t, err)
	lock := -1
	userdel := -1
	for i, cmd := range *cmds {
		if strings.HasPrefix(cmd, "usermod ") {
			lock = i
		}
		if strings.HasPrefix(cmd, "userdel ") {
			userdel = i
		}
	}
	require.GreaterOrEqual(t, lock, 0, "usermod was not called: %v", *cmds)
	require.Equal(t, "usermod --lock --expiredate 1 alice", (*cmds)[lock])
	require.Greater(t, userdel, lock, "userdel must follow account locking: %v", *cmds)
}

func TestUserDeleteLockFailureStopsTeardown(t *testing.T) {
	cmds := setupUserDeleteLockTest(t, true)
	params, _ := json.Marshal(userDeleteParams{Username: "alice", RemoveHome: true, ExpectedUID: uint32Ptr(1001)})
	_, err := userDeleteHandler(context.Background(), params)
	require.Error(t, err)
	require.Equal(t, []string{"usermod --lock --expiredate 1 alice"}, *cmds)
}

func TestUserDeleteRefusedOwnershipDoesNotLock(t *testing.T) {
	cmds := setupUserDeleteLockTest(t, false)
	currentOwnedUID = func(context.Context, string) (uint32, error) { return 1002, nil }
	params, _ := json.Marshal(userDeleteParams{Username: "alice", RemoveHome: true, ExpectedUID: uint32Ptr(1001)})
	_, err := userDeleteHandler(context.Background(), params)
	var ae *agentwire.AgentError
	require.ErrorAs(t, err, &ae)
	require.Empty(t, *cmds, "refused account ran a command: %v", *cmds)
}
