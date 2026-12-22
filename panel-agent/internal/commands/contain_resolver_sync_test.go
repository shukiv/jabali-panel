package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func setupContainResolverTest(t *testing.T) (string, *[]string) {
	t.Helper()

	dir := t.TempDir()

	oldList, oldPolicy, oldScriptDir, oldScriptPath := containResolverListPath, containResolverPolicyPath, containResolverScriptDir, containResolverScriptPath
	oldDropinDir, oldDropinPath := containResolverDropinDir, containResolverDropinPath
	oldResolveDir, oldResolveSock := containResolverResolveDir, containResolverResolveSock
	oldExec, oldLookup, oldLoginDefs := execCommandContext, currentOwnedUID, loginDefsPath

	containResolverListPath = filepath.Join(dir, "contained-users")
	containResolverPolicyPath = filepath.Join(dir, "jabali-contained.conf")
	containResolverScriptDir = filepath.Join(dir, "libexec", "jabali")
	containResolverScriptPath = filepath.Join(containResolverScriptDir, "jabali-contained-resolver-acl")
	containResolverDropinDir = filepath.Join(dir, "systemd-resolved.service.d")
	containResolverDropinPath = filepath.Join(containResolverDropinDir, "jabali-contained.conf")
	containResolverResolveDir = filepath.Join(dir, "run", "systemd", "resolve")
	containResolverResolveSock = filepath.Join(containResolverResolveDir, "io.systemd.Resolve")

	defsPath := filepath.Join(dir, "login.defs")
	require.NoError(t, os.WriteFile(defsPath, []byte("UID_MIN 1000\n"), 0600))
	loginDefsPath = defsPath

	containReloadMu.Lock()
	oldDaemonPending, oldDBusPending := containDaemonReloadPending, containDBusReloadPending
	containDaemonReloadPending, containDBusReloadPending = false, false
	containReloadMu.Unlock()

	var pcalls []string
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		pcalls = append(pcalls, name+" "+strings.Join(args, " "))
		return exec.CommandContext(ctx, "true")
	}

	currentOwnedUID = func(ctx context.Context, username string) (uint32, error) {
		switch username {
		case "alice":
			return 1001, nil
		case "bob":
			return 1002, nil
		case "carol":
			return 1003, nil
		case "dave":
			return 1004, nil
		case "root":
			return 0, nil
		case "nobody":
			return 65534, nil
		case "syslog":
			return 104, nil
		default:
			return 0, fmt.Errorf("user does not exist: %s", username)
		}
	}

	t.Cleanup(func() {
		containResolverListPath = oldList
		containResolverPolicyPath = oldPolicy
		containResolverScriptDir = oldScriptDir
		containResolverScriptPath = oldScriptPath
		containResolverDropinDir = oldDropinDir
		containResolverDropinPath = oldDropinPath
		containResolverResolveDir = oldResolveDir
		containResolverResolveSock = oldResolveSock
		execCommandContext = oldExec
		currentOwnedUID = oldLookup
		loginDefsPath = oldLoginDefs
		containReloadMu.Lock()
		containDaemonReloadPending, containDBusReloadPending = oldDaemonPending, oldDBusPending
		containReloadMu.Unlock()
	})

	return dir, &pcalls
}

// setupContainReloadTest wraps the helper's exec stub: a command whose
// "name args" line contains *failMatch runs `false` instead of `true`.
func setupContainReloadTest(t *testing.T) (*[]string, *string) {
	t.Helper()
	_, calls := setupContainResolverTest(t)
	ensureResolvePaths(t)
	var failMatch string
	base := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		cmd := base(ctx, name, args...)
		if failMatch != "" && strings.Contains(name+" "+strings.Join(args, " "), failMatch) {
			return exec.CommandContext(ctx, "false")
		}
		return cmd
	}
	return calls, &failMatch
}

func setContainReloadPending(daemon, dbus bool) {
	containReloadMu.Lock()
	containDaemonReloadPending, containDBusReloadPending = daemon, dbus
	containReloadMu.Unlock()
}

func countCalls(calls []string, want string) int {
	n := 0
	for _, c := range calls {
		if strings.Contains(c, want) {
			n++
		}
	}
	return n
}

var containReloadAlice = containResolverSyncParams{Users: []containResolverSyncUser{{UID: 1001, Username: "alice"}}}

