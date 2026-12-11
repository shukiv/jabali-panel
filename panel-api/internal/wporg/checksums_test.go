package wporg

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeWPOrg serves the trimmed real responses in testdata the way the two
// WordPress.org endpoints answer, and counts requests.
func fakeWPOrg(t *testing.T) (*Client, *int32) {
	t.Helper()
	core, err := os.ReadFile("testdata/core-7.2-en_US-excerpt.json")
	if err != nil {
		t.Fatal(err)
	}
	akismet, err := os.ReadFile("testdata/plugin-akismet-5.7.2-excerpt.json")
	if err != nil {
		t.Fatal(err)
	}
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		switch {
		case r.URL.Path == "/core/":
			q := r.URL.Query()
			if q.Get("version") == "7.2" && q.Get("locale") == "en_US" {
				_, _ = w.Write(core)
				return
			}
			_, _ = w.Write([]byte(`{"checksums":false}`)) // what WordPress.org sends for an unknown release
		case r.URL.Path == "/plugins/akismet/5.7.2.json":
			_, _ = w.Write(akismet)
		case r.URL.Path == "/plugins/moved/1.0.json":
			http.Redirect(w, r, "https://evil.example/x.json", http.StatusFound)
		case r.URL.Path == "/plugins/huge/1.0.json":
			_, _ = w.Write([]byte(`{"files":{"a":{"sha256":"` + strings.Repeat("a", maxPluginBytes) + `"}}}`))
		case r.URL.Path == "/plugins/badsum/1.0.json":
			_, _ = w.Write([]byte(`{"files":{"a.php":{"sha256":"not-a-hash"}}}`))
		default:
			http.Error(w, "Not found", http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	c := New()
	c.CoreBase = srv.URL + "/core/"
	c.PluginBase = srv.URL + "/plugins/"
	return c, &hits
}

func TestCore(t *testing.T) {
	c, hits := fakeWPOrg(t)
	sums, fallback, err := c.Core(context.Background(), "7.2", "")
	if err != nil || fallback {
		t.Fatalf("Core(7.2, en_US) = fallback %v, err %v", fallback, err)
	}
	if sums["wp-includes/version.php"] != "8b9df7b4cf5e7d930fcb80f3d3d9f251" || len(sums) != 4 {
		t.Errorf("sums = %v", sums)
	}
	n := atomic.LoadInt32(hits)
	if _, _, err := c.Core(context.Background(), "7.2", "en_US"); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(hits) != n {
		t.Error("a release's checksums never change: the second call must come from the cache")
	}
}

// he_IL has no localized package: WordPress.org answers {"checksums":false},
// and the en_US list is the right one.
func TestCore_LocaleFallback(t *testing.T) {
	c, _ := fakeWPOrg(t)
	sums, fallback, err := c.Core(context.Background(), "7.2", "he_IL")
	if err != nil || !fallback || len(sums) != 4 {
		t.Fatalf("Core(7.2, he_IL) = %d sums, fallback %v, err %v; want the en_US list as fallback", len(sums), fallback, err)
	}
	if _, _, err := c.Core(context.Background(), "9.9.9", "he_IL"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown release: err = %v, want ErrNotFound", err)
	}
}

func TestPlugin(t *testing.T) {
	c, _ := fakeWPOrg(t)
	files, err := c.Plugin(context.Background(), "akismet", "5.7.2")
	if err != nil {
		t.Fatal(err)
	}
	if got := files["readme.txt"]; len(got) != 2 {
		t.Errorf("readme.txt has two accepted sha256 values, got %v", got)
	}
	if got := files[".htaccess"]; len(got) != 1 || got[0] != "63553e7f320285fe2417cdb00664a136958d70baa07d7325e86f0847f11dd17c" {
		t.Errorf(".htaccess = %v", got)
	}
	if _, err := c.Plugin(context.Background(), "premium-thing", "2.0"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a plugin WordPress.org does not have: err = %v, want ErrNotFound", err)
	}
}

func TestPlugin_RefusesBadAnswers(t *testing.T) {
	c, _ := fakeWPOrg(t)
	for _, slug := range []string{"moved", "huge", "badsum"} {
		if _, err := c.Plugin(context.Background(), slug, "1.0"); err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("%s: err = %v, want a refusal (redirect, oversize or a value that is no sha256)", slug, err)
		}
	}
}

// Values read from a customer's site go into URLs only after validation.
func TestInputsValidatedBeforeAnyRequest(t *testing.T) {
	c, hits := fakeWPOrg(t)
	ctx := context.Background()
	for _, v := range []string{"", "7.2/../../x", "7.2?x=1", "7.2#", "../7.2", strings.Repeat("1", 100)} {
		if _, _, err := c.Core(ctx, v, "en_US"); err == nil {
			t.Errorf("Core accepted version %q", v)
		}
		if _, err := c.Plugin(ctx, "akismet", v); err == nil {
			t.Errorf("Plugin accepted version %q", v)
		}
	}
	for _, l := range []string{"en_US&version=1", "../x", "EN"} {
		if _, _, err := c.Core(ctx, "7.2", l); err == nil {
			t.Errorf("Core accepted locale %q", l)
		}
	}
	for _, s := range []string{"../akismet", "akismet/../x", "Akismet", "a b", "-x", ""} {
		if _, err := c.Plugin(ctx, s, "1.0"); err == nil {
			t.Errorf("Plugin accepted slug %q", s)
		}
	}
	if n := atomic.LoadInt32(hits); n != 0 {
		t.Errorf("%d requests went out for invalid input", n)
	}
}
