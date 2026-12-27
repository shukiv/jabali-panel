package commands

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

func TestImportMailboxSkipsNonRegularEntries(t *testing.T) {
	root := t.TempDir()
	writeMaildirMsg(t, root)
	msg := readString(t, filepath.Join(root, "new", "1.host"))
	cur := filepath.Join(root, "cur")
	if err := os.Mkdir(cur, 0o700); err != nil {
		t.Fatal(err)
	}
	link, fifo := filepath.Join(cur, "link"), filepath.Join(root, "new", "pipe")
	if err := os.Symlink("/etc/passwd", link); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	jmap := newJMAPServer(t, map[string]jmapHandler{
		"Email/query":  jmapHandlerReturning(jmapQueryResult{}),
		"Email/import": jmapHandlerReturning(jmapSetResult{}),
	})
	t.Cleanup(jmap.Close)
	mux := http.NewServeMux()
	mux.Handle(jmapAPIPath, jmap.Config.Handler)
	mux.HandleFunc("/jmap/upload/acct", func(w http.ResponseWriter, r *http.Request) {
		if body := readAllString(r); body != msg {
			t.Error("upload did not match the regular message")
		}
		_, _ = io.WriteString(w, `{"blobId":"blob"}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	wireJMAP(t, srv)

	done := make(chan struct{})
	var imported, bytes int64
	var skipped []string
	go func() {
		defer close(done)
		imported, bytes, skipped = pushMaildirSlots(context.Background(), "acct", "inbox", root, nil, []string{root})
	}()
	select {
	case <-done:
		if imported != 1 || bytes != int64(len(msg)) || !slices.Equal(skipped, []string{"not_regular:" + link, "not_regular:" + fifo}) {
			t.Fatalf("imported %d messages, %d bytes, skipped %q", imported, bytes, skipped)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Maildir import blocked on FIFO")
	}
}

func TestMaildirOpenRefusesFIFO(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pipe")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		f, err := openMaildirFileInStaging(path, []string{root})
		if f != nil {
			_ = f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("opened a FIFO as a message")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("opening a Maildir FIFO blocked")
	}
}