func TestContainResolverSync_DBusReloadRetriedAfterFailure(t *testing.T) {
	calls, fail := setupContainReloadTest(t)

	*fail = "ReloadConfig"
	resp, err := callContainResolverSync(t, containReloadAlice)
	require.Nil(t, err)
	assert.True(t, resp.DBusChanged)
	require.Len(t, resp.Warnings, 1)
	assert.Contains(t, resp.Warnings[0], "dbus reload failed")

	*fail = ""
	*calls = nil
	resp, err = callContainResolverSync(t, containReloadAlice)
	require.Nil(t, err)
	assert.False(t, resp.DBusChanged)
	assert.Empty(t, resp.Warnings)
	assert.Equal(t, 1, countCalls(*calls, "ReloadConfig"), "failed reload must be retried")

	*calls = nil
	_, err = callContainResolverSync(t, containReloadAlice)
	require.Nil(t, err)
	assert.Equal(t, 0, countCalls(*calls, "ReloadConfig"), "no retry after success")
}

func TestContainResolverSync_DaemonReloadRetriedAfterFailure(t *testing.T) {
	calls, fail := setupContainReloadTest(t)

	*fail = "daemon-reload"
	resp, err := callContainResolverSync(t, containReloadAlice)
	require.Nil(t, err)
	assert.True(t, resp.DropinChanged)
	require.Len(t, resp.Warnings, 1)
	assert.Contains(t, resp.Warnings[0], "daemon-reload failed")

	*fail = ""
	*calls = nil
	resp, err = callContainResolverSync(t, containReloadAlice)
	require.Nil(t, err)
	assert.False(t, resp.DropinChanged)
	assert.Empty(t, resp.Warnings)
	assert.Equal(t, 1, countCalls(*calls, "systemctl daemon-reload"), "failed reload must be retried")

	*calls = nil
	_, err = callContainResolverSync(t, containReloadAlice)
	require.Nil(t, err)
	assert.Equal(t, 0, countCalls(*calls, "systemctl daemon-reload"), "no retry after success")
}

func TestContainResolverSync_AgentStartReloadsOnce(t *testing.T) {
	calls, _ := setupContainReloadTest(t)

	// Files already hold what a sync writes (agent wrote, then stopped before reloading).
	require.NoError(t, os.MkdirAll(containResolverDropinDir, 0755))
	require.NoError(t, writeAtomic(containResolverDropinPath, []byte(renderDropin()), 0644))
	require.NoError(t, writeAtomic(containResolverPolicyPath, renderDBusPolicy(containReloadAlice.Users), 0644))
	setContainReloadPending(true, true)

	resp, err := callContainResolverSync(t, containReloadAlice)
	require.Nil(t, err)
	assert.False(t, resp.DBusChanged)
	assert.Equal(t, 1, countCalls(*calls, "systemctl daemon-reload"))
	assert.Equal(t, 1, countCalls(*calls, "ReloadConfig"))

	*calls = nil
	_, err = callContainResolverSync(t, containReloadAlice)
	require.Nil(t, err)
	assert.Equal(t, 0, countCalls(*calls, "systemctl daemon-reload"))
	assert.Equal(t, 0, countCalls(*calls, "ReloadConfig"))
}

func TestContainResolverSync_NoReloadWhenNothingChangedAndNotPending(t *testing.T) {
	calls, _ := setupContainReloadTest(t)

	_, err := callContainResolverSync(t, containReloadAlice)
	require.Nil(t, err)

	setContainReloadPending(false, false)
	*calls = nil
	_, err = callContainResolverSync(t, containReloadAlice)
	require.Nil(t, err)
	assert.Equal(t, 0, countCalls(*calls, "systemctl daemon-reload"))
	assert.Equal(t, 0, countCalls(*calls, "ReloadConfig"))
}

func ensureResolvePaths(t *testing.T) {
	t.Helper()
	require.NoError(t, os.MkdirAll(containResolverResolveDir, 0755))
	require.NoError(t, os.WriteFile(containResolverResolveSock, nil, 0755))
}

func callContainResolverSync(t *testing.T, params containResolverSyncParams) (*containResolverSyncResponse, *agentwire.AgentError) {
	t.Helper()
	paramsJSON, err := json.Marshal(params)
	require.NoError(t, err)

	data, handlerErr := containResolverSyncHandler(context.Background(), paramsJSON)
	if handlerErr != nil {
		var ae *agentwire.AgentError
		require.ErrorAs(t, handlerErr, &ae)
		return nil, ae
	}
	resp, ok := data.(*containResolverSyncResponse)
	require.True(t, ok, "expected *containResolverSyncResponse")
	return resp, nil
}

