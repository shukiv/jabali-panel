package commands

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/cronvalidate"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/execspec"
	"github.com/stretchr/testify/require"
)

func checkCronSpecArgs(t *testing.T, cmds []*cronvalidate.Command) {
	t.Helper()
	const home = "/home/alice"
	env, err := buildCronEnv(cmds, home)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSuffix(string(env), "\n"), "\n")
	require.Len(t, lines, len(cmds))
	for i, cmd := range cmds {
		spec, err := execspec.Decode(strings.TrimPrefix(lines[i], fmt.Sprintf("JABALI_EXEC_SPEC_%d=", i)))
		require.NoError(t, err)
		require.Equal(t, cmd.Argv, spec.Argv)
	}
}

func applyCronSpec(t *testing.T, p cronApplyParams) *cronApplyResponse {
	t.Helper()
	raw, err := json.Marshal(p)
	require.NoError(t, err)
	resp, err := cronApplyHandler(context.Background(), raw)
	require.NoError(t, err)
	return resp.(*cronApplyResponse)
}

func readCronSpecFiles(t *testing.T, jobID string, resp *cronApplyResponse) (string, []string) {
	t.Helper()
	path := filepath.Join(cronEnvDir, jobID+".env")
	for name, mode := range map[string]os.FileMode{cronEnvDir: 0o700, path: 0o600} {
		fi, err := os.Lstat(name)
		require.NoError(t, err)
		require.Equal(t, mode, fi.Mode().Perm())
		st := fi.Sys().(*syscall.Stat_t)
		require.Equal(t, os.Geteuid(), int(st.Uid))
		require.Equal(t, os.Getegid(), int(st.Gid))
	}
	env, err := os.ReadFile(path)
	require.NoError(t, err)
	data, err := os.ReadFile(resp.ServicePath)
	require.NoError(t, err)
	unit := string(data)
	require.Contains(t, unit, "\nEnvironmentFile="+path+"\n")
	require.Equal(t, 1, strings.Count(unit, "EnvironmentFile="))
	require.Equal(t, 2, strings.Count(unit, "\nExecStart="))
	lines := strings.Split(strings.TrimSuffix(string(env), "\n"), "\n")
	require.Len(t, lines, 2)
	return unit, lines
}

func TestCronTenantSpec(t *testing.T) {
	env := newCronTestEnv(t)
	const url = "https://example.com/tick?task=nightly"
	p := cronApplyParams{
		Username: "alice", JobID: cronTestJob, Name: "Evening updates", Schedule: "0 * * * *",
		Command:       "wp --path=/home/alice/site plugin list\ncurl --silent " + url,
		OwnedDocroots: []string{"/home/alice/site"}, OwnedDomains: []string{"example.com"},
	}
	unit, lines := readCronSpecFiles(t, p.JobID, applyCronSpec(t, p))
	require.Contains(t, unit, "\nDescription=Jabali cron job "+p.JobID+"\n")
	for _, token := range append(strings.Fields(p.Command), p.Name, "example.com", "nightly") {
		require.NotContains(t, unit, token)
	}
	require.Contains(t, unit, "\nExecStart=/usr/local/bin/jabali-ssh-shell --exec-spec 0\nExecStart=/usr/local/bin/jabali cron http-trigger --url-env 1\n")
	spec, err := execspec.Decode(strings.TrimPrefix(lines[0], "JABALI_EXEC_SPEC_0="))
	require.NoError(t, err)
	require.Equal(t, execspec.Spec{V: 1, Argv: []string{"wp", "--path=/home/alice/site", "plugin", "list"}, Workdir: env.home}, spec)
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(lines[1], "JABALI_HTTP_TRIGGER_URL_1="))
	require.NoError(t, err)
	require.Equal(t, url, string(decoded))
}

