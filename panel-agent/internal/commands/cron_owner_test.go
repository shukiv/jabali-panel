package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"github.com/stretchr/testify/require"
)

func registerUser(t *testing.T, name string) {
	t.Helper()
	cur, _ := user.Current()
	fake := &user.User{Username: name, Uid: cur.Uid, Gid: cur.Gid, HomeDir: "/home/" + name}
	prev := lookupCronUser
	lookupCronUser = func(n string) (*user.User, error) {
		if n == name {
			return fake, nil
		}
		return prev(n)
	}
	t.Cleanup(func() { lookupCronUser = prev })
}

func registerBob(t *testing.T) {
	t.Helper()
	registerUser(t, "bob")
}

// ---------- Ownership checks ----------

func TestCronApplyRefusesJobOwnedByAnotherAccount(t *testing.T) {
	env := newCronTestEnv(t)
	registerBob(t)
	writeTenantCron(t, cronTestJob, "alice")
	env.calls = nil
	before, err := os.ReadFile(filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".service"))
	require.NoError(t, err)

	raw, _ := json.Marshal(cronApplyParams{Username: "bob", JobID: cronTestJob, Name: "task", Schedule: "0 * * * *", Command: "php /home/bob/task.php"})
	_, err = cronApplyHandler(context.Background(), raw)
	require.Error(t, err)
	ae, ok := err.(*agentwire.AgentError)
	require.True(t, ok, "expected AgentError, got %T: %v", err, err)
	require.Equal(t, agentwire.CodeFailedPrecondition, ae.Code)
	after, _ := os.ReadFile(filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".service"))
	require.Equal(t, before, after, "file must not be touched")
	require.Empty(t, env.calls, "no systemctl calls")
}

func TestCronRemoveRefusesJobOwnedByAnotherAccount(t *testing.T) {
	env := newCronTestEnv(t)
	registerBob(t)
	writeTenantCron(t, cronTestJob, "alice")
	servicePath := filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".service")
	beforeCall := env.calls

	params, _ := json.Marshal(cronRemoveParams{UserID: "u1", Username: "bob", JobID: cronTestJob})
	_, err := cronRemoveHandler(context.Background(), params)
	require.Error(t, err)
	ae, ok := err.(*agentwire.AgentError)
	require.True(t, ok, "expected AgentError, got %T: %v", err, err)
	require.Equal(t, agentwire.CodeFailedPrecondition, ae.Code)
	require.FileExists(t, servicePath)
	require.Equal(t, beforeCall, env.calls, "no new systemctl calls")
}

func TestCronRunNowRefusesJobOwnedByAnotherAccount(t *testing.T) {
	env := newCronTestEnv(t)
	registerBob(t)
	writeTenantCron(t, cronTestJob, "alice")
	env.calls = nil

	raw, _ := json.Marshal(cronRunNowParams{
		Username:         "bob",
		JobID:            cronTestJob,
		Command:          "php /home/bob/task.php",
		RunAsRoot:        false,
		AccountSuspended: ptrBool(false),
		OwnedDocroots:    []string{"/home/bob"},
	})
	_, err := cronRunNowHandler(context.Background(), raw)
	require.Error(t, err)
	ae, ok := err.(*agentwire.AgentError)
	require.True(t, ok, "expected AgentError, got %T: %v", err, err)
	require.Equal(t, agentwire.CodeFailedPrecondition, ae.Code)
	require.Empty(t, env.calls, "no systemctl calls")
}

func TestCronStatusAndTailLogHideOtherAccountsJob(t *testing.T) {
	env := newCronTestEnv(t)
	registerBob(t)
	writeTenantCron(t, cronTestJob, "alice")
	env.calls = nil

	statusRaw, _ := json.Marshal(cronStatusParams{Username: "bob", JobID: cronTestJob, RunAsRoot: false})
	statusRes, err := cronStatusHandler(context.Background(), statusRaw)
	require.NoError(t, err)
	sr, ok := statusRes.(cronStatusResult)
	require.True(t, ok)
	require.False(t, sr.HasRun)

	tailRaw, _ := json.Marshal(cronTailLogParams{Username: "bob", JobID: cronTestJob, RunAsRoot: false})
	tailRes, err := cronTailLogHandler(context.Background(), tailRaw)
	require.NoError(t, err)
	tr, ok := tailRes.(*cronTailLogResponse)
	require.True(t, ok)
	require.Empty(t, tr.Log)
	require.Empty(t, env.calls, "no journalctl calls")
}