func TestContainResolverSync_TwoUsers(t *testing.T) {
	_, calls := setupContainResolverTest(t)
	ensureResolvePaths(t)

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "alice"},
			{UID: 1002, Username: "bob"},
		},
	}
	resp, err := callContainResolverSync(t, params)
	require.Nil(t, err)

	assert.Equal(t, 2, resp.Users)
	assert.Equal(t, 2, resp.ACLAdded)
	assert.Equal(t, 0, resp.ACLRemoved)
	assert.True(t, resp.DBusChanged)
	assert.True(t, resp.DropinChanged)

	listContent, readErr := os.ReadFile(containResolverListPath)
	require.NoError(t, readErr)
	assert.Equal(t, "1001\n1002\n", string(listContent))
	fi, statErr := os.Stat(containResolverListPath)
	require.NoError(t, statErr)
	assert.Equal(t, os.FileMode(0600), fi.Mode().Perm())

	modifyCalls := crGrepCalls(*calls, "setfacl -m")
	require.Len(t, modifyCalls, 2)
	assert.Contains(t, modifyCalls[0], "u:1001:---,u:1002:---")
	assert.Contains(t, modifyCalls[1], "u:1001:---,u:1002:---")
	assert.Contains(t, modifyCalls[0], containResolverResolveDir)
	assert.Contains(t, modifyCalls[1], containResolverResolveSock)

	removeCalls := crGrepCalls(*calls, "setfacl -x")
	assert.Len(t, removeCalls, 0)

	policyContent, policyErr := os.ReadFile(containResolverPolicyPath)
	require.NoError(t, policyErr)
	assert.Contains(t, string(policyContent), `<policy user="1001">`)
	assert.Contains(t, string(policyContent), `<policy user="1002">`)

	crAssertHasCall(t, *calls, "busctl call org.freedesktop.DBus /org/freedesktop/DBus org.freedesktop.DBus ReloadConfig")
	assert.True(t, crHasCall(*calls, "systemctl daemon-reload"))
}

func TestContainResolverSync_SameCallAgain(t *testing.T) {
	_, calls := setupContainResolverTest(t)
	ensureResolvePaths(t)

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "alice"},
			{UID: 1002, Username: "bob"},
		},
	}

	resp, err := callContainResolverSync(t, params)
	require.Nil(t, err)
	assert.True(t, resp.DBusChanged)
	assert.True(t, resp.DropinChanged)

	*calls = nil

	resp2, err := callContainResolverSync(t, params)
	require.Nil(t, err)
	assert.False(t, resp2.DBusChanged)
	assert.False(t, resp2.DropinChanged)

	modifyCalls := crGrepCalls(*calls, "setfacl -m")
	assert.Len(t, modifyCalls, 2)

	assert.False(t, crHasCall(*calls, "systemctl daemon-reload"))
	assert.False(t, crHasCall(*calls, "busctl call"))
}

func TestContainResolverSync_DropOneUser(t *testing.T) {
	_, calls := setupContainResolverTest(t)
	ensureResolvePaths(t)

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "alice"},
			{UID: 1002, Username: "bob"},
		},
	}
	_, err := callContainResolverSync(t, params)
	require.Nil(t, err)
	*calls = nil

	params.Users = []containResolverSyncUser{
		{UID: 1001, Username: "alice"},
	}
	resp, err := callContainResolverSync(t, params)
	require.Nil(t, err)
	assert.Equal(t, 1, resp.ACLRemoved)

	modifyCalls := crGrepCalls(*calls, "setfacl -m")
	require.Len(t, modifyCalls, 2)
	for _, c := range modifyCalls {
		assert.Contains(t, c, "u:1001:---")
		assert.NotContains(t, c, "u:1002")
	}

	removeCalls := crGrepCalls(*calls, "setfacl -x")
	require.Len(t, removeCalls, 2)
	for _, c := range removeCalls {
		assert.Contains(t, c, "u:1002")
		assert.NotContains(t, c, "u:1001")
	}
}

func TestContainResolverSync_EmptyList(t *testing.T) {
	_, calls := setupContainResolverTest(t)
	ensureResolvePaths(t)

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "alice"},
		},
	}
	_, err := callContainResolverSync(t, params)
	require.Nil(t, err)
	*calls = nil

	emptyParams := containResolverSyncParams{Users: []containResolverSyncUser{}}
	resp, err := callContainResolverSync(t, emptyParams)
	require.Nil(t, err)
	assert.Equal(t, 0, resp.ACLAdded)
	assert.Equal(t, 1, resp.ACLRemoved)

	removeCalls := crGrepCalls(*calls, "setfacl -x")
	require.Len(t, removeCalls, 2)
	for _, c := range removeCalls {
		assert.Contains(t, c, "u:1001")
	}

	policyContent, policyErr := os.ReadFile(containResolverPolicyPath)
	require.NoError(t, policyErr)
	assert.NotContains(t, string(policyContent), "<policy")

	listContent, listErr := os.ReadFile(containResolverListPath)
	require.NoError(t, listErr)
	assert.Equal(t, "", string(listContent))
}

