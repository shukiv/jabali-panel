package commands

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
)

// useFileScopeHome points the file-manager scope at a temporary home so the
// verbs run without root or a real /home/<user>.
func useFileScopeHome(t *testing.T) (home, username string) {
	t.Helper()
	home = t.TempDir()
	username = currentTestUser(t).Username
	prev := fileScopeFor
	fileScopeFor = func(context.Context, string, string, bool) (*filesafe.Scope, error) {
		return filesafe.NewScopeForTest("u", username, home), nil
	}
	t.Cleanup(func() { fileScopeFor = prev })
	return home, username
}

func mkfifoT(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

// within2s runs fn in a goroutine and fails the test if it does not return in
// 2 seconds, so a blocking open on unfixed code fails instead of hanging.
func within2s[T any](t *testing.T, fn func() T) T {
	t.Helper()
	ch := make(chan T, 1)
	go func() { ch <- fn() }()
	select {
	case v := <-ch:
		return v
	case <-time.After(2 * time.Second):
		t.Fatal("call blocked on a FIFO")
		var zero T
		return zero
	}
}

func wantAgentCode(t *testing.T, err error, code string) {
	t.Helper()
	var ae *agentwire.AgentError
	if !errors.As(err, &ae) || ae.Code != code {
		t.Fatalf("want agent error %s, got %v", code, err)
	}
}

func rawParams(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestFilesRead_RefusesFIFO(t *testing.T) {
	home, user := useFileScopeHome(t)
	fifo := filepath.Join(home, "pipe")
	mkfifoT(t, fifo)
	err := within2s(t, func() error {
		_, e := filesReadHandler(context.Background(), rawParams(t, filesReadParams{Username: user, Path: fifo}))
		return e
	})
	wantAgentCode(t, err, agentwire.CodeFailedPrecondition)
}

func TestFilesRead_RegularAndDirectoryUnchanged(t *testing.T) {
	home, user := useFileScopeHome(t)
	reg := filepath.Join(home, "a.txt")
	if err := os.WriteFile(reg, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := filesReadHandler(context.Background(), rawParams(t, filesReadParams{Username: user, Path: reg}))
	if err != nil {
		t.Fatalf("regular read: %v", err)
	}
	if b, _ := json.Marshal(out); !bytes.Contains(b, []byte("hello")) {
		t.Fatalf("regular read lost content: %s", b)
	}

	dir := filepath.Join(home, "sub")
	if e := os.Mkdir(dir, 0o755); e != nil {
		t.Fatal(e)
	}
	_, err = filesReadHandler(context.Background(), rawParams(t, filesReadParams{Username: user, Path: dir}))
	wantAgentCode(t, err, agentwire.CodeFailedPrecondition)
	var ae *agentwire.AgentError
	if errors.As(err, &ae) && ae.Message != "path is a directory" {
		t.Fatalf("directory message = %q", ae.Message)
	}
}

func TestFilesWriteAppend_RefusesFIFO(t *testing.T) {
	home, user := useFileScopeHome(t)
	fifo := filepath.Join(home, "pipe")
	mkfifoT(t, fifo)
	p := rawParams(t, filesWriteParams{Username: user, Path: fifo, Content: "x", Mode: "append"})

	// No reader: a plain write-open would fail with ENXIO.
	err := within2s(t, func() error { _, e := filesWriteHandler(context.Background(), p); return e })
	wantAgentCode(t, err, agentwire.CodeFailedPrecondition)

	// A reader present: the open succeeds, the type check refuses.
	rd, oerr := os.OpenFile(fifo, os.O_RDWR, 0)
	if oerr != nil {
		t.Fatal(oerr)
	}
	defer rd.Close()
	err = within2s(t, func() error { _, e := filesWriteHandler(context.Background(), p); return e })
	wantAgentCode(t, err, agentwire.CodeFailedPrecondition)
}

func TestFilesWriteAppend_RegularUnchanged(t *testing.T) {
	home, user := useFileScopeHome(t)
	reg := filepath.Join(home, "log.txt")
	if err := os.WriteFile(reg, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := filesWriteHandler(context.Background(), rawParams(t, filesWriteParams{Username: user, Path: reg, Content: "two\n", Mode: "append"})); err != nil {
		t.Fatalf("append: %v", err)
	}
	if b, _ := os.ReadFile(reg); string(b) != "one\ntwo\n" {
		t.Fatalf("append result = %q", b)
	}
}

func TestFinalizeIngest_RefusesFIFO(t *testing.T) {
	home, _ := useFileScopeHome(t)
	scope := filesafe.NewScopeForTest("u", "alice", home)
	fifo := filepath.Join(home, "pipe")
	mkfifoT(t, fifo)
	aerr := within2s(t, func() *agentwire.AgentError {
		_, e := finalizeIngest(scope, fifo, os.Getuid(), os.Getgid(), 0, 0) // refused at open, before the dev/ino check
		return e
	})
	if aerr == nil || aerr.Code != agentwire.CodeFailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %+v", aerr)
	}
}

func TestFinalizeIngest_RegularUnchanged(t *testing.T) {
	home, _ := useFileScopeHome(t)
	scope := filesafe.NewScopeForTest("u", "alice", home)
	reg := filepath.Join(home, "up.bin")
	if err := os.WriteFile(reg, []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	var st syscall.Stat_t
	if err := syscall.Stat(reg, &st); err != nil {
		t.Fatal(err)
	}
	size, aerr := finalizeIngest(scope, reg, os.Getuid(), os.Getgid(), uint64(st.Dev), st.Ino)
	if aerr != nil || size != 5 {
		t.Fatalf("regular ingest: size=%d err=%+v", size, aerr)
	}
}

// archiveEntry is told the leaf was regular at lstat time; a fifo swapped in
// before the open must be refused, not read.
func TestArchiveEntry_RefusesFIFOSwappedInAfterStat(t *testing.T) {
	home, _ := useFileScopeHome(t)
	scope := filesafe.NewScopeForTest("u", "alice", home)
	fifo := filepath.Join(home, "pipe")
	mkfifoT(t, fifo)
	li := filesafe.LeafInfo{Name: "pipe", Size: 4, Mode: 0o600}
	err := within2s(t, func() error {
		tw := tar.NewWriter(&bytes.Buffer{})
		return archiveEntry(context.Background(), tw, scope, fifo, "pipe", li)
	})
	if err == nil {
		t.Fatal("archiveEntry read a FIFO")
	}
}

func TestArchiveEntry_RegularUnchanged(t *testing.T) {
	home, _ := useFileScopeHome(t)
	scope := filesafe.NewScopeForTest("u", "alice", home)
	reg := filepath.Join(home, "f.txt")
	if err := os.WriteFile(reg, []byte("body"), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	li := filesafe.LeafInfo{Name: "f.txt", Size: 4, Mode: 0o644}
	if err := archiveEntry(context.Background(), tw, scope, reg, "f.txt", li); err != nil {
		t.Fatalf("regular archive: %v", err)
	}
	_ = tw.Close()
	if !bytes.Contains(buf.Bytes(), []byte("body")) {
		t.Fatal("archive lost file body")
	}
}

func TestFilesExtract_RefusesFIFOArchive(t *testing.T) {
	home, user := useFileScopeHome(t)
	fifo := filepath.Join(home, "bundle.tar")
	mkfifoT(t, fifo)
	err := within2s(t, func() error {
		_, e := filesExtractHandler(context.Background(), rawParams(t, filesExtractParams{Username: user, Path: fifo}))
		return e
	})
	wantAgentCode(t, err, agentwire.CodeFailedPrecondition)
}

func TestFilesExtract_RegularTarUnchanged(t *testing.T) {
	home, user := useFileScopeHome(t)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "in.txt", Mode: 0o644, Size: 2, Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte("ok"))
	_ = tw.Close()
	arc := filepath.Join(home, "bundle.tar")
	if err := os.WriteFile(arc, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	// Unprivileged, the chown to the hosting group fails once the entry is
	// reached, which still proves the archive was opened and read as before.
	_, err := filesExtractHandler(context.Background(), rawParams(t, filesExtractParams{Username: user, Path: arc}))
	if err == nil {
		if b, _ := os.ReadFile(filepath.Join(home, "in.txt")); string(b) != "ok" {
			t.Fatalf("extracted body = %q", b)
		}
		return
	}
	if !strings.Contains(err.Error(), `chown extracted file "in.txt"`) {
		t.Fatalf("extract: %v", err)
	}
}

// A directory at the archive path keeps the code it had before the type check.
func TestFilesExtract_DirectoryArchiveCode(t *testing.T) {
	home, user := useFileScopeHome(t)
	dir := filepath.Join(home, "d.tar")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := filesExtractHandler(context.Background(), rawParams(t, filesExtractParams{Username: user, Path: dir}))
	wantAgentCode(t, err, agentwire.CodeInvalidArgument)
}
