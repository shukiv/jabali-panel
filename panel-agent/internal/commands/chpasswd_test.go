package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// chpasswdRecorder swaps the exec seam for one that logs every argv and copies
// stdin to a file, and fails `id <name>` (so user.create sees a new account).
type chpasswdRecorder struct{ dir string }

func newChpasswdRecorder(t *testing.T) *chpasswdRecorder {
	t.Helper()
	r := &chpasswdRecorder{dir: t.TempDir()}
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		script := `echo "$0 $*" >> "$R/argv"; cat >> "$R/stdin"; [ "$0" = id ] && exit 1; exit 0`
		cmd := exec.CommandContext(ctx, "sh", append([]string{"-c", script, name}, args...)...)
		cmd.Env = append(os.Environ(), "R="+r.dir)
		return cmd
	}
	t.Cleanup(func() { execCommandContext = prev })
	return r
}

func (r *chpasswdRecorder) read(t *testing.T, f string) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(r.dir, f))
	return string(b)
}

// ranChpasswd reports whether any chpasswd ran.
func (r *chpasswdRecorder) ranChpasswd(t *testing.T) bool {
	return strings.Contains(r.read(t, "argv"), "chpasswd")
}

func wantChpasswdInvalid(t *testing.T, err error) {
	t.Helper()
	ae, ok := err.(*agentwire.AgentError)
	if !ok || ae == nil || ae.Code != agentwire.CodeInvalidArgument {
		t.Fatalf("want CodeInvalidArgument, got %#v", err)
	}
	if strings.Contains(ae.Message, "Passw0rd") {
		t.Fatalf("error message leaks the secret: %q", ae.Message)
	}
}

func TestChpasswd_RefusesLineBreaksAndNUL(t *testing.T) {
	for _, bad := range []string{"Passw0rd-long-12\nsecond", "Passw0rd-long-12\rsecond", "Passw0rd-long-12\x00second"} {
		for _, enc := range []bool{false, true} {
			rec := newChpasswdRecorder(t)
			err := runChpasswd(context.Background(), "alice", bad, enc)
			if err == nil {
				t.Fatalf("secret %q enc=%v accepted", bad, enc)
			}
			wantChpasswdInvalid(t, err)
			if rec.ranChpasswd(t) {
				t.Fatalf("chpasswd ran for %q enc=%v", bad, enc)
			}
		}
	}
	rec := newChpasswdRecorder(t)
	for _, u := range []string{"", "al:ice", "al\nice", "al\rice", "al\x00ice"} {
		if err := runChpasswd(context.Background(), u, "Passw0rd-long-12", false); err == nil {
			t.Fatalf("username %q accepted", u)
		}
	}
	if err := runChpasswd(context.Background(), "alice", "", false); err == nil {
		t.Fatal("empty secret accepted")
	}
	if err := runChpasswd(context.Background(), "alice", "$6$a$b\n$6$a$b", true); err == nil {
		t.Fatal("hash with newline accepted")
	}
	if rec.ranChpasswd(t) {
		t.Fatal("chpasswd ran for a refused call")
	}
}

func TestChpasswd_GoodCallIsExactlyOneLine(t *testing.T) {
	rec := newChpasswdRecorder(t)
	if err := runChpasswd(context.Background(), "alice", "pa ss:word-12", false); err != nil {
		t.Fatal(err)
	}
	if got := rec.read(t, "stdin"); got != "alice:pa ss:word-12\n" {
		t.Fatalf("stdin = %q", got)
	}
	if err := runChpasswd(context.Background(), "alice", "$6$a$b", true); err != nil {
		t.Fatal(err)
	}
	if got := rec.read(t, "argv"); !strings.Contains(got, "chpasswd -e") {
		t.Fatalf("argv = %q", got)
	}
}

func TestUserPassword_RefusesLineBreaks(t *testing.T) {
	prev := currentOwnedUID
	currentOwnedUID = func(context.Context, string) (uint32, error) { return 5000, nil }
	t.Cleanup(func() { currentOwnedUID = prev })
	uid := uint32(5000)
	for _, p := range []userPasswordParams{
		{Username: "alice", Password: "Passw0rd-long-12\nsecond", ExpectedUID: &uid}, // gitleaks:allow (test data, not a secret)
		{Username: "alice", Password: "Passw0rd-long-12\rsecond", ExpectedUID: &uid}, // gitleaks:allow (test data, not a secret)
		{Username: "alice", Password: "Passw0rd-long-12\x00second", ExpectedUID: &uid},
		{Username: "alice", PasswordHash: "$6$a$b\n$6$a$b", ExpectedUID: &uid},
	} {
		rec := newChpasswdRecorder(t)
		raw, _ := json.Marshal(p)
		_, err := userPasswordHandler(context.Background(), raw)
		wantChpasswdInvalid(t, err)
		if rec.ranChpasswd(t) {
			t.Fatalf("chpasswd ran for %+v", p)
		}
	}
	rec := newChpasswdRecorder(t)
	raw, _ := json.Marshal(userPasswordParams{Username: "alice", Password: "Passw0rd-long-12", ExpectedUID: &uid}) // gitleaks:allow (test data, not a secret)
	if _, err := userPasswordHandler(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if got := rec.read(t, "stdin"); got != "alice:Passw0rd-long-12\n" {
		t.Fatalf("stdin = %q", got)
	}
}

func TestUserCreate_RefusesLineBreaksInPassword(t *testing.T) {
	for _, pw := range []string{"Passw0rd-long-12\nsecond", "Passw0rd-long-12\rsecond", "Passw0rd-long-12\x00second"} {
		rec := newChpasswdRecorder(t)
		raw, _ := json.Marshal(map[string]string{"username": "alice", "home_dir": "/home/alice", "shell": sshTenantShell, "password": pw})
		_, err := userCreateHandler(context.Background(), raw)
		wantChpasswdInvalid(t, err)
		if rec.ranChpasswd(t) || strings.Contains(rec.read(t, "argv"), "useradd") {
			t.Fatalf("chpasswd or useradd ran for %q", pw)
		}
	}
}

func TestFtpChpasswdWrappers_RefuseLineBreaks(t *testing.T) {
	rec := newChpasswdRecorder(t)
	wantChpasswdInvalid(t, chpasswdStdin(context.Background(), "t_sub", "Passw0rd-long-12\nsecond"))
	wantChpasswdInvalid(t, chpasswdEncrypted(context.Background(), "t_sub", "$6$a$b\n$6$a$b"))
	if rec.ranChpasswd(t) {
		t.Fatal("chpasswd ran")
	}
}