func TestContainResolverSync_UidNeverInPrevFile(t *testing.T) {
	_, calls := setupContainResolverTest(t)
	ensureResolvePaths(t)

	require.NoError(t, os.WriteFile(containResolverListPath, []byte("1001\n"), 0600))

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1002, Username: "bob"},
		},
	}
	resp, err := callContainResolverSync(t, params)
	require.Nil(t, err)
	assert.Equal(t, 1, resp.ACLAdded)
	assert.Equal(t, 1, resp.ACLRemoved)

	modifyCalls := crGrepCalls(*calls, "setfacl -m")
	require.Len(t, modifyCalls, 2)
	for _, c := range modifyCalls {
		assert.Contains(t, c, "u:1002:---")
		assert.NotContains(t, c, "1001")
	}

	removeCalls := crGrepCalls(*calls, "setfacl -x")
	require.Len(t, removeCalls, 2)
	for _, c := range removeCalls {
		assert.Contains(t, c, "u:1001")
		assert.NotContains(t, c, "u:1002")
	}
}

func TestContainResolverSync_InvalidBadName(t *testing.T) {
	setupContainResolverTest(t)

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "Alice"},
		},
	}
	paramsJSON, _ := json.Marshal(params)
	_, handlerErr := containResolverSyncHandler(context.Background(), paramsJSON)
	require.Error(t, handlerErr)
	var ae *agentwire.AgentError
	require.ErrorAs(t, handlerErr, &ae)
	assert.Equal(t, agentwire.CodeInvalidArgument, ae.Code)
	assert.Contains(t, ae.Message, "invalid username")
}

func TestContainResolverSync_InvalidUidZero(t *testing.T) {
	setupContainResolverTest(t)

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 0, Username: "alice"},
		},
	}
	paramsJSON, _ := json.Marshal(params)
	_, handlerErr := containResolverSyncHandler(context.Background(), paramsJSON)
	require.Error(t, handlerErr)
	var ae *agentwire.AgentError
	require.ErrorAs(t, handlerErr, &ae)
	assert.Equal(t, agentwire.CodeInvalidArgument, ae.Code)
}

func TestContainResolverSync_InvalidUidBelowUIDMin(t *testing.T) {
	setupContainResolverTest(t)

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 104, Username: "syslog"},
		},
	}
	paramsJSON, _ := json.Marshal(params)
	_, handlerErr := containResolverSyncHandler(context.Background(), paramsJSON)
	require.Error(t, handlerErr)
	var ae *agentwire.AgentError
	require.ErrorAs(t, handlerErr, &ae)
	assert.Equal(t, agentwire.CodePermissionDenied, ae.Code)
	assert.Contains(t, ae.Message, "below UID_MIN")
}

func TestContainResolverSync_InvalidUidMismatch(t *testing.T) {
	setupContainResolverTest(t)

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 9999, Username: "alice"},
		},
	}
	paramsJSON, _ := json.Marshal(params)
	_, handlerErr := containResolverSyncHandler(context.Background(), paramsJSON)
	require.Error(t, handlerErr)
	var ae *agentwire.AgentError
	require.ErrorAs(t, handlerErr, &ae)
	assert.Equal(t, agentwire.CodePermissionDenied, ae.Code)
}

func TestContainResolverSync_InvalidBadNameNoSystemUser(t *testing.T) {
	setupContainResolverTest(t)

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "nosuchuser"},
		},
	}
	paramsJSON, _ := json.Marshal(params)
	_, handlerErr := containResolverSyncHandler(context.Background(), paramsJSON)
	require.Error(t, handlerErr)
	var ae *agentwire.AgentError
	require.ErrorAs(t, handlerErr, &ae)
	assert.Equal(t, agentwire.CodeNotFound, ae.Code)
}

func TestContainResolverSync_InvalidDuplicateUid(t *testing.T) {
	setupContainResolverTest(t)

	oldLookup := currentOwnedUID
	currentOwnedUID = func(ctx context.Context, username string) (uint32, error) {
		return 1001, nil
	}
	t.Cleanup(func() { currentOwnedUID = oldLookup })

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "alice"},
			{UID: 1001, Username: "bob"},
		},
	}
	paramsJSON, _ := json.Marshal(params)
	_, handlerErr := containResolverSyncHandler(context.Background(), paramsJSON)
	require.Error(t, handlerErr)
	var ae *agentwire.AgentError
	require.ErrorAs(t, handlerErr, &ae)
	assert.Equal(t, agentwire.CodeInvalidArgument, ae.Code)
	assert.Contains(t, ae.Message, "duplicate uid")
}

func TestContainResolverSync_InvalidDuplicateName(t *testing.T) {
	setupContainResolverTest(t)

	oldLookup := currentOwnedUID
	callCount := 0
	currentOwnedUID = func(ctx context.Context, username string) (uint32, error) {
		callCount++
		return uint32(1000 + callCount), nil
	}
	t.Cleanup(func() { currentOwnedUID = oldLookup })

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "alice"},
			{UID: 1002, Username: "alice"},
		},
	}
	paramsJSON, _ := json.Marshal(params)
	_, handlerErr := containResolverSyncHandler(context.Background(), paramsJSON)
	require.Error(t, handlerErr)
	var ae *agentwire.AgentError
	require.ErrorAs(t, handlerErr, &ae)
	assert.Equal(t, agentwire.CodeInvalidArgument, ae.Code)
	assert.Contains(t, ae.Message, "duplicate username")
}