func TestCronStatusAndTailLogHideRootJobFromTenant(t *testing.T) {
	env := newCronTestEnv(t)
	rootApplyRaw, _ := json.Marshal(cronApplyParams{
		Username: "root", JobID: cronTestJob, Name: "root-task",
		Schedule: "0 * * * *", Command: "php /root/task.php",
		RunAsRoot: true, OwnedDocroots: []string{"/root"},
	})
	_, err := cronApplyHandler(context.Background(), rootApplyRaw)
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".service"))
	env.calls = nil

	statusRaw, _ := json.Marshal(cronStatusParams{Username: "alice", JobID: cronTestJob, RunAsRoot: false})
	statusRes, err := cronStatusHandler(context.Background(), statusRaw)
	require.NoError(t, err)
	sr, ok := statusRes.(cronStatusResult)
	require.True(t, ok)
	require.False(t, sr.HasRun)

	tailRaw, _ := json.Marshal(cronTailLogParams{Username: "alice", JobID: cronTestJob, RunAsRoot: false})
	tailRes, err := cronTailLogHandler(context.Background(), tailRaw)
	require.NoError(t, err)
	tr, ok := tailRes.(*cronTailLogResponse)
	require.True(t, ok)
	require.Empty(t, tr.Log)
	require.Empty(t, env.calls, "no journalctl calls")
}

func TestRootCronRefusesTenantUnit(t *testing.T) {
	env := newCronTestEnv(t)
	registerUser(t, "root")
	writeTenantCron(t, cronTestJob, "alice")
	servicePath := filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".service")

	t.Run("applyRootCron", func(t *testing.T) {
		env.calls = nil
		raw, _ := json.Marshal(cronApplyParams{
			Username: "root", JobID: cronTestJob, Name: "x",
			Schedule: "0 * * * *", Command: "php /root/task.php",
			RunAsRoot: true, OwnedDocroots: []string{"/root"},
		})
		_, err := cronApplyHandler(context.Background(), raw)
		require.Error(t, err)
		require.Equal(t, agentwire.CodeFailedPrecondition, codeOrEmpty(err), "got: %v", err)
	})

	t.Run("removeRootCron", func(t *testing.T) {
		env.calls = nil
		raw, _ := json.Marshal(cronRemoveParams{UserID: "admin1", Username: "root", JobID: cronTestJob, RunAsRoot: true})
		_, err := cronRemoveHandler(context.Background(), raw)
		require.Error(t, err)
		require.Equal(t, agentwire.CodeFailedPrecondition, codeOrEmpty(err), "got: %v", err)
		require.FileExists(t, servicePath)
	})

	t.Run("runNowRoot", func(t *testing.T) {
		env.calls = nil
		raw, _ := json.Marshal(cronRunNowParams{
			Username: "root", JobID: cronTestJob, Command: "php /root/task.php",
			RunAsRoot: true, AccountSuspended: ptrBool(false), OwnedDocroots: []string{"/root"},
		})
		_, err := cronRunNowHandler(context.Background(), raw)
		require.Error(t, err)
		require.Equal(t, agentwire.CodeFailedPrecondition, codeOrEmpty(err), "got: %v", err)
	})

	t.Run("tailLogRoot", func(t *testing.T) {
		env.calls = nil
		raw, _ := json.Marshal(cronTailLogParams{Username: "root", JobID: cronTestJob, RunAsRoot: true})
		res, err := cronTailLogHandler(context.Background(), raw)
		require.NoError(t, err)
		tr, ok := res.(*cronTailLogResponse)
		require.True(t, ok)
		require.Empty(t, tr.Log)
	})
}

// ---------- usernameRe validation ----------

