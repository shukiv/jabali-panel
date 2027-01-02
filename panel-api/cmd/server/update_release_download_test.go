package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// setDownloadRetryWaits replaces the waits between download tries for one test.
func setDownloadRetryWaits(t *testing.T, waits ...time.Duration) {
	t.Helper()
	old := downloadRetryWaits
	downloadRetryWaits = waits
	t.Cleanup(func() { downloadRetryWaits = old })
}

// serveDownload runs handle for every request, passing the request's number
// (from 1), and returns the server's URL and the request counter.
func serveDownload(t *testing.T, handle func(n int32, w http.ResponseWriter, r *http.Request)) (string, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handle(requests.Add(1), w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &requests
}

func wantRequests(t *testing.T, requests *atomic.Int32, want int32) {
	t.Helper()
	if got := requests.Load(); got != want {
		t.Errorf("server saw %d requests, want %d", got, want)
	}
}

func wantFile(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("file content = %q, want %q", got, want)
	}
}

func TestDownloadToRetriesServerErrors(t *testing.T) {
	setDownloadRetryWaits(t, 0, 0)
	url, requests := serveDownload(t, func(n int32, w http.ResponseWriter, _ *http.Request) {
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("release"))
	})
	dst := filepath.Join(t.TempDir(), "out")

	if err := downloadTo(context.Background(), url, dst, 10*time.Second); err != nil {
		t.Fatalf("downloadTo: %v", err)
	}
	wantFile(t, dst, "release")
	wantRequests(t, requests, 3)
}

func TestDownloadToDoesNotRetryNotFound(t *testing.T) {
	setDownloadRetryWaits(t, 0, 0)
	url, requests := serveDownload(t, func(_ int32, w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})

	err := downloadTo(context.Background(), url, filepath.Join(t.TempDir(), "out"), 10*time.Second)
	if want := fmt.Sprintf("GET %s: HTTP 404", url); err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
	wantRequests(t, requests, 1)
}

func TestDownloadToGivesUpAfterThreeTries(t *testing.T) {
	setDownloadRetryWaits(t, 0, 0)
	url, requests := serveDownload(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})

	err := downloadTo(context.Background(), url, filepath.Join(t.TempDir(), "out"), 10*time.Second)
	if err == nil {
		t.Fatal("downloadTo succeeded, want an error")
	}
	for _, want := range []string{url, "HTTP 503", "after 3 tries"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
	wantRequests(t, requests, 3)
}

// The connection fails before any response, as a TLS handshake timeout does:
// the error comes from the client's Do, not from a status.
func TestDownloadToRetriesFailedConnection(t *testing.T) {
	setDownloadRetryWaits(t, 0, 0)
	url, requests := serveDownload(t, func(n int32, w http.ResponseWriter, _ *http.Request) {
		if n > 1 {
			_, _ = w.Write([]byte("release"))
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_ = conn.Close()
	})
	dst := filepath.Join(t.TempDir(), "out")
	if err := downloadTo(context.Background(), url, dst, 10*time.Second); err != nil {
		t.Fatalf("downloadTo: %v", err)
	}
	wantFile(t, dst, "release")
	wantRequests(t, requests, 2)
}

func TestDownloadToRetriesDroppedConnection(t *testing.T) {
	setDownloadRetryWaits(t, 0, 0)
	url, requests := serveDownload(t, func(n int32, w http.ResponseWriter, _ *http.Request) {
		if n > 1 {
			_, _ = w.Write([]byte("second"))
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer conn.Close()
		// The half sent here is longer than the second body, so the file is
		// right only if the next try truncates it.
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: 40\r\n\r\n%s", strings.Repeat("x", 20))
	})
	dst := filepath.Join(t.TempDir(), "out")

	if err := downloadTo(context.Background(), url, dst, 10*time.Second); err != nil {
		t.Fatalf("downloadTo: %v", err)
	}
	wantFile(t, dst, "second")
	wantRequests(t, requests, 2)
}

func TestDownloadToStopsWhenParentCancelled(t *testing.T) {
	// A long wait, unlike the other tests: the cancel has to cut it short.
	setDownloadRetryWaits(t, time.Minute, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	url, requests := serveDownload(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		time.AfterFunc(100*time.Millisecond, cancel)
	})

	start := time.Now()
	err := downloadTo(ctx, url, filepath.Join(t.TempDir(), "out"), 10*time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("returned after %s, want promptly", took)
	}
	wantRequests(t, requests, 1)
}

func TestDownloadToDoesNotRetryTimedOutTry(t *testing.T) {
	setDownloadRetryWaits(t, 0, 0)
	url, requests := serveDownload(t, func(n int32, w http.ResponseWriter, _ *http.Request) {
		if n == 1 {
			time.Sleep(300 * time.Millisecond)
		}
		_, _ = w.Write([]byte("late"))
	})

	err := downloadTo(context.Background(), url, filepath.Join(t.TempDir(), "out"), 50*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want context.DeadlineExceeded", err)
	}
	wantRequests(t, requests, 1)
}

func TestDownloadToDoesNotRetryFullDisk(t *testing.T) {
	const full = "/dev/full" // every write to it fails with ENOSPC
	if _, err := os.Stat(full); err != nil {
		t.Skip(err)
	}
	setDownloadRetryWaits(t, 0, 0)
	url, requests := serveDownload(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("release"))
	})

	err := downloadTo(context.Background(), url, full, 10*time.Second)
	if !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("error = %v, want ENOSPC", err)
	}
	wantRequests(t, requests, 1)
}