func TestContainResolverSync_InvalidTooManyUsers(t *testing.T) {
	setupContainResolverTest(t)

	users := make([]containResolverSyncUser, containResolverMaxUsers+1)
	for i := range users {
		users[i] = containResolverSyncUser{UID: uint32(60000 + i), Username: fmt.Sprintf("user%d", i)}
	}
	params := containResolverSyncParams{Users: users}
	paramsJSON, _ := json.Marshal(params)
	_, handlerErr := containResolverSyncHandler(context.Background(), paramsJSON)
	require.Error(t, handlerErr)
	var ae *agentwire.AgentError
	require.ErrorAs(t, handlerErr, &ae)
	assert.Equal(t, agentwire.CodeInvalidArgument, ae.Code)
	assert.Contains(t, ae.Message, "too many users")
}

func TestContainResolverSync_NothingWrittenOnError(t *testing.T) {
	setupContainResolverTest(t)
	ensureResolvePaths(t)

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "alice"},
			{UID: 1001, Username: "bob"},
		},
	}
	paramsJSON, _ := json.Marshal(params)
	_, handlerErr := containResolverSyncHandler(context.Background(), paramsJSON)
	require.Error(t, handlerErr)

	_, e1 := os.Stat(containResolverListPath)
	assert.True(t, os.IsNotExist(e1), "list file should not exist after error")
	_, e2 := os.Stat(containResolverPolicyPath)
	assert.True(t, os.IsNotExist(e2), "policy file should not exist after error")
}

func TestContainResolverSync_MissingDirAndSocket(t *testing.T) {
	_, calls := setupContainResolverTest(t)

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "alice"},
		},
	}
	resp, err := callContainResolverSync(t, params)
	require.Nil(t, err)

	assert.Len(t, resp.Warnings, 2)
	assert.Contains(t, resp.Warnings[0], "does not exist")
	assert.Contains(t, resp.Warnings[1], "does not exist")

	modifyCalls := crGrepCalls(*calls, "setfacl -m")
	assert.Len(t, modifyCalls, 0)

	_, e1 := os.Stat(containResolverListPath)
	assert.NoError(t, e1)
	_, e2 := os.Stat(containResolverPolicyPath)
	assert.NoError(t, e2)
	_, e3 := os.Stat(containResolverDropinPath)
	assert.NoError(t, e3)
}

func TestContainResolverSync_DropinWrittenOnce(t *testing.T) {
	_, calls := setupContainResolverTest(t)
	ensureResolvePaths(t)

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "alice"},
		},
	}

	resp, err := callContainResolverSync(t, params)
	require.Nil(t, err)
	assert.True(t, resp.DropinChanged)
	assert.True(t, crHasCall(*calls, "systemctl daemon-reload"))

	_, e1 := os.Stat(containResolverScriptPath)
	assert.NoError(t, e1)
	_, e2 := os.Stat(containResolverDropinPath)
	assert.NoError(t, e2)

	dropinContent, _ := os.ReadFile(containResolverDropinPath)
	assert.Contains(t, string(dropinContent), "ExecStartPre=-")
	assert.Contains(t, string(dropinContent), "ExecStartPost=-")

	*calls = nil

	resp2, err := callContainResolverSync(t, params)
	require.Nil(t, err)
	assert.False(t, resp2.DropinChanged)
	assert.False(t, crHasCall(*calls, "systemctl daemon-reload"))
}

func TestContainResolverSync_ScriptContent(t *testing.T) {
	dir := t.TempDir()
	listPath := filepath.Join(dir, "list")
	aclDir := filepath.Join(dir, "resolve-dir")
	aclSock := filepath.Join(dir, "resolve-sock")
	require.NoError(t, os.MkdirAll(aclDir, 0755))
	require.NoError(t, os.WriteFile(aclSock, nil, 0755))

	require.NoError(t, os.WriteFile(listPath, []byte("1001\nabc\n12\n\n"), 0644))

	fakeSetfacl := filepath.Join(dir, "setfacl")
	require.NoError(t, os.WriteFile(fakeSetfacl, []byte(`#!/bin/sh
echo "setfacl $@" >> `+filepath.Join(dir, "setfacl.log")+`
exit 0
`), 0755))

	scriptContent := renderACLScript(listPath, aclDir, aclSock)
	scriptPath := filepath.Join(dir, "script")
	require.NoError(t, os.WriteFile(scriptPath, []byte(scriptContent), 0755))

	cmd := exec.Command("sh", scriptPath)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	out, runErr := cmd.CombinedOutput()
	assert.NoError(t, runErr, "script output: %s", string(out))

	logPath := filepath.Join(dir, "setfacl.log")
	logData, readErr := os.ReadFile(logPath)
	require.NoError(t, readErr)
	log := string(logData)

	assert.Contains(t, log, "u:1001:---")
	assert.NotContains(t, log, "abc")
	assert.NotContains(t, log, "u:12:")
	assert.Contains(t, log, aclDir)
	assert.Contains(t, log, aclSock)

	lines := strings.Split(strings.TrimSpace(log), "\n")
	assert.Len(t, lines, 2, "expected one setfacl call per existing path")
}

