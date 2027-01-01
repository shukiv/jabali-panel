package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"github.com/stretchr/testify/require"
)

func TestUserSliceEnsureManagerMask(t *testing.T) {
	setupUserSliceEnsureLifecycle(t, "alice", "root", "system")
	root := t.TempDir()
	t.Setenv("JABALI_SYSTEMD_ROOT", root)
	orig := runCmd
	t.Cleanup(func() { runCmd = orig })
	var calls []string
	active := true
	runCmd = func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
		cmd := name + " " + strings.Join(args, " ")
		calls = append(calls, cmd)
		switch cmd {
		case "id -u system":
			return []byte("999"), nil, nil
		case "id -u alice", "id -u root":
			return []byte("1001"), nil, nil
		case "id -nG alice":
			return []byte("jabali-redis-clients"), nil, nil
		case "systemctl stop user@1001.service":
			active = false
		case "systemctl is-active --quiet user@1001.service":
			if !active {
				return nil, nil, errors.New("inactive")
			}
		case "loginctl disable-linger alice":
			if !active {
				return nil, []byte("already disabled"), errors.New("disabled")
			}
		}
		return nil, nil, nil
	}
	for _, name := range []string{"root", "system"} {
		_, err := userSliceEnsureHandler(context.Background(), []byte(`{"username":"`+name+`"}`))
		if err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	require.NoFileExists(t, filepath.Join(root, "user@999.service"))
	mask := filepath.Join(root, "user@1001.service")
	require.NoError(t, os.WriteFile(mask, []byte("old"), 0644))
	require.NoError(t, os.MkdirAll(mask+".d", 0755))
	require.NoError(t, os.WriteFile(filepath.Join(mask+".d", "jabali.conf"), nil, 0644))
	ensure := func() bool {
		res, err := userSliceEnsureHandler(context.Background(), []byte(`{"username":"alice"}`))
		require.NoError(t, err)
		return res.(*userSliceEnsureResponse).NoChange
	}
	calls = nil
	require.False(t, ensure())
	require.Contains(t, calls, "loginctl disable-linger alice")
	require.NotContains(t, calls, "loginctl enable-linger alice")
	require.Contains(t, calls, "systemctl stop user@1001.service")
	require.Contains(t, calls, "systemctl daemon-reload")
	target, err := os.Readlink(mask)
	require.NoError(t, err)
	require.Equal(t, "/dev/null", target)
	require.NoDirExists(t, mask+".d")
	before, err := os.Lstat(mask)
	require.NoError(t, err)
	calls = nil
	require.True(t, ensure())
	require.NotContains(t, calls, "systemctl daemon-reload")
	require.NotContains(t, calls, "systemctl stop user@1001.service")
	require.NotContains(t, calls, "loginctl enable-linger alice")
	after, err := os.Lstat(mask)
	require.NoError(t, err)
	require.True(t, os.SameFile(before, after))
}

func TestUserDeleteManagerMask(t *testing.T) {
	for _, target := range []string{"/dev/null", "other", ""} {
		setupUserDeleteLockTest(t, false)
		path := filepath.Join(systemdRoot(), "user@1001.service")
		if target == "" {
			require.NoError(t, os.WriteFile(path, nil, 0644))
		} else {
			require.NoError(t, os.Symlink(target, path))
		}
		_, err := userDeleteHandler(context.Background(), []byte(`{"username":"alice","expected_uid":1001}`))
		require.NoError(t, err)
		_, err = os.Lstat(path)
		if target == "/dev/null" {
			require.ErrorIs(t, err, os.ErrNotExist)
		} else {
			require.NoError(t, err)
		}
	}
}

