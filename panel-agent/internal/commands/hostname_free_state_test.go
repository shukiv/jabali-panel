package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func withHostnameEnv(t *testing.T, content string) string {
	t.Helper()
	t.Setenv("JABALI_HOSTNAME_SKIP_SYSTEMD", "1")
	orig := hostnameEnvPathVar
	hostnameEnvPathVar = filepath.Join(t.TempDir(), "hostname.env")
	t.Cleanup(func() { hostnameEnvPathVar = orig })
	if content != "" {
		if err := os.WriteFile(hostnameEnvPathVar, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return hostnameEnvPathVar
}

const testHostnameEnv = "LABEL=182-54-236-125\nFQDN=182-54-236-125.jabalihosted.com\nEMAIL=op@example.com\nTOKEN=tok123\nAPI=https://api.jabalihosted.com\n"

func TestHostnameFreeRead(t *testing.T) {
	withHostnameEnv(t, "")
	got, err := hostnameFreeRead(context.Background(), nil)
	if err != nil || got.(hostnameFreeReadResult).Present {
		t.Fatalf("absent file: %v %v", got, err)
	}

	withHostnameEnv(t, testHostnameEnv)
	got, err = hostnameFreeRead(context.Background(), nil)
	if r := got.(hostnameFreeReadResult); err != nil || !r.Present || r.Content != testHostnameEnv {
		t.Fatalf("present file: %+v %v", got, err)
	}
}

// A symlink in place of the credential is refused, not followed.
func TestHostnameFreeRead_RefusesSymlink(t *testing.T) {
	p := withHostnameEnv(t, "")
	target := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(target, []byte(testHostnameEnv), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	if _, err := hostnameFreeRead(context.Background(), nil); err == nil {
		t.Fatal("a symlinked credential was read")
	}
}

func TestHostnameFreeClear(t *testing.T) {
	clear := func(label string) error {
		raw, _ := json.Marshal(map[string]string{"label": label})
		_, err := hostnameFreeClear(context.Background(), raw)
		return err
	}

	// Another label than the stored one (a newer claim): nothing is removed.
	p := withHostnameEnv(t, testHostnameEnv)
	var ae *agentwire.AgentError
	if err := clear("182-54-236-148"); !errors.As(err, &ae) || ae.Code != agentwire.CodeFailedPrecondition {
		t.Fatalf("mismatched label: %v", err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("credential removed on a mismatch: %v", err)
	}

	// The stored label: removed; a second clear is a no-op.
	if err := clear("182-54-236-125"); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("credential still there: %v", err)
	}
	if err := clear("182-54-236-125"); err != nil {
		t.Fatalf("second clear: %v", err)
	}

	// A label that isn't one is refused before anything is read.
	if err := clear("../../etc/passwd"); !errors.As(err, &ae) || ae.Code != agentwire.CodeInvalidArgument {
		t.Fatalf("bad label: %v", err)
	}
}