func TestContainResolverSync_PolicyXMLContainsOnlyValidUsers(t *testing.T) {
	setupContainResolverTest(t)
	ensureResolvePaths(t)

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "alice"},
			{UID: 1002, Username: "bob"},
		},
	}
	_, err := callContainResolverSync(t, params)
	require.Nil(t, err)

	policyContent, policyErr := os.ReadFile(containResolverPolicyPath)
	require.NoError(t, policyErr)
	policy := string(policyContent)

	assert.Contains(t, policy, `<!DOCTYPE busconfig PUBLIC`)
	assert.Contains(t, policy, `<busconfig>`)
	assert.Contains(t, policy, `</busconfig>`)
	assert.Contains(t, policy, `<policy user="1001"><deny send_destination="org.freedesktop.resolve1"/></policy>`)
	assert.Contains(t, policy, `<policy user="1002"><deny send_destination="org.freedesktop.resolve1"/></policy>`)
	assert.Equal(t, 2, strings.Count(policy, "<policy"))
}

func TestContainResolverSync_Uid60000OrHigherRejected(t *testing.T) {
	setupContainResolverTest(t)

	oldLookup := currentOwnedUID
	currentOwnedUID = func(ctx context.Context, username string) (uint32, error) { return 60000, nil }
	t.Cleanup(func() { currentOwnedUID = oldLookup })

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 60000, Username: "alice"},
		},
	}
	paramsJSON, _ := json.Marshal(params)
	_, handlerErr := containResolverSyncHandler(context.Background(), paramsJSON)
	require.Error(t, handlerErr)
	var ae *agentwire.AgentError
	require.ErrorAs(t, handlerErr, &ae)
	assert.Equal(t, agentwire.CodeInvalidArgument, ae.Code)
	assert.Contains(t, ae.Message, ">= 60000")
}

func crGrepCalls(calls []string, prefix string) []string {
	var out []string
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func crHasCall(calls []string, want string) bool {
	for _, c := range calls {
		if strings.Contains(c, want) {
			return true
		}
	}
	return false
}

func crAssertHasCall(t *testing.T, calls []string, want string) {
	t.Helper()
	for _, c := range calls {
		if strings.Contains(c, want) {
			return
		}
	}
	t.Errorf("call %q not found in:\n  %s", want, strings.Join(calls, "\n  "))
}

func TestContainResolverSync_PolicyRendered(t *testing.T) {
	users := []containResolverSyncUser{
		{UID: 1001, Username: "alice"},
		{UID: 1002, Username: "bob"},
	}
	policy := renderDBusPolicy(users)
	rendered := string(policy)

	assert.Contains(t, rendered, `<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-BUS Bus Configuration 1.0//EN"`)
	assert.Contains(t, rendered, `<busconfig>`)
	assert.Contains(t, rendered, `</busconfig>`)
	assert.Contains(t, rendered, `<policy user="1001"><deny send_destination="org.freedesktop.resolve1"/></policy>`)
	assert.Contains(t, rendered, `<policy user="1002"><deny send_destination="org.freedesktop.resolve1"/></policy>`)
}

func TestContainResolverSync_ScriptGenerated(t *testing.T) {
	script := renderACLScript("/etc/jabali-panel/contained-users", "/run/systemd/resolve", "/run/systemd/resolve/io.systemd.Resolve")

	assert.Contains(t, script, "#!/bin/sh")
	assert.Contains(t, script, "set -u")
	assert.Contains(t, script, "/etc/jabali-panel/contained-users")
	assert.Contains(t, script, "/run/systemd/resolve")
	assert.Contains(t, script, "/run/systemd/resolve/io.systemd.Resolve")
	assert.Contains(t, script, "case $l in")
	assert.Contains(t, script, "*[!0-9]*)")
	assert.Contains(t, script, "setfacl -m")
	assert.Contains(t, script, "|| true")
}

func TestContainResolverSync_ReservedUserRejected(t *testing.T) {
	setupContainResolverTest(t)

	oldLookup := currentOwnedUID
	currentOwnedUID = func(ctx context.Context, username string) (uint32, error) { return 1001, nil }
	t.Cleanup(func() { currentOwnedUID = oldLookup })

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "root"},
		},
	}
	paramsJSON, _ := json.Marshal(params)
	_, handlerErr := containResolverSyncHandler(context.Background(), paramsJSON)
	require.Error(t, handlerErr)
	var ae *agentwire.AgentError
	require.ErrorAs(t, handlerErr, &ae)
	assert.Equal(t, agentwire.CodePermissionDenied, ae.Code)
}

