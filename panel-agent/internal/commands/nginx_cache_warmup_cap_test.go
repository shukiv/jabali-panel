package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// fakeCurl replaces the exec seam: every curl run is the given shell script.
func fakeCurl(t *testing.T, script string, seen *[]string) {
	t.Helper()
	prev := execCommandContext
	var mu sync.Mutex
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if seen != nil {
			mu.Lock()
			*seen = append(*seen, strings.Join(args, " "))
			mu.Unlock()
		}
		return exec.CommandContext(ctx, "sh", "-c", script)
	}
	t.Cleanup(func() { execCommandContext = prev })
}

func TestWarmupFetchBodyDropsAnOversizedBody(t *testing.T) {
	var seen []string
	fakeCurl(t, "head -c 67108864 /dev/zero", &seen)
	got := warmupFetchBody(context.Background(), "a.example.com", "/sitemap.xml")
	if got != "" {
		t.Fatalf("64 MiB body: got %d bytes, want none", len(got))
	}
	if len(seen) != 1 || !strings.Contains(seen[0], "--max-filesize 2097152") {
		t.Fatalf("curl args = %v, want --max-filesize 2097152", seen)
	}
}

func TestWarmupFetchBodyKeepsABodyUnderTheCap(t *testing.T) {
	fakeCurl(t, "printf '<urlset></urlset>'", nil)
	if got := warmupFetchBody(context.Background(), "a.example.com", "/sitemap.xml"); got != "<urlset></urlset>" {
		t.Fatalf("small body = %q", got)
	}
}

func TestWarmupStatusProbeIsCappedAt64Bytes(t *testing.T) {
	fakeCurl(t, "head -c 1048576 /dev/zero | tr '\\0' 2", nil)
	if code := warmupFetch(context.Background(), "a.example.com", "/"); code != 0 {
		t.Fatalf("oversized status output parsed as %d, want 0", code)
	}
	fakeCurl(t, "printf 200", nil)
	if code := warmupFetch(context.Background(), "a.example.com", "/"); code != 200 {
		t.Fatalf("status = %d, want 200", code)
	}
}

func TestSitemapEntriesExpandsAtMostTwentySubmaps(t *testing.T) {
	var b strings.Builder
	b.WriteString("<sitemapindex>")
	for i := 0; i < 10000; i++ {
		fmt.Fprintf(&b, "<sitemap><loc>https://a.example.com/sub-sitemap-%d.xml</loc></sitemap>\n", i)
	}
	b.WriteString("</sitemapindex>")
	index := b.String()

	prev := warmupFetchBody
	t.Cleanup(func() { warmupFetchBody = prev })
	var sub, entry int
	warmupFetchBody = func(_ context.Context, _, path string) string {
		if strings.HasPrefix(path, "/sub-sitemap-") {
			sub++
			return ""
		}
		entry++
		if path == "/wp-sitemap.xml" {
			return index
		}
		return ""
	}
	sitemapEntries(context.Background(), "a.example.com")
	if sub != 20 {
		t.Fatalf("sub-sitemap fetches = %d, want 20", sub)
	}
	if entry != 3 {
		t.Fatalf("entry-point fetches = %d, want 3", entry)
	}
}

// blockedWarmup stubs the fetches so a warm-up of blockHost waits on release;
// any other host answers at once.
func blockedWarmup(t *testing.T, blockHost string) (started chan struct{}, release chan struct{}) {
	t.Helper()
	pf, pb := warmupFetch, warmupFetchBody
	t.Cleanup(func() { warmupFetch, warmupFetchBody = pf, pb })
	started, release = make(chan struct{}, 4), make(chan struct{})
	warmupFetchBody = func(context.Context, string, string) string { return "" }
	warmupFetch = func(_ context.Context, host, _ string) int {
		if host == blockHost {
			started <- struct{}{}
			<-release
		}
		return 200
	}
	return started, release
}

func warmupCall(host string) (any, error) {
	return nginxCacheWarmupHandler(context.Background(), json.RawMessage(`{"host":"`+host+`"}`))
}

func TestWarmupHandlerRunsOneWarmupPerHost(t *testing.T) {
	started, release := blockedWarmup(t, "a.example.com")
	done := make(chan error, 1)
	go func() { _, err := warmupCall("a.example.com"); done <- err }()
	<-started

	_, err := warmupCall("a.example.com")
	var ae *agentwire.AgentError
	if !errors.As(err, &ae) || ae.Code != agentwire.CodeAlreadyExists {
		t.Fatalf("second call for the same host: err = %v, want AgentError %q", err, agentwire.CodeAlreadyExists)
	}
	if _, err := warmupCall("b.example.com"); err != nil {
		t.Fatalf("another host must not be blocked: %v", err)
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("first call: %v", err)
	}
	if _, err := warmupCall("a.example.com"); err != nil {
		t.Fatalf("the lock was not released after the first call: %v", err)
	}
}

func TestWarmupHandlerReleasesTheHostOnItsErrorPath(t *testing.T) {
	blockedWarmup(t, "none.example.com")
	// A path warm-up of an invalid list still returns a result; cancel the ctx
	// to take the early-exit route out of the handler.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := nginxCacheWarmupHandler(ctx, json.RawMessage(`{"host":"a.example.com","paths":["/x","/y"]}`)); err != nil {
		t.Fatalf("cancelled path warm-up: %v", err)
	}
	if _, err := warmupCall("a.example.com"); err != nil {
		t.Fatalf("host still held after the error path: %v", err)
	}
}

func TestWarmupHandlerAllowsFourWarmupsServerWide(t *testing.T) {
	pf, pb := warmupFetch, warmupFetchBody
	t.Cleanup(func() { warmupFetch, warmupFetchBody = pf, pb })
	started, release := make(chan struct{}, 8), make(chan struct{})
	warmupFetchBody = func(context.Context, string, string) string { return "" }
	warmupFetch = func(context.Context, string, string) int {
		started <- struct{}{}
		<-release
		return 200
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _ = warmupCall(fmt.Sprintf("h%d.example.com", i))
		}(i)
	}
	for i := 0; i < 4; i++ {
		<-started
	}
	_, err := warmupCall("h5.example.com")
	var ae *agentwire.AgentError
	if !errors.As(err, &ae) || ae.Code != agentwire.CodeAlreadyExists {
		t.Fatalf("5th host while 4 run: err = %v, want busy", err)
	}
	close(release)
	wg.Wait()
	if _, err := warmupCall("h5.example.com"); err != nil {
		t.Fatalf("after release: %v", err)
	}
}