func TestTenantCronPathsRejectBadUsernames(t *testing.T) {
	tests := []struct {
		username string
		label    string
	}{
		{"root", "root"},
		{"../x", "path traversal"},
		{"a\nUser=root", "embedded newline"},
	}

	for _, tc := range tests {
		t.Run(tc.label, func(t *testing.T) {
			t.Run("apply", func(t *testing.T) {
				raw, _ := json.Marshal(cronApplyParams{
					Username: tc.username, JobID: cronTestJob, Name: "t",
					Schedule: "0 * * * *", Command: "php /home/x/t.php",
				})
				_, err := cronApplyHandler(context.Background(), raw)
				require.Equal(t, agentwire.CodeInvalidArgument, codeOrEmpty(err))
			})
			t.Run("remove", func(t *testing.T) {
				raw, _ := json.Marshal(cronRemoveParams{UserID: "u1", Username: tc.username, JobID: cronTestJob})
				_, err := cronRemoveHandler(context.Background(), raw)
				require.Equal(t, agentwire.CodeInvalidArgument, codeOrEmpty(err))
			})
			t.Run("run_now", func(t *testing.T) {
				raw, _ := json.Marshal(cronRunNowParams{
					Username: tc.username, JobID: cronTestJob, Command: "php t.php",
					AccountSuspended: ptrBool(false),
				})
				_, err := cronRunNowHandler(context.Background(), raw)
				require.Equal(t, agentwire.CodeInvalidArgument, codeOrEmpty(err))
			})
			t.Run("tail_log", func(t *testing.T) {
				raw, _ := json.Marshal(cronTailLogParams{Username: tc.username, JobID: cronTestJob})
				_, err := cronTailLogHandler(context.Background(), raw)
				require.Equal(t, agentwire.CodeInvalidArgument, codeOrEmpty(err))
			})
		})
	}
}

func codeOrEmpty(err error) string {
	ae, ok := err.(*agentwire.AgentError)
	if !ok {
		return ""
	}
	return ae.Code
}

// ---------- removeCronUnit ----------

func TestRemoveCronUnitDisablesBeforeDelete(t *testing.T) {
	env := newCronTestEnv(t)
	writeTenantCron(t, cronTestJob, "alice")
	env.calls = nil

	_, err := cronRemove(t, cronTestJob)
	require.NoError(t, err)
	require.NotEmpty(t, env.calls)
	first := strings.Join(env.calls[0], " ")
	require.Contains(t, first, "disable --now")
	require.Contains(t, first, "jabali-cron-"+cronTestJob+".timer")
	require.NoFileExists(t, filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".service"))
	require.NoFileExists(t, filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".timer"))
	last := strings.Join(env.calls[len(env.calls)-1], " ")
	require.Contains(t, last, "daemon-reload")
}

func TestRemoveCronUnitNotLoadedIsNotAnError(t *testing.T) {
	env := newCronTestEnv(t)
	writeTenantCron(t, cronTestJob, "alice")
	env.fail = func(args []string) string {
		if strings.Contains(strings.Join(args, " "), "disable --now") {
			return "Unit jabali-cron-" + cronTestJob + ".timer not loaded."
		}
		return ""
	}
	_, err := cronRemove(t, cronTestJob)
	require.NoError(t, err)
	require.NoFileExists(t, filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".service"))
}

func TestCronRunNowRootJobIsNotRefused(t *testing.T) {
	env := newCronTestEnv(t)
	registerUser(t, "root")
	rootService := filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".service")
	require.NoError(t, os.WriteFile(rootService, []byte("[Service]\nExecStart=/bin/true\n"), 0644))
	env.calls = nil

	raw, _ := json.Marshal(cronRunNowParams{
		Username:         "root",
		JobID:            cronTestJob,
		Command:          "php /root/task.php",
		RunAsRoot:        true,
		AccountSuspended: ptrBool(false),
		OwnedDocroots:    []string{"/root"},
	})
	_, err := cronRunNowHandler(context.Background(), raw)
	require.NoError(t, err)
	require.NotEmpty(t, env.calls, "expected mock to record calls")
}

func TestRemoveCronUnitFilesGoneWhenDisableFails(t *testing.T) {
	env := newCronTestEnv(t)
	writeTenantCron(t, cronTestJob, "alice")
	env.fail = func(args []string) string {
		if strings.Contains(strings.Join(args, " "), "disable --now") {
			return "Failed to connect to bus: Connection refused"
		}
		return ""
	}
	_, err := cronRemove(t, cronTestJob)
	require.Error(t, err)
	require.NoFileExists(t, filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".service"))
	require.NoFileExists(t, filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob+".timer"))
}
