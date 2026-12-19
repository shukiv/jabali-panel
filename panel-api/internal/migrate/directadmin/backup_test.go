package directadmin

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestBackupUser_ScriptUsesPrivateTempPaths(t *testing.T) {
	var script string
	s := &session{runFn: func(_ context.Context, _ time.Duration, cmd string) ([]byte, error) {
		script = cmd
		return []byte("/tmp/cpmove-Ab3xY9kQ2z\n"), nil
	}}
	if _, err := New().BackupUser(context.Background(), s, "acct"); err != nil {
		t.Fatal(err)
	}
	if b, err := exec.Command("bash", "-n", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("bash -n: %v\n%s", err, b)
	}
	for _, want := range []string{"umask 077", "trap cleanup EXIT", "mktemp -d /tmp/jabali-migrate-da-XXXXXXXXXX", "mktemp /tmp/cpmove-XXXXXXXXXX"} {
		if !strings.Contains(script, want) {
			t.Errorf("script missing %q", want)
		}
	}
	for _, unwanted := range []string{"TMP=/tmp/", "OUT=/tmp/", `rm -rf "$TMP" "$OUT"`} {
		if strings.Contains(script, unwanted) {
			t.Errorf("script contains %q", unwanted)
		}
	}
}

func TestRemoveRemote_AllowlistAndCommand(t *testing.T) {
	var command string
	s := &session{runFn: func(_ context.Context, _ time.Duration, cmd string) ([]byte, error) { command = cmd; return nil, nil }}
	for _, path := range []string{"/tmp/cpmove-a b", "/tmp/cpmove-$(id)", "/tmp/cpmove-x;id", "/tmp/cpmove-../x", "/tmp/other", "/tmp/cpmove-"} {
		if err := New().RemoveRemote(context.Background(), s, path); err == nil {
			t.Errorf("accepted %q", path)
		}
	}
	for _, path := range []string{"/tmp/cpmove-Ab3xY9kQ2z", "/tmp/cpmove-user.tar.gz"} {
		if err := New().RemoveRemote(context.Background(), s, path); err != nil {
			t.Errorf("refused %q: %v", path, err)
		}
	}
	if command != "rm -f -- '/tmp/cpmove-user.tar.gz'" {
		t.Errorf("command = %q", command)
	}
	if err := New().RemoveRemote(context.Background(), s, "/tmp/cpmove-Ab3xY9kQ2z"); err != nil {
		t.Fatal(err)
	}
	if command != "rm -f -- '/tmp/cpmove-Ab3xY9kQ2z'" {
		t.Errorf("command = %q", command)
	}
}
