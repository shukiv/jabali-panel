package wporg

import (
	"archive/zip"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func zipBytes(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var b strings.Builder
	zw := zip.NewWriter(&b)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return []byte(b.String())
}
func checksum(b []byte) string { h := md5.Sum(b); return hex.EncodeToString(h[:]) }

func TestReleaseCoreFilesExactKeysAndSkips(t *testing.T) {
	good := []byte("official")
	bad := []byte("modified")
	archive := zipBytes(t, map[string][]byte{"wordpress/wp-includes/a.php": good, "wordpress/wp-includes/b.php": bad, "wordpress/../evil.php": good, "/abs.php": good, "evil.php": good})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/wordpress-6.8.zip" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = w.Write(archive)
	}))
	defer srv.Close()
	c := New()
	c.HTTP = srv.Client()
	c.ReleaseBase = srv.URL
	got, skips, err := c.CoreFiles(context.Background(), "6.8", "", map[string]string{"wp-includes/a.php": checksum(good), "wp-includes/b.php": checksum(good), "wp-includes/missing.php": checksum(good), "../evil.php": checksum(good)})
	if err != nil {
		t.Fatal(err)
	}
	if string(got["wp-includes/a.php"]) != "official" {
		t.Fatalf("got=%v", got)
	}
	if skips["wp-includes/b.php"] != "release_checksum_mismatch" || skips["wp-includes/missing.php"] != "not_in_release" || skips["../evil.php"] != "not_in_release" {
		t.Fatalf("skipped=%v", skips)
	}
}

func TestReleaseCoreFilesHTTPFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		wantErr  bool
		notFound bool
	}{{"redirect", http.StatusFound, "", true, false}, {"missing", http.StatusNotFound, "", false, true}, {"oversize", http.StatusOK, strings.Repeat("x", maxReleaseZipBytes+1), true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := New()
			c.HTTP = srv.Client()
			c.ReleaseBase = srv.URL
			_, _, err := c.CoreFiles(context.Background(), "6.8", "", map[string]string{"index.php": strings.Repeat("0", 32)})
			if tc.wantErr && err == nil {
				t.Fatal("expected error")
			}
			if tc.notFound && !errors.Is(err, ErrNotFound) {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestReleaseCoreFilesTooLargeHeader(t *testing.T) {
	archive := zipBytes(t, map[string][]byte{"wordpress/index.php": []byte(strings.Repeat("x", maxReleaseFileBytes+1))})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(archive) }))
	defer srv.Close()
	c := New()
	c.HTTP = srv.Client()
	c.ReleaseBase = srv.URL
	got, skips, err := c.CoreFiles(context.Background(), "6.8", "", map[string]string{"index.php": strings.Repeat("0", 32)})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 || skips["index.php"] != "too_large" {
		t.Fatalf("got=%v skipped=%v", got, skips)
	}
}

func TestReleaseCoreFilesInflatedCap(t *testing.T) {
	files := make(map[string][]byte, 17)
	want := make(map[string]string, 17)
	content := []byte(strings.Repeat("x", maxReleaseFileBytes))
	for i := 0; i < 17; i++ {
		p := fmt.Sprintf("wp-includes/%02d.php", i)
		files["wordpress/"+p] = content
		want[p] = checksum(content)
	}
	archive := zipBytes(t, files)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(archive) }))
	defer srv.Close()
	c := New()
	c.HTTP = srv.Client()
	c.ReleaseBase = srv.URL
	_, _, err := c.CoreFiles(context.Background(), "6.8", "", want)
	if err == nil || !strings.Contains(err.Error(), "expands beyond") {
		t.Fatalf("err=%v", err)
	}
}