func TestContainResolverSync_VerifyResolvePathsExistBeforeSetfacl(t *testing.T) {
	_, calls := setupContainResolverTest(t)
	ensureResolvePaths(t)

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "alice"},
		},
	}
	resp, err := callContainResolverSync(t, params)
	require.Nil(t, err)

	assert.Len(t, resp.Warnings, 0)

	modifyCalls := crGrepCalls(*calls, "setfacl -m")
	assert.Len(t, modifyCalls, 2, "should call setfacl -m for both existing paths")
}

func TestContainResolverSync_PreviousFileLinesNotDigitsIgnored(t *testing.T) {
	_, calls := setupContainResolverTest(t)
	ensureResolvePaths(t)

	require.NoError(t, os.WriteFile(containResolverListPath, []byte("1001\nabc\n\nten\n1002\n#comment\n"), 0600))

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1003, Username: "carol"},
		},
	}
	resp, err := callContainResolverSync(t, params)
	require.Nil(t, err)
	assert.Equal(t, 1, resp.ACLAdded)
	assert.Equal(t, 2, resp.ACLRemoved)

	removeCalls := crGrepCalls(*calls, "setfacl -x")
	assert.Len(t, removeCalls, 2)
	for _, c := range removeCalls {
		assert.NotContains(t, c, "u:abc")
		assert.NotContains(t, c, "u:ten")
		assert.NotContains(t, c, "u:#comment")
	}
}

func TestContainResolverSync_SetfaclErrorReturnedAfterAllSteps(t *testing.T) {
	_, pcalls := setupContainResolverTest(t)
	ensureResolvePaths(t)

	oldExec := execCommandContext
	failSetfacl := false
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		*pcalls = append(*pcalls, name+" "+strings.Join(args, " "))
		if name == "setfacl" {
			if failSetfacl {
				return exec.CommandContext(ctx, "false")
			}
			failSetfacl = true
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { execCommandContext = oldExec })

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "alice"},
		},
	}
	paramsJSON, _ := json.Marshal(params)
	data, handlerErr := containResolverSyncHandler(context.Background(), paramsJSON)
	require.Error(t, handlerErr)
	var ae *agentwire.AgentError
	require.ErrorAs(t, handlerErr, &ae)
	assert.Equal(t, agentwire.CodeInternal, ae.Code)

	resp, ok := data.(*containResolverSyncResponse)
	require.True(t, ok)
	assert.Equal(t, 1, resp.Users)

	listContent, _ := os.ReadFile(containResolverListPath)
	assert.Equal(t, "1001\n", string(listContent), "list file should be written even when setfacl fails")

	_, pe := os.Stat(containResolverPolicyPath)
	assert.NoError(t, pe, "policy file should be written even when setfacl fails")
}

func TestContainResolverSync_DropinChangedByScriptOnlyStillTriggersReload(t *testing.T) {
	_, calls := setupContainResolverTest(t)
	ensureResolvePaths(t)

	dropinContent := []byte(renderDropin())
	require.NoError(t, os.MkdirAll(containResolverDropinDir, 0755))
	require.NoError(t, writeAtomic(containResolverDropinPath, dropinContent, 0644))
	require.NoError(t, os.MkdirAll(containResolverScriptDir, 0755))

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "alice"},
		},
	}
	resp, err := callContainResolverSync(t, params)
	require.Nil(t, err)
	assert.True(t, resp.DropinChanged, "script was new, dropin unchanged → DropinChanged should be true")
	assert.False(t, crHasCall(*calls, "systemctl daemon-reload"),
		"daemon-reload should not run when only the script changed, only when the drop-in was written")
}

