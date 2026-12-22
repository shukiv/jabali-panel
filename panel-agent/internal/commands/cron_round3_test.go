package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/cronvalidate"
	"github.com/stretchr/testify/require"
)

func TestCronTenantServiceHasPAMNameRootHasNot(t *testing.T) {
	tenantCmds := []*cronvalidate.Command{{Argv: []string{"php", "/home/alice/site/a.php"}}}
	tenant := buildCronServiceContent(cronTestJob, "tasks", tenantCmds, "alice", []string{"/home/alice/site"}, "alice")
	require.Contains(t, tenant, "PAMName=jabali-cron")

	root := buildRootCronServiceContent(cronTestJob, "root-task", "php /root/t.php")
	require.NotContains(t, root, "PAMName=jabali-cron")
}

func TestEnsurePAMCronConfigExactAndIdempotent(t *testing.T) {
	env := newCronTestEnv(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(pamCronConfigPath), 0755))

	env.calls = nil
	raw, _ := json.Marshal(cronApplyParams{
		Username: "alice", JobID: cronTestJob, Name: "task",
		Schedule: "0 * * * *", Command: "php /home/alice/task.php",
		OwnedDocroots: []string{"/home/alice"},
	})
	_, err := cronApplyHandler(context.Background(), raw)
	require.NoError(t, err)

	data, err := os.ReadFile(pamCronConfigPath)
	require.NoError(t, err)
	require.Equal(t, "# jabali tenant cron jobs: sets the login uid only (no logind session).\nauth     required  pam_deny.so\naccount  required  pam_permit.so\nsession  optional  pam_loginuid.so\n", string(data))
	beforeInfo, _ := os.Stat(pamCronConfigPath)

	env.calls = nil
	raw2, _ := json.Marshal(cronApplyParams{
		Username: "alice", JobID: cronTestJob2, Name: "task2",
		Schedule: "0 * * * *", Command: "php /home/alice/task2.php",
		OwnedDocroots: []string{"/home/alice"},
	})
	_, err = cronApplyHandler(context.Background(), raw2)
	require.NoError(t, err)
	afterInfo, _ := os.Stat(pamCronConfigPath)
	require.Equal(t, beforeInfo.ModTime(), afterInfo.ModTime(), "PAM config should not be rewritten when equal")
}

func TestCronServiceEscapesPercentInTokensAndConditions(t *testing.T) {
	cmds := []*cronvalidate.Command{{Argv: []string{"php", "/home/alice/a%b/script.php"}}}
	unit := buildCronServiceContent(cronTestJob, "tasks", cmds, "alice", []string{"/home/alice/a%b"}, "alice")

	var execStartLine string
	for _, line := range strings.Split(unit, "\n") {
		if strings.HasPrefix(line, "ExecStart=") {
			execStartLine = line
			break
		}
	}
	require.NotEmpty(t, execStartLine, "expected an ExecStart= line in the unit")
	require.Contains(t, execStartLine, "'/home/alice/a%%b/script.php'")

	require.Contains(t, unit, "ConditionPathIsDirectory=/home/alice/a%%b")
}

func TestRemoveUserCronUnitsSweepsOneAccount(t *testing.T) {
	env := newCronTestEnv(t)
	writeTenantCron(t, cronTestJob, "alice")
	writeTenantCron(t, cronTestJob2, "alice")
	writeTenantCron(t, cronTestJob3, "bob")
	env.calls = nil

	removeUserCronUnits(context.Background(), "alice")

	for _, jid := range []string{cronTestJob, cronTestJob2} {
		require.NoFileExists(t, filepath.Join(env.sysCron, "jabali-cron-"+jid+".service"))
		require.NoFileExists(t, filepath.Join(env.sysCron, "jabali-cron-"+jid+".timer"))
	}
	require.FileExists(t, filepath.Join(env.sysCron, "jabali-cron-"+cronTestJob3+".service"))
	for _, c := range env.calls {
		joined := strings.Join(c, " ")
		if strings.Contains(joined, cronTestJob3) {
			t.Errorf("systemctl call touches another account's unit: %s", joined)
		}
	}
}