func TestCronRootSpec(t *testing.T) {
	newCronTestEnv(t)
	p := cronApplyParams{
		Username: "root", RunAsRoot: true, JobID: cronTestJob, Name: "Evening report", Schedule: "0 * * * *",
		Command: "  php /root/generate.php  \n\n# next\n python3 /root/report.py  ",
	}
	unit, lines := readCronSpecFiles(t, p.JobID, applyCronSpec(t, p))
	require.Contains(t, unit, "\nDescription=Jabali root cron job "+p.JobID+"\n")
	require.NotContains(t, unit, p.Name)
	require.Contains(t, unit, "\nExecStart=/usr/local/bin/jabali-ssh-shell --exec-root-line 0\nExecStart=/usr/local/bin/jabali-ssh-shell --exec-root-line 1\n")
	for i, line := range []string{"php /root/generate.php", "python3 /root/report.py"} {
		require.NotContains(t, unit, line)
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(lines[i], fmt.Sprintf("JABALI_ROOT_CRON_%d=", i)))
		require.NoError(t, err)
		require.Equal(t, line, string(decoded))
	}
}

func TestCronSpecNoChange(t *testing.T) {
	newCronTestEnv(t)
	p := cronApplyParams{Username: "alice", JobID: cronTestJob, Name: "Daily", Schedule: "0 1 * * *", Command: "php /home/alice/task.php"}
	resp := applyCronSpec(t, p)
	path := cronEnvPath(p.JobID)
	before := map[string]os.FileInfo{}
	for _, name := range []string{path, resp.ServicePath, resp.TimerPath} {
		fi, err := os.Stat(name)
		require.NoError(t, err)
		before[name] = fi
	}
	checkFiles := func(changed bool) {
		t.Helper()
		for name, fi := range before {
			after, err := os.Stat(name)
			require.NoError(t, err)
			require.Equal(t, changed && name == path, !os.SameFile(fi, after), name)
		}
	}
	f := &cronExecFake{showBefore: "ActiveState=active\nUnitFileState=enabled", showAfter: "ActiveState=active\nUnitFileState=enabled"}
	f.install(t)
	require.True(t, applyCronSpec(t, p).NoChange)
	checkFiles(false)
	p.Command += " daily"
	require.False(t, applyCronSpec(t, p).NoChange)
	checkFiles(true)
	require.NoError(t, os.Remove(path))
	require.False(t, applyCronSpec(t, p).NoChange)
	require.FileExists(t, path)
	require.NoError(t, os.Chmod(path, 0o644))
	require.NoError(t, os.Chmod(cronEnvDir, 0o755))
	require.False(t, applyCronSpec(t, p).NoChange)
	for name, mode := range map[string]os.FileMode{cronEnvDir: 0o700, path: 0o600} {
		fi, err := os.Stat(name)
		require.NoError(t, err)
		require.Equal(t, mode, fi.Mode().Perm())
	}
}

func TestCronRemoveSpec(t *testing.T) {
	for _, root := range []bool{false, true} {
		for _, orphan := range []bool{false, true} {
			t.Run(fmt.Sprintf("root=%t/orphan=%t", root, orphan), func(t *testing.T) {
				newCronTestEnv(t)
				p := cronApplyParams{Username: "alice", JobID: cronTestJob, Name: "Daily", Schedule: "0 1 * * *", Command: "php -v", RunAsRoot: root}
				if root {
					p.Username = "root"
				}
				resp := applyCronSpec(t, p)
				if orphan {
					require.NoError(t, os.Remove(resp.ServicePath))
					require.NoError(t, os.Remove(resp.TimerPath))
				}
				raw, err := json.Marshal(cronRemoveParams{Username: p.Username, JobID: p.JobID, RunAsRoot: root})
				require.NoError(t, err)
				got, err := cronRemoveHandler(context.Background(), raw)
				require.NoError(t, err)
				require.False(t, got.(*cronRemoveResponse).NoChange)
				require.NoFileExists(t, cronEnvPath(p.JobID))
			})
		}
	}
}

func TestCronSpecRefusesSymlinkedDirectory(t *testing.T) {
	env := newCronTestEnv(t)
	outside := t.TempDir()
	target := filepath.Join(outside, cronTestJob+".env")
	require.NoError(t, os.WriteFile(target, []byte("keep"), 0o600))
	require.NoError(t, os.Symlink(outside, cronEnvDir))
	raw, err := json.Marshal(cronApplyParams{Username: "alice", JobID: cronTestJob, Name: "Daily", Schedule: "0 1 * * *", Command: "php -v"})
	require.NoError(t, err)
	_, err = cronApplyHandler(context.Background(), raw)
	require.Error(t, err)
	_, err = cronRemove(t, cronTestJob)
	require.Error(t, err)
	require.Empty(t, env.calls)
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "keep", string(got))
}
