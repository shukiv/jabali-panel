package commands

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// TestRealCurl_CurlCapped runs the REAL curl against a local TLS server that
// streams far more than warmupMaxBody, and checks curlCapped returns "", does
// not hold the stream in memory, and reaps curl (the server sees the request
// end). The fake-curl tests cannot show that.
func TestRealCurl_CurlCapped(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not on PATH")
	}
	withRealExec(t)
	// The agent runs curl with no proxy; a proxy in the dev shell would
	// swallow the made-up host.
	for _, k := range []string{"http_proxy", "https_proxy", "all_proxy", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"} {
		t.Setenv(k, "")
	}

	const total = 64 << 20
	chunk := bytes.Repeat([]byte("x"), 64<<10)

	run := func(t *testing.T, contentLength bool, size int, wantFull bool) {
		done := make(chan struct{})
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(done)
			if contentLength {
				w.Header().Set("Content-Length", strconv.Itoa(size))
			}
			fl, _ := w.(http.Flusher)
			for sent := 0; sent < size; sent += len(chunk) {
				select {
				case <-r.Context().Done():
					return
				default:
				}
				n := len(chunk)
				if size-sent < n {
					n = size - sent
				}
				if _, err := w.Write(chunk[:n]); err != nil {
					return
				}
				if fl != nil {
					fl.Flush()
				}
			}
		}))
		defer srv.Close()
		_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
		args := []string{
			"-s", "-k", "--max-time", "12", "--max-filesize", strconv.Itoa(warmupMaxBody),
			"-A", "jabali-cache-warmup/1.0",
			"--resolve", "warmup.test:" + port + ":127.0.0.1",
			"https://warmup.test:" + port + "/wp-sitemap.xml",
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		start := time.Now()
		got := curlCapped(ctx, warmupMaxBody, args)
		elapsed := time.Since(start)
		runtime.GC()
		runtime.ReadMemStats(&after)
		growth := int64(after.HeapAlloc) - int64(before.HeapAlloc)
		t.Logf("elapsed=%v heap before=%d after=%d growth=%d bytes", elapsed, before.HeapAlloc, after.HeapAlloc, growth)

		if wantFull {
			if len(got) != size || got != string(bytes.Repeat([]byte("x"), size)) {
				t.Fatalf("small body: got %d bytes, want %d equal", len(got), size)
			}
		} else if got != "" {
			t.Fatalf("oversized body: got %d bytes, want \"\"", len(got))
		}
		if elapsed > 10*time.Second {
			t.Fatalf("took %v, want < 10s", elapsed)
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("server handler still running 2s after curlCapped returned: curl not killed or reaped")
		}
		if growth > 8<<20 {
			t.Fatalf("heap grew %d bytes, want < 8 MiB", growth)
		}
	}

	t.Run("A_chunked_64MiB", func(t *testing.T) { run(t, false, total, false) })
	t.Run("B_content_length_64MiB", func(t *testing.T) { run(t, true, total, false) })
	t.Run("C_small_100KiB", func(t *testing.T) { run(t, true, 100<<10, true) })
}
