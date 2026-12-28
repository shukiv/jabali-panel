package commands

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
)

// readAKWithTimeout runs readAuthorizedKeys in a goroutine so a blocking open
// fails the test instead of hanging it.
func readAKWithTimeout(t *testing.T, scope *filesafe.Scope, path string) (string, *agentwire.AgentError) {
	t.Helper()
	type res struct {
		s string
		e *agentwire.AgentError
	}
	ch := make(chan res, 1)
	go func() {
		s, e := readAuthorizedKeys(scope, path)
		ch <- res{s, e}
	}()
	select {
	case r := <-ch:
		return r.s, r.e
	case <-time.After(2 * time.Second):
		t.Fatal("readAuthorizedKeys blocked")
		return "", nil
	}
}

func akTestHome(t *testing.T) (*filesafe.Scope, string) {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	return filesafe.NewScopeForTest("u", "alice", home), filepath.Join(home, ".ssh", "authorized_keys")
}

func TestReadAuthorizedKeys_RefusesOversize(t *testing.T) {
	scope, ak := akTestHome(t)
	if err := os.WriteFile(ak, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(ak, 2<<20); err != nil {
		t.Fatal(err)
	}
	_, aerr := readAKWithTimeout(t, scope, ak)
	if aerr == nil || aerr.Code != agentwire.CodeFailedPrecondition || !strings.Contains(aerr.Message, "too large") {
		t.Fatalf("want FailedPrecondition 'too large', got %+v", aerr)
	}
}

func TestReadAuthorizedKeys_RefusesFIFO(t *testing.T) {
	scope, ak := akTestHome(t)
	if err := syscall.Mkfifo(ak, 0o600); err != nil {
		t.Fatal(err)
	}
	_, aerr := readAKWithTimeout(t, scope, ak)
	if aerr == nil || aerr.Code != agentwire.CodeFailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %+v", aerr)
	}
}

// A unix socket makes open(2) fail with ENXIO; it must still be the typed
// refusal, or the reconciler logs it on every pass.
func TestReadAuthorizedKeys_RefusesSocket(t *testing.T) {
	scope, ak := akTestHome(t)
	if err := syscall.Mknod(ak, syscall.S_IFSOCK|0o600, 0); err != nil {
		t.Fatal(err)
	}
	_, aerr := readAKWithTimeout(t, scope, ak)
	if aerr == nil || aerr.Code != agentwire.CodeFailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %+v", aerr)
	}
}

func TestReadAuthorizedKeys_NormalAndMissing(t *testing.T) {
	scope, ak := akTestHome(t)
	if s, aerr := readAKWithTimeout(t, scope, ak); s != "" || aerr != nil {
		t.Fatalf("missing file: got %q, %+v", s, aerr)
	}
	const body = "ssh-ed25519 AAAATESTKEY alice@host\n"
	if err := os.WriteFile(ak, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, aerr := readAKWithTimeout(t, scope, ak); s != body || aerr != nil {
		t.Fatalf("regular file: got %q, %+v", s, aerr)
	}
}