func TestUserDeleteRemovesTenantCronUnits(t *testing.T) {
	setupUserDeleteLockTest(t, false)
	old := rootCronUnitDir
	useTempCronEnvDir(t)
	rootCronUnitDir = systemdRoot()
	t.Cleanup(func() { rootCronUnitDir = old })
	writeTenantCron(t, cronTestJob, "alice")
	writeTenantCron(t, cronTestJob2, "bob")
	_, err := userDeleteHandler(context.Background(), []byte(`{"username":"alice","expected_uid":1001}`))
	require.NoError(t, err)
	for _, ext := range []string{".service", ".timer"} {
		require.NoFileExists(t, filepath.Join(rootCronUnitDir, "jabali-cron-"+cronTestJob+ext))
		require.FileExists(t, filepath.Join(rootCronUnitDir, "jabali-cron-"+cronTestJob2+ext))
	}
}

func TestUserDeleteExit12FallbackStillCleansUp(t *testing.T) {
	setupUserDeleteLockTest(t, false)
	root := systemdRoot()
	oldCron := rootCronUnitDir
	useTempCronEnvDir(t)
	rootCronUnitDir = root
	t.Cleanup(func() { rootCronUnitDir = oldCron })
	oldHome := userDeleteHomeRoot
	homeRoot := t.TempDir()
	userDeleteHomeRoot = homeRoot
	t.Cleanup(func() { userDeleteHomeRoot = oldHome })
	require.NoError(t, os.MkdirAll(filepath.Join(homeRoot, "alice"), 0755))

	prevExec := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "userdel" {
			return exec.CommandContext(ctx, "sh", "-c", "exit 12")
		}
		return prevExec(ctx, name, args...)
	}
	t.Cleanup(func() { execCommandContext = prevExec })

	require.NoError(t, os.Symlink("/dev/null", filepath.Join(root, "user@1001.service")))
	writeTenantCron(t, cronTestJob, "alice")
	writeTenantCron(t, cronTestJob2, "bob")

	_, err := userDeleteHandler(context.Background(), []byte(`{"username":"alice","expected_uid":1001,"remove_home":true}`))
	require.NoError(t, err)

	require.NoDirExists(t, filepath.Join(homeRoot, "alice"))
	for _, ext := range []string{".service", ".timer"} {
		require.NoFileExists(t, filepath.Join(rootCronUnitDir, "jabali-cron-"+cronTestJob+ext))
		require.FileExists(t, filepath.Join(rootCronUnitDir, "jabali-cron-"+cronTestJob2+ext))
	}
	_, err = os.Lstat(filepath.Join(root, "user@1001.service"))
	require.True(t, os.IsNotExist(err))
}

func TestUserRenameRemovesOldNameCronUnits(t *testing.T) {
	env := newCronTestEnv(t)
	registerBob(t)
	setupUserSliceEnsureLifecycle(t, "alice", "bob")
	t.Setenv("JABALI_SYSTEMD_ROOT", env.sysCron)
	origRunCmd := runCmd
	t.Cleanup(func() { runCmd = origRunCmd })
	runCmd = func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
		if name == "id" && len(args) >= 2 && args[0] == "-u" {
			return []byte("1001"), nil, nil
		}
		if name == "systemctl" && len(args) >= 2 && args[0] == "is-active" {
			return nil, nil, errors.New("inactive")
		}
		return nil, nil, nil
	}

	writeTenantCron(t, cronTestJob, "alice")
	writeTenantCron(t, cronTestJob2, "bob")
	env.calls = nil
	env.fail = func(args []string) string {
		if len(args) >= 2 && args[0] == "id" && args[1] == "bob" {
			return "no such user"
		}
		return ""
	}

	params, _ := json.Marshal(userRenameParams{OldUsername: "alice", NewUsername: "bob", UID: 1001})
	_, err := userRenameHandler(context.Background(), params)
	require.NoError(t, err)

	for _, ext := range []string{".service", ".timer"} {
		require.NoFileExists(t, filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+ext))
		require.FileExists(t, filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob2+ext))
	}
	var hasDisable, hasStop bool
	for _, c := range env.calls {
		joined := strings.Join(c, " ")
		if strings.Contains(joined, "disable --now") && strings.Contains(joined, "jabali-cron-"+cronTestJob+".timer") {
			hasDisable = true
		}
		if len(c) >= 2 && c[0] == "systemctl" && c[1] == "stop" && strings.Contains(joined, "jabali-cron-"+cronTestJob+".service") {
			hasStop = true
		}
	}
	require.True(t, hasDisable, "expected disable --now call for removed unit")
	require.True(t, hasStop, "expected stop call for removed unit")
}