func TestContainResolverSync_HelperSetsAllTempPaths(t *testing.T) {
	dir, _ := setupContainResolverTest(t)

	assert.True(t, strings.HasPrefix(containResolverListPath, dir), "containResolverListPath=%q not under %q", containResolverListPath, dir)
	assert.True(t, strings.HasPrefix(containResolverPolicyPath, dir), "containResolverPolicyPath=%q not under %q", containResolverPolicyPath, dir)
	assert.True(t, strings.HasPrefix(containResolverScriptDir, dir), "containResolverScriptDir=%q not under %q", containResolverScriptDir, dir)
	assert.True(t, strings.HasPrefix(containResolverScriptPath, dir), "containResolverScriptPath=%q not under %q", containResolverScriptPath, dir)
	assert.True(t, strings.HasPrefix(containResolverDropinDir, dir), "containResolverDropinDir=%q not under %q", containResolverDropinDir, dir)
	assert.True(t, strings.HasPrefix(containResolverDropinPath, dir), "containResolverDropinPath=%q not under %q", containResolverDropinPath, dir)
	assert.True(t, strings.HasPrefix(containResolverResolveDir, dir), "containResolverResolveDir=%q not under %q", containResolverResolveDir, dir)
	assert.True(t, strings.HasPrefix(containResolverResolveSock, dir), "containResolverResolveSock=%q not under %q", containResolverResolveSock, dir)
}

func TestContainResolverSync_SetfaclRemoveError(t *testing.T) {
	_, pcalls := setupContainResolverTest(t)
	ensureResolvePaths(t)

	params := containResolverSyncParams{
		Users: []containResolverSyncUser{
			{UID: 1001, Username: "alice"},
			{UID: 1002, Username: "bob"},
		},
	}
	_, err := callContainResolverSync(t, params)
	require.Nil(t, err)
	*pcalls = nil

	oldExec := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		*pcalls = append(*pcalls, name+" "+strings.Join(args, " "))
		if name == "setfacl" && len(args) > 0 && args[0] == "-x" {
			return exec.CommandContext(ctx, "false")
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { execCommandContext = oldExec })

	params.Users = []containResolverSyncUser{
		{UID: 1001, Username: "alice"},
	}
	_, ae := callContainResolverSync(t, params)
	require.NotNil(t, ae)
	assert.Equal(t, agentwire.CodeInternal, ae.Code)
	assert.Contains(t, ae.Message, "setfacl failed")

	listContent, _ := os.ReadFile(containResolverListPath)
	assert.Equal(t, "1001\n", string(listContent), "list file should be written even when setfacl -x fails")
	_, pe := os.Stat(containResolverPolicyPath)
	assert.NoError(t, pe, "policy file should be written even when setfacl -x fails")
	_, de := os.Stat(containResolverDropinPath)
	assert.NoError(t, de, "dropin should be written even when setfacl -x fails")
}

// breakContainScriptDir makes the script dir uncreatable (its parent is a regular file) and
// returns a func that restores the real paths.
func breakContainScriptDir(t *testing.T) func() {
	t.Helper()
	blocker := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocker, nil, 0600))
	realDir, realPath := containResolverScriptDir, containResolverScriptPath
	containResolverScriptDir = filepath.Join(blocker, "jabali")
	containResolverScriptPath = filepath.Join(containResolverScriptDir, "acl")
	return func() { containResolverScriptDir, containResolverScriptPath = realDir, realPath }
}

func TestContainResolverSync_DBusReloadSurvivesScriptWriteFailure(t *testing.T) {
	calls, _ := setupContainReloadTest(t)
	_, ae := callContainResolverSync(t, containReloadAlice)
	require.Nil(t, ae)
	setContainReloadPending(false, false)
	require.NoError(t, os.Remove(containResolverScriptPath))

	// Policy changes (new user) and is written; the script write then fails: early return.
	both := containResolverSyncParams{Users: []containResolverSyncUser{{UID: 1001, Username: "alice"}, {UID: 1002, Username: "bob"}}}
	restore := breakContainScriptDir(t)
	*calls = nil
	_, ae = callContainResolverSync(t, both)
	require.NotNil(t, ae)
	assert.Equal(t, 0, countCalls(*calls, "ReloadConfig"))

	restore()
	*calls = nil
	resp, ae := callContainResolverSync(t, both)
	require.Nil(t, ae)
	assert.False(t, resp.DBusChanged, "policy already on disk")
	assert.Equal(t, 1, countCalls(*calls, "ReloadConfig"))
}

func TestContainResolverSync_DaemonReloadSurvivesScriptWriteFailure(t *testing.T) {
	calls, _ := setupContainReloadTest(t)
	_, ae := callContainResolverSync(t, containReloadAlice)
	require.Nil(t, ae)
	setContainReloadPending(false, false)
	require.NoError(t, os.Remove(containResolverDropinPath))
	require.NoError(t, os.Remove(containResolverScriptPath))

	// Drop-in is rewritten; the script write then fails: early return.
	restore := breakContainScriptDir(t)
	*calls = nil
	_, ae = callContainResolverSync(t, containReloadAlice)
	require.NotNil(t, ae)
	assert.Equal(t, 0, countCalls(*calls, "systemctl daemon-reload"))

	restore()
	*calls = nil
	_, ae = callContainResolverSync(t, containReloadAlice)
	require.Nil(t, ae)
	assert.Equal(t, 1, countCalls(*calls, "systemctl daemon-reload"))
}
