package commands

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

func TestNSExecCommand_ArgvSysProcAttrEnvNil(t *testing.T) {
	withRealExec(t)
	cmd := nsexecCommand(context.Background(), "/var/lib/jabali/docker-apps/blog", "restic", "backup", "/x", "--json")
	want := []string{"/proc/self/exe", "backup-nsexec", "--root", "/var/lib/jabali/docker-apps/blog", "--", "restic", "backup", "/x", "--json"}
	if cmd.Path != "/proc/self/exe" || !reflect.DeepEqual(cmd.Args, want) {
		t.Fatalf("argv = %q (path %q), want %q", cmd.Args, cmd.Path, want)
	}
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.Unshareflags&syscall.CLONE_NEWNS == 0 {
		t.Fatalf("SysProcAttr must unshare the mount namespace, got %#v", cmd.SysProcAttr)
	}
	if cmd.Env != nil {
		t.Fatalf("nsexecCommand must leave Env alone, got %d entries", len(cmd.Env))
	}
	if cmd.Cancel == nil || cmd.WaitDelay != backup.CancelGrace {
		t.Fatal("cancel must go through backup.StopGracefully")
	}
}

func TestNSExec_ValidateRoot_DockerAppsParent(t *testing.T) {
	fakeLstat(t, os.ModeDir|0o755)
	if err := validateNSExecRoot(dockerAppDataRoot); err != nil {
		t.Fatalf("the docker-apps parent must be accepted: %v", err)
	}
	for _, bad := range []string{"/var/lib/jabali", dockerAppDataRoot + "/", "/var/lib"} {
		if err := validateNSExecRoot(bad); err == nil {
			t.Errorf("validateNSExecRoot(%q) accepted", bad)
		}
	}
	fakeLstat(t, os.ModeSymlink|0o777)
	if err := validateNSExecRoot(dockerAppDataRoot); err == nil {
		t.Fatal("a link at the docker-apps parent must be refused")
	}
	fakeLstat(t, 0o644)
	if err := validateNSExecRoot(dockerAppDataRoot); err == nil {
		t.Fatal("a file at the docker-apps parent must be refused")
	}
}

func TestDockerAppBackup_ResticRunsThroughHelper(t *testing.T) {
	cmds := captureNSExecRun(t, nil)
	dir := filepath.Join(dockerAppDataRoot, "blog")
	env := []string{"RESTIC_REPOSITORY=/r", "RESTIC_PASSWORD_FILE=/p"}
	if _, err := runDockerAppRestic(context.Background(), dir, "blog", "manual", env); err != nil {
		t.Fatal(err)
	}
	got := (*cmds)[0]
	wantHead := []string{"/proc/self/exe", "backup-nsexec", "--root", dir, "--", "restic", "backup", dir}
	if !reflect.DeepEqual(got.Args[:len(wantHead)], wantHead) {
		t.Fatalf("argv = %q, want prefix %q", got.Args, wantHead)
	}
	if !reflect.DeepEqual(got.Env, env) {
		t.Fatalf("env = %q, want exactly %q (the helper hands it to restic)", got.Env, env)
	}
}

func TestResticSnapshotIfConfigured_RunsThroughHelper(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "restic"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("JABALI_RESTIC_REPO", "/r")
	cmds := captureNSExecRun(t, func(cmd *exec.Cmd) error {
		_, _ = io.WriteString(cmd.Stdout, `{"message_type":"summary","snapshot_id":"abc123"}`+"\n")
		return nil
	})
	dir := filepath.Join(dockerAppDataRoot, "blog")
	id, err := resticSnapshotIfConfigured(context.Background(), dir, "blog")
	if err != nil || id != "abc123" {
		t.Fatalf("snapshot = %q, %v", id, err)
	}
	wantHead := []string{"/proc/self/exe", "backup-nsexec", "--root", dir, "--", "restic", "backup", dir}
	if got := (*cmds)[0].Args; !reflect.DeepEqual(got[:len(wantHead)], wantHead) {
		t.Fatalf("argv = %q, want prefix %q", got, wantHead)
	}
}