func TestUserRenameThenApplyUnderNewName(t *testing.T) {
	env := newCronTestEnv(t)
	registerBob(t)
	setupUserSliceEnsureLifecycle(t, "alice", "bob")
	t.Setenv("JABALI_SYSTEMD_ROOT", env.sysCron)
	origRunCmd := runCmd
	t.Cleanup(func() { runCmd = origRunCmd })
	runCmd = func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
		if name == "id" && len(args) >= 2 && args[0] == "-u" {
			return []byte("1001"), nil, nil
		}
		if name == "systemctl" && len(args) >= 2 && args[0] == "is-active" {
			return nil, nil, errors.New("inactive")
		}
		return nil, nil, nil
	}

	writeTenantCron(t, cronTestJob, "alice")
	env.calls = nil
	env.fail = func(args []string) string {
		if len(args) >= 2 && args[0] == "id" && args[1] == "bob" {
			return "no such user"
		}
		return ""
	}

	params, _ := json.Marshal(userRenameParams{OldUsername: "alice", NewUsername: "bob", UID: 1001})
	_, err := userRenameHandler(context.Background(), params)
	require.NoError(t, err)
	require.NoFileExists(t, filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".service"))

	env.calls = nil
	raw, _ := json.Marshal(cronApplyParams{
		Username: "bob", JobID: cronTestJob, Name: "task",
		Schedule: "0 * * * *", Command: "php /home/bob/task.php",
		OwnedDocroots: []string{"/home/bob"},
	})
	_, err = cronApplyHandler(context.Background(), raw)
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".service"))
}

func TestUserSliceEnsureStopFailureIsAnError(t *testing.T) {
	setupUserSliceEnsureLifecycle(t, "alice")
	root := t.TempDir()
	t.Setenv("JABALI_SYSTEMD_ROOT", root)
	orig := runCmd
	t.Cleanup(func() { runCmd = orig })
	runCmd = func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
		cmd := name + " " + strings.Join(args, " ")
		switch {
		case cmd == "id -u alice":
			return []byte("1001"), nil, nil
		case cmd == "id -nG alice":
			return []byte("jabali-redis-clients"), nil, nil
		case strings.HasPrefix(cmd, "systemctl is-active --quiet user@"):
			return nil, nil, nil
		case strings.HasPrefix(cmd, "systemctl stop user@"):
			return nil, nil, errors.New("stop failed")
		default:
			return nil, nil, nil
		}
	}
	_, err := userSliceEnsureHandler(context.Background(), []byte(`{"username":"alice"}`))
	require.Error(t, err)
	ae, ok := err.(*agentwire.AgentError)
	require.True(t, ok, "expected AgentError, got %T: %v", err, err)
	require.Equal(t, agentwire.CodeInternal, ae.Code)
	require.Contains(t, ae.Message, "stop user@1001.service")
}

func TestAccountRestoreAppliesManagerMask(t *testing.T) {
	setupUserSliceEnsureLifecycle(t, "alice")
	root := t.TempDir()
	t.Setenv("JABALI_SYSTEMD_ROOT", root)
	orig := runCmd
	t.Cleanup(func() { runCmd = orig })
	runCmd = func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
		cmd := name + " " + strings.Join(args, " ")
		switch {
		case cmd == "id -u alice":
			return []byte("1001"), nil, nil
		case cmd == "id -nG alice":
			return []byte("jabali-redis-clients"), nil, nil
		case strings.HasPrefix(cmd, "systemctl is-active --quiet user@"):
			return nil, nil, errors.New("inactive")
		default:
			return nil, nil, nil
		}
	}
	require.NoError(t, ensureUserSliceAndMaskAfterRestore(context.Background(), "alice"))
	mask := filepath.Join(root, "user@1001.service")
	target, err := os.Readlink(mask)
	require.NoError(t, err)
	require.Equal(t, "/dev/null", target)
}
