package commands

import (
	"context"
	"encoding/json"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/cronvalidate"
	"github.com/stretchr/testify/require"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCronTenantServiceIdentity(t *testing.T) {
	cmds := []*cronvalidate.Command{{Argv: []string{"php", "/home/alice/site/a.php"}}, {Argv: []string{"node", "/home/alice/task.js"}}}
	unit := buildCronServiceContent(cronTestJob, cmds, "alice", []string{"/home/alice/site"}, "alice")
	_, service, ok := strings.Cut(unit, "[Service]\n")
	require.True(t, ok)
	for _, line := range []string{"User=alice", "Group=alice", "Slice=jabali-user-alice.slice", "WorkingDirectory=~", "Type=oneshot", "SyslogIdentifier=jabali-cron-" + cronTestJob, "PAMName=jabali-cron"} {
		require.Contains(t, strings.Split(service, "\n"), line)
	}
	require.Contains(t, unit, "ConditionPathIsDirectory=/home/alice/site\n")
	require.NotContains(t, unit, "NoNewPrivileges")
	require.Equal(t, len(cmds), strings.Count(unit, "\nExecStart="))
	require.Equal(t, len(cmds), strings.Count(unit, "\nExecStart=/usr/local/bin/jabali-ssh-shell --exec-spec "))
}

func TestCronTenantServiceNoUserSpecifiers(t *testing.T) {
	cmds := []*cronvalidate.Command{{Argv: []string{"php", "/home/alice/site/a.php"}}}
	unit := buildCronServiceContent(cronTestJob, cmds, "alice", []string{"/home/alice/site"}, "alice")
	require.NotContains(t, unit, "%h")
	require.NotContains(t, unit, "%u")
	require.NotContains(t, unit, "%U")
	require.NotContains(t, unit, "%t")
	require.NotContains(t, unit, "default.target")
}

func cronSystemEnv(t *testing.T) *cronTestEnv {
	t.Helper()
	e := newCronTestEnv(t)
	old := rootCronUnitDir
	rootCronUnitDir = t.TempDir()
	t.Cleanup(func() { rootCronUnitDir = old })
	oldPam := pamCronConfigPath
	pamCronConfigPath = filepath.Join(rootCronUnitDir, "pam.d", "jabali-cron")
	os.MkdirAll(filepath.Dir(pamCronConfigPath), 0755)
	t.Cleanup(func() { pamCronConfigPath = oldPam })
	// The test accounts are not real OS users: nobody is in the deny group.
	fakeDenyGroup(t, false, nil)
	return e
}

func applyTenantCron(t *testing.T) *cronApplyResponse {
	t.Helper()
	raw, _ := json.Marshal(cronApplyParams{Username: "alice", JobID: cronTestJob, Name: "task", Schedule: "0 * * * *", Command: "python3 /home/alice/task.py"})
	got, err := cronApplyHandler(context.Background(), raw)
	require.NoError(t, err)
	return got.(*cronApplyResponse)
}

func checkLegacyGone(t *testing.T, env *cronTestEnv) {
	t.Helper()
	base := "jabali-cron-" + cronTestJob
	for _, path := range []string{base + ".service", base + ".timer", "timers.target.wants/" + base + ".timer"} {
		_, err := os.Lstat(filepath.Join(env.unitsDir(), path))
		require.ErrorIs(t, err, os.ErrNotExist)
	}
}

func TestCronApplySystemUnits(t *testing.T) {
	env := cronSystemEnv(t)
	cronTestSetUID(t, "1001")
	plant(t, env.unitsDir(), cronTestJob, true)
	plant(t, env.unitsDir(), cronTestJob2, true)
	got := applyTenantCron(t)
	checkLegacyGone(t, env)
	require.FileExists(t, filepath.Join(env.unitsDir(), cronUnitName(cronTestJob2)))
	base := filepath.Join(rootCronUnitDir, "jabali-cron-"+cronTestJob)
	require.Equal(t, base+".service", got.ServicePath)
	require.Equal(t, base+".timer", got.TimerPath)
	for _, p := range []string{got.ServicePath, got.TimerPath} {
		info, err := os.Lstat(p)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0644), info.Mode())
	}
	group, err := user.LookupGroupId(currentUserOrSkip(t).Gid)
	require.NoError(t, err)
	service, err := os.ReadFile(got.ServicePath)
	require.NoError(t, err)
	require.Contains(t, string(service), "\nGroup="+group.Name+"\n")
	timer, err := os.ReadFile(got.TimerPath)
	require.NoError(t, err)
	require.Contains(t, string(timer), "[Install]\nWantedBy=timers.target")
	require.Equal(t, [][]string{
		{"systemctl", "stop", "user@1001.service"},
		{"systemctl", "daemon-reload"},
		{"systemctl", "enable", "--now", filepath.Base(got.TimerPath)},
	}, env.calls)
	f := &cronExecFake{showBefore: "ActiveState=active\nUnitFileState=enabled"}
	f.install(t)
	require.True(t, applyTenantCron(t).NoChange)
	require.Equal(t, [][]string{{"systemctl", "show", filepath.Base(got.TimerPath), "--no-pager", "-p", "ActiveState", "-p", "UnitFileState"}}, f.calls)
	require.NoError(t, os.Remove(got.TimerPath))
	require.False(t, applyTenantCron(t).NoChange)
	require.FileExists(t, got.TimerPath)
}

