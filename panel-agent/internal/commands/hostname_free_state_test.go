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
)

func withHostnameEnv(t *testing.T, cur, prev string) string {
	t.Helper()
	t.Setenv("JABALI_HOSTNAME_SKIP_SYSTEMD", "1")
	orig, origChown := hostnameEnvPathVar, hostnameChown
	hostnameEnvPathVar = filepath.Join(t.TempDir(), "hostname.env")
	hostnameChown = func(string, int, int) error { return nil }
	t.Cleanup(func() { hostnameEnvPathVar, hostnameChown = orig, origChown })
	for path, content := range map[string]string{hostnameEnvPathVar: cur, hostnameEnvPrevPath(): prev} {
		if content != "" {
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return hostnameEnvPathVar
}

func envFor(label string) string {
	return "LABEL=" + label + "\nFQDN=" + label + ".jabalihosted.com\nEMAIL=op@example.com\nTOKEN=tok-" + label + "\nAPI=https://api.jabalihosted.com\n"
}

func TestHostnameFreeRead_NamesWithoutTheToken(t *testing.T) {
	withHostnameEnv(t, "", "")
	got, err := hostnameFreeRead(context.Background(), nil)
	if r := got.(hostnameFreeReadResult); err != nil || r.Current != nil || r.Previous != nil {
		t.Fatalf("no files: %+v %v", got, err)
	}

	withHostnameEnv(t, envFor("182-54-236-148"), envFor("182-54-236-125"))
	got, err = hostnameFreeRead(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	want := `{"current":{"label":"182-54-236-148","fqdn":"182-54-236-148.jabalihosted.com"},"previous":{"label":"182-54-236-125","fqdn":"182-54-236-125.jabalihosted.com"}}`
	if string(b) != want {
		t.Fatalf("read %s\nwant %s", b, want)
	}
	if strings.Contains(string(b), "tok-") || strings.Contains(string(b), "op@example.com") {
		t.Fatalf("read leaks the token or email: %s", b)
	}
}

// A symlink in place of the credential, or a malformed name, is an error.
func TestHostnameFreeRead_RefusesSymlinkAndMalformed(t *testing.T) {
	p := withHostnameEnv(t, "", "")
	target := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(target, []byte(envFor("182-54-236-125")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	if _, err := hostnameFreeRead(context.Background(), nil); err == nil {
		t.Fatal("a symlinked credential was read")
	}

	withHostnameEnv(t, "LABEL=$(id)\nFQDN=x.jabalihosted.com\n", "")
	if _, err := hostnameFreeRead(context.Background(), nil); err == nil {
		t.Fatal("a malformed label was read")
	}
}

func stubFreeHostnameCLI(t *testing.T, stdout string, exit int) *[]string {
	t.Helper()
	var got []string
	orig := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		got = append([]string{name}, args...)
		return exec.CommandContext(ctx, "sh", "-c", `printf '%s' "$1"; exit "$2"`, "sh", stdout, strings.Repeat("1", exit))
	}
	t.Cleanup(func() { execCommandContext = orig })
	return &got
}

func TestHostnameFreeRelease_RunsTheRootCLI(t *testing.T) {
	got := stubFreeHostnameCLI(t, `{"released":"182-54-236-125.jabalihosted.com"}`, 0)
	raw, _ := json.Marshal(map[string]any{"previous": true, "label": "182-54-236-125"})
	out, err := hostnameFreeRelease(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if string(out.(json.RawMessage)) != `{"released":"182-54-236-125.jabalihosted.com"}` {
		t.Fatalf("out %s", out)
	}
	if strings.Join(*got, " ") != "/usr/local/bin/jabali free-hostname release --json --label=182-54-236-125 --previous" {
		t.Fatalf("ran %q", *got)
	}
}

// A refusal exits 1 and still prints its outcome: that is a result, not an
// agent error.
func TestHostnameFreeRelease_RefusalIsAnOutcome(t *testing.T) {
	stubFreeHostnameCLI(t, `{"error":"hostname_in_use","used_by":["panel hostname"]}`, 1)
	raw, _ := json.Marshal(map[string]any{"label": "182-54-236-125"})
	out, err := hostnameFreeRelease(context.Background(), raw)
	if err != nil || !strings.Contains(string(out.(json.RawMessage)), "hostname_in_use") {
		t.Fatalf("out %v err %v", out, err)
	}
}

func TestHostnameFreeRelease_RejectsABadLabel(t *testing.T) {
	got := stubFreeHostnameCLI(t, `{}`, 0)
	for _, label := range []string{"--previous", "-x", "abc", "182-54-236-125-bb", ""} {
		raw, _ := json.Marshal(map[string]any{"label": label})
		_, err := hostnameFreeRelease(context.Background(), raw)
		var ae *agentwire.AgentError
		if !errors.As(err, &ae) || ae.Code != agentwire.CodeInvalidArgument || len(*got) != 0 {
			t.Fatalf("label %q: err %v ran %q", label, err, *got)
		}
	}
}

// A claim for another name keeps the replaced credential as .prev; a re-claim
// of the same name just overwrites it.
func TestHostnameFreeApply_KeepsTheReplacedCredential(t *testing.T) {
	apply := func(label string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"fqdn": label + ".jabalihosted.com", "label": label, "email": "op@example.com",
			"token": "tok-new-" + label, "api": "https://api.jabalihosted.com",
		})
		if _, err := hostnameFreeApplyHandler(context.Background(), raw); err != nil {
			t.Fatal(err)
		}
	}
	withHostnameEnv(t, envFor("182-54-236-125"), "")
	apply("182-54-236-125")
	if _, err := os.Stat(hostnameEnvPrevPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("same name made a .prev: %v", err)
	}
	apply("182-54-236-148")
	prev, err := os.ReadFile(hostnameEnvPrevPath())
	if err != nil || !strings.Contains(string(prev), "LABEL=182-54-236-125") || !strings.Contains(string(prev), "TOKEN=tok-new-182-54-236-125") {
		t.Fatalf(".prev %q %v", prev, err)
	}
	cur, _ := os.ReadFile(hostnameEnvPathVar)
	if !strings.Contains(string(cur), "LABEL=182-54-236-148") {
		t.Fatalf("current %q", cur)
	}
}