func TestResticSnapshotIfConfigured_HelperRefusalIsAnError(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "restic"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("JABALI_RESTIC_REPO", "/r")
	captureNSExecRun(t, func(cmd *exec.Cmd) error {
		_, _ = io.WriteString(cmd.Stderr, "backup-nsexec: refused")
		return &exec.ExitError{}
	})
	id, err := resticSnapshotIfConfigured(context.Background(), filepath.Join(dockerAppDataRoot, "blog"), "blog")
	if err == nil || id != "" || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("want a best-effort error carrying the output, got %q, %v", id, err)
	}
}

func dataStateTestClient(t *testing.T, paths []string) []*exec.Cmd {
	t.Helper()
	cmds := captureNSExecRun(t, func(cmd *exec.Cmd) error {
		_, _ = io.WriteString(cmd.Stdout, `{"message_type":"summary","snapshot_id":"s1"}`+"\n")
		return nil
	})
	var plain [][]string
	cfg := backup.ResticConfig{Repo: "/r", PasswordFile: "/p", Runner: recordingRunner{&plain}}
	c := backup.New(cfg)
	dc := dataStateClient(cfg, c, paths)
	if _, err := dc.Backup(context.Background(), backup.BackupOpts{Paths: paths}); err != nil {
		t.Fatal(err)
	}
	if len(*cmds) == 0 && len(plain) == 0 {
		t.Fatal("restic did not run")
	}
	if len(*cmds) == 0 {
		return nil
	}
	return *cmds
}

type recordingRunner struct{ calls *[][]string }

func (r recordingRunner) Run(_ context.Context, name string, args, _ []string, _ io.Reader) ([]byte, []byte, error) {
	*r.calls = append(*r.calls, append([]string{name}, args...))
	return []byte(`{"message_type":"summary","snapshot_id":"s1"}` + "\n"), nil, nil
}

func (r recordingRunner) RunStream(context.Context, string, []string, []string, io.Writer) ([]byte, error) {
	return nil, nil
}

func TestDataState_DockerAppsStageUsesNosymfollowRunner(t *testing.T) {
	cmds := dataStateTestClient(t, []string{"/var/lib/crowdsec", dockerAppDataRoot})
	if len(cmds) != 1 {
		t.Fatalf("with docker-apps present restic must run through the helper, got %d helper runs", len(cmds))
	}
	args := cmds[0].Args
	if !reflect.DeepEqual(args[:6], []string{"/proc/self/exe", "backup-nsexec", "--root", dockerAppDataRoot, "--", "restic"}) {
		t.Fatalf("argv = %q", args)
	}
}

// expandDataStatePaths names the docker-apps tree by dockerAppDataRoot, the
// value dataStateClient looks for. The root is a const, so this pins the
// source rather than reading the host's /var/lib.
func TestDataState_ExpandPathsUsesDockerAppDataRoot(t *testing.T) {
	body := funcBody(t, "backup_system.go", "expandDataStatePaths")
	if !strings.Contains(body, "\t\tdockerAppDataRoot,\n") || strings.Contains(body, `"/var/lib/jabali/docker-apps"`) {
		t.Fatal("expandDataStatePaths must list dockerAppDataRoot, not a literal")
	}
}

func TestDataState_WithoutDockerAppsKeepsPlainClient(t *testing.T) {
	if cmds := dataStateTestClient(t, []string{"/var/lib/crowdsec", "/var/lib/redis"}); len(cmds) != 0 {
		t.Fatalf("without docker-apps the plain client must be used, got %d helper runs", len(cmds))
	}
}

func TestDataState_OrchestratorUsesDataStateClient(t *testing.T) {
	body := funcBody(t, "backup_system.go", "runSystemBackupOrchestrator")
	if !strings.Contains(body, "dataStateClient(cfg, c, dataPaths)") ||
		!strings.Contains(body, "backup.StageDataState,\n\t\t\tdataPaths, nil))") {
		t.Fatal("the data_state stage must run with dataStateClient over the same paths it backs up")
	}
}