func TestCronApplySystemSkipsSymlinks(t *testing.T) {
	for _, where := range []string{"outside", "relative"} {
		t.Run(where, func(t *testing.T) {
			env := cronSystemEnv(t)
			target := t.TempDir()
			link := target
			if where == "relative" {
				target = filepath.Join(env.home, "other")
				link = "../other"
			}
			plant(t, filepath.Join(target, "user"), cronTestJob, true)
			require.NoError(t, os.Mkdir(filepath.Join(env.home, ".config"), 0755))
			require.NoError(t, os.Symlink(link, filepath.Join(env.home, ".config", "systemd")))
			got := applyTenantCron(t)
			require.Equal(t, rootCronUnitDir, filepath.Dir(got.ServicePath))
			require.FileExists(t, got.ServicePath)
			require.FileExists(t, filepath.Join(target, "user", cronUnitName(cronTestJob)))
		})
	}
}

func writeTenantCron(t *testing.T, id, username string) {
	t.Helper()
	plant(t, rootCronUnitDir, id, false)
	require.NoError(t, os.WriteFile(filepath.Join(rootCronUnitDir, cronUnitName(id)), []byte("[Service]\nUser="+username+"\n"), 0644))
}

func TestCronRemoveSystemAndLegacy(t *testing.T) {
	env := cronSystemEnv(t)
	cronTestSetUID(t, "1001")
	writeTenantCron(t, cronTestJob, "alice")
	plant(t, env.unitsDir(), cronTestJob, true)
	_, err := cronRemove(t, cronTestJob)
	require.NoError(t, err)
	checkLegacyGone(t, env)
	require.NoFileExists(t, filepath.Join(rootCronUnitDir, cronUnitName(cronTestJob)))
	require.NoFileExists(t, filepath.Join(rootCronUnitDir, "jabali-cron-"+cronTestJob+".timer"))
	require.Equal(t, [][]string{
		{"systemctl", "disable", "--now", "jabali-cron-" + cronTestJob + ".timer"},
		{"systemctl", "daemon-reload"},
		{"systemctl", "stop", "user@1001.service"},
	}, env.calls)
}

func TestCronStopRunsByAccount(t *testing.T) {
	env := cronSystemEnv(t)
	writeTenantCron(t, cronTestJob, "alice")
	writeTenantCron(t, cronTestJob2, "alice2")
	plant(t, rootCronUnitDir, cronTestJob3, false)
	ids, err := cronList(t, "alice")
	require.NoError(t, err)
	require.Equal(t, []string{cronTestJob}, ids)
	res, err := cronStopRunsHandler(context.Background(), []byte(`{"username":"alice"}`))
	require.NoError(t, err)
	require.Equal(t, map[string]any{"stopped": true}, res)
	require.Equal(t, [][]string{
		{"systemctl", "disable", "--now", "jabali-cron-" + cronTestJob + ".timer"},
		{"systemctl", "stop", cronUnitName(cronTestJob)},
	}, env.calls)
}

func TestCronRunNowDisabledTenant(t *testing.T) {
	env := cronSystemEnv(t)
	record := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "systemd-run" {
			deadline, ok := ctx.Deadline()
			require.True(t, ok)
			require.WithinDuration(t, time.Now().Add(5*time.Minute), deadline, 2*time.Second)
		}
		return record(ctx, name, args...)
	}
	_, err := runNowAs(t, context.Background(), map[string]any{"username": "alice", "command": "python3 /home/alice/task.py"})
	require.NoError(t, err)
	require.Equal(t, "systemctl", env.calls[0][0])
	// The run has its own unit; the same unit is stopped when it ends.
	unit := strings.TrimPrefix(env.calls[1][5], "--unit=")
	require.Regexp(t, `^jabali-runnow-alice-[0-9]+\.scope$`, unit)
	require.Equal(t, []string{"systemd-run", "--scope", "--quiet", "--collect", "--slice=jabali-user-alice.slice", "--unit=" + unit, "--description=Jabali cron run-now " + runNowTestJobID, "--property=TimeoutStopSec=5", "--", runuserBin, "-u", "alice", "--", "/usr/local/bin/jabali-ssh-shell", "--exec", "python3", "/home/alice/task.py"}, env.calls[1])
	require.Equal(t, []string{"systemctl", "stop", unit}, env.calls[2])
}
