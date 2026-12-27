package commands

// nginx_cache_warmup.go — GH #615. After cache is enabled (or purged), the
// FastCGI microcache is cold: the first visitor to each URL pays the full PHP
// regen. Pre-warm it by fetching the homepage + a bounded slice of the site's
// sitemap THROUGH THE LOCAL nginx (curl --resolve pins the host to this box, so
// the real vhost + FPM pool run and each fetch stores a cache entry). Bounded
// and best-effort — warmup never blocks or fails the enable/purge it follows.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/hostreserve"
)

type cacheWarmupParams struct {
	Host    string `json:"host"`
	MaxURLs int    `json:"max_urls"`
	// Paths warms exactly these same-host paths instead of homepage + sitemap.
	// The WordPress purge-spool watcher sends the paths it just purged, so the
	// next visitor gets a cache HIT instead of a cold render. Entries that are
	// not plain "/..." paths are skipped; at most cacheWarmupHardMax are warmed.
	Paths []string `json:"paths,omitempty"`
}

// maxWarmPathLen bounds one requested path (a URL path, not a document).
const maxWarmPathLen = 2048

// sanitizeWarmPaths keeps the plain same-host paths from paths, in order,
// de-duplicated and capped at cacheWarmupHardMax. It returns how many entries
// were invalid (empty entries and duplicates are dropped without counting).
// The paths come from a tenant's WordPress through the purge spool, so only a
// path that starts with a single "/" and holds no whitespace or control
// characters is fetched: never a scheme, a "//host", or anything that could
// change which host curl talks to.
func sanitizeWarmPaths(paths []string) (out []string, invalid int) {
	seen := map[string]bool{}
	for _, raw := range paths {
		if raw == "" {
			continue
		}
		ok := len(raw) <= maxWarmPathLen && strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//")
		for i := 0; ok && i < len(raw); i++ {
			if c := raw[i]; c <= 0x20 || c == 0x7f {
				ok = false
			}
		}
		if !ok {
			invalid++
			continue
		}
		if seen[raw] {
			continue
		}
		seen[raw] = true
		if len(out) < cacheWarmupHardMax {
			out = append(out, raw)
		}
	}
	return out, invalid
}

// warmExactPaths fetches each path in order with the same pacing and circuit
// breaker as the sitemap warmup, and reports the same stats shape.
func warmExactPaths(ctx context.Context, host string, requested []string) map[string]any {
	paths, invalid := sanitizeWarmPaths(requested)
	start := time.Now()
	var attempted, warmed, failed, consecFail int
	var firstError string
	circuitBroken := false
	for i, path := range paths {
		if ctx.Err() != nil {
			break
		}
		if consecFail >= cacheWarmupMaxConsecFail {
			circuitBroken = true
			firstError = fmt.Sprintf("circuit-broken after %d consecutive failures (first: %s)", consecFail, firstError)
			break
		}
		if i > 0 {
			select {
			case <-time.After(cacheWarmupPaceDelay):
			case <-ctx.Done():
			}
		}
		code := warmupFetch(ctx, host, path)
		attempted++
		if code >= 200 && code < 400 {
			warmed++
			consecFail = 0
			continue
		}
		failed++
		consecFail++
		if firstError == "" {
			firstError = fmt.Sprintf("%s -> %d", path, code)
		}
	}
	return map[string]any{
		"ok":             true,
		"host":           host,
		"requested":      len(requested),
		"clamped_to":     len(paths),
		"attempted":      attempted,
		"warmed":         warmed,
		"skipped":        invalid,
		"failed":         failed,
		"first_error":    firstError,
		"circuit_broken": circuitBroken,
		"duration_ms":    time.Since(start).Milliseconds(),
	}
}

const (
	cacheWarmupDefaultMax = 20
	cacheWarmupHardMax    = 50
	cacheWarmupPerURL     = 12 * time.Second
	// JAB-95 Phase 4: pace requests so warmup can't spike PHP-FPM, and stop
	// after too many consecutive failures so a struggling site isn't hammered.
	cacheWarmupPaceDelay     = 150 * time.Millisecond
	cacheWarmupMaxConsecFail = 5
)

const (
	// warmupMaxBody caps the body kept from one fetch. The tenant's site
	// decides what it sends, so a sitemap past this is treated as none.
	warmupMaxBody = 2 << 20
	// warmupStatusMax caps the status probe, which only reads %{http_code}.
	warmupStatusMax = 64
	// sitemapMaxSubmaps caps the sub-sitemaps fetched per entry point.
	sitemapMaxSubmaps = 20
)

// warmupSlots allows one warm-up per host and 4 in flight server-wide; a
// call past either is refused as busy, never queued.
var warmupSlots = hostreserve.NewKeyedSemaphore(1, 4)

// curlCapped runs curl and returns at most max bytes of its stdout. When more
// arrives it kills curl and returns "": the caller treats an oversized body
// as no body.
func curlCapped(ctx context.Context, max int64, args []string) string {
	cmd := execCommandContext(ctx, "curl", args...)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return ""
	}
	cmd.Stderr = nil // curl runs with -s; its stderr goes to /dev/null, not memory
	if err := cmd.Start(); err != nil {
		return ""
	}
	data, _ := io.ReadAll(io.LimitReader(pipe, max+1))
	over := int64(len(data)) > max
	if over {
		_ = cmd.Process.Kill()
	}
	// A non-zero curl exit (63 --max-filesize stops at exactly max bytes, 28
	// timeout, partial read) means the body is cut short: treat it as no body.
	werr := cmd.Wait()
	if over || werr != nil {
		return ""
	}
	return string(data)
}

// locRe pulls URLs out of a sitemap (both urlset <loc> and sitemapindex <loc>).
var locRe = regexp.MustCompile(`(?i)<loc>\s*([^<\s]+)\s*</loc>`)

// warmupFetch requests one absolute path through the local nginx, priming the
// microcache. Returns the HTTP status (0 on connection failure).
var warmupFetch = func(ctx context.Context, host, path string) int {
	if path == "" {
		path = "/"
	}
	args := []string{
		"-s", "-o", "/dev/null", "-w", "%{http_code}",
		"-k", "--max-time", "12", // GH #639: no -L (don't follow redirects off the pinned hop)
		"-A", "jabali-cache-warmup/1.0",
		"--resolve", host + ":443:" + probeTargetIP,
		"--resolve", host + ":80:" + probeTargetIP,
		"https://" + host + path,
	}
	fctx, cancel := context.WithTimeout(ctx, cacheWarmupPerURL)
	defer cancel()
	out := curlCapped(fctx, warmupStatusMax, args)
	code := 0
	fmt.Sscanf(strings.TrimSpace(out), "%d", &code)
	return code
}

// warmupFetchBody fetches a URL's body (for the sitemap), bounded.
var warmupFetchBody = func(ctx context.Context, host, path string) string {
	args := []string{
		"-s", "-k", "--max-time", "12", "--max-filesize", strconv.Itoa(warmupMaxBody), // GH #639: no -L (don't follow redirects off the pinned hop)
		"-A", "jabali-cache-warmup/1.0",
		"--resolve", host + ":443:" + probeTargetIP,
		"--resolve", host + ":80:" + probeTargetIP,
		"https://" + host + path,
	}
	fctx, cancel := context.WithTimeout(ctx, cacheWarmupPerURL)
	defer cancel()
	return curlCapped(fctx, warmupMaxBody, args)
}

// sitemapEntry is one URL discovered in a sitemap, with the optional priority
// and lastmod hints SEO plugins (Yoast/RankMath) emit. WP core sitemaps omit
// both, so they default to priority 0.5 / empty lastmod and ranking falls back
// to the URL value tier.
type sitemapEntry struct {
	path     string
	priority float64
	lastmod  string
}

var (
	urlBlockRe  = regexp.MustCompile(`(?is)<url>(.*?)</url>`)
	priorityRe  = regexp.MustCompile(`(?i)<priority>\s*([0-9.]+)\s*</priority>`)
	lastmodRe   = regexp.MustCompile(`(?i)<lastmod>\s*([^<\s]+)\s*</lastmod>`)
	dateArchive = regexp.MustCompile(`^/(19|20)\d\d/`)
)

// sitemapMaxEntries bounds how many URLs we parse+rank. Parsing is cheap (just
// the XML), and the caller only warms `max-1` of the ranked result, so a
// generous ceiling costs little while giving ranking enough to work with.
const sitemapMaxEntries = 2000

// parseUrlset extracts <url> entries (loc + optional priority/lastmod) from a
// urlset sitemap body, resolved to same-host paths.
func parseUrlset(host, body string) []sitemapEntry {
	var out []sitemapEntry
	for _, m := range urlBlockRe.FindAllStringSubmatch(body, -1) {
		block := m[1]
		loc := locRe.FindStringSubmatch(block)
		if loc == nil {
			continue
		}
		path := toSameHostPath(host, loc[1])
		if path == "" {
			continue
		}
		e := sitemapEntry{path: path, priority: 0.5}
		if pr := priorityRe.FindStringSubmatch(block); pr != nil {
			if f, err := strconv.ParseFloat(pr[1], 64); err == nil {
				e.priority = f
			}
		}
		if lm := lastmodRe.FindStringSubmatch(block); lm != nil {
			e.lastmod = lm[1]
		}
		out = append(out, e)
	}
	return out
}

// sitemapEntries fetches the site's sitemap and returns the same-host URL
// entries. Tries the WP core sitemap first, then generic sitemap.xml. One level
// of sitemap-index expansion (WP core's wp-sitemap.xml is an index).
func sitemapEntries(ctx context.Context, host string) []sitemapEntry {
	seen := map[string]bool{}
	var entries []sitemapEntry
	addUrlset := func(body string) {
		for _, e := range parseUrlset(host, body) {
			if seen[e.path] {
				continue
			}
			seen[e.path] = true
			entries = append(entries, e)
		}
	}
	for _, entry := range []string{"/wp-sitemap.xml", "/sitemap.xml", "/sitemap_index.xml"} {
		body := warmupFetchBody(ctx, host, entry)
		locs := locRe.FindAllStringSubmatch(body, -1)
		if len(locs) == 0 {
			continue
		}
		// Sub-<loc> that are .xml sitemaps → index; expand one level. Otherwise
		// this body is itself a urlset.
		isIndex := false
		expanded := 0
		for _, m := range locs {
			u := strings.ToLower(m[1])
			if strings.Contains(u, "sitemap") && strings.HasSuffix(u, ".xml") {
				isIndex = true
				if expanded >= sitemapMaxSubmaps {
					break
				}
				expanded++
				addUrlset(warmupFetchBody(ctx, host, toSameHostPath(host, m[1])))
				if len(entries) >= sitemapMaxEntries {
					return entries
				}
			}
		}
		if !isIndex {
			addUrlset(body)
		}
		if len(entries) > 0 {
			break
		}
	}
	return entries
}

// warmValueTier ranks a path by how much it benefits from a warm cache. Higher
// warms first. Homepage/shop + WooCommerce product & category pages are hottest;
// tag/author/date/paged archives are low value and warm last.
func warmValueTier(path string) int {
	lp := strings.ToLower(path)
	switch {
	case lp == "/":
		return 4
	case strings.HasPrefix(lp, "/shop") ||
		strings.Contains(lp, "/product/") ||
		strings.Contains(lp, "/product-category/"):
		return 3
	case strings.Contains(lp, "/tag/") ||
		strings.Contains(lp, "/author/") ||
		strings.Contains(lp, "/page/") ||
		dateArchive.MatchString(lp):
		return 1
	default:
		return 2 // pages + posts
	}
}

// prioritizeWarmPaths orders sitemap entries: value tier first, then the
// sitemap priority hint, then most-recently-modified. Stable so equal entries
// keep sitemap order. Returns the ordered paths. (JAB-95 Phase 2)
func prioritizeWarmPaths(entries []sitemapEntry) []string {
	sort.SliceStable(entries, func(i, j int) bool {
		ti, tj := warmValueTier(entries[i].path), warmValueTier(entries[j].path)
		if ti != tj {
			return ti > tj
		}
		if entries[i].priority != entries[j].priority {
			return entries[i].priority > entries[j].priority
		}
		return entries[i].lastmod > entries[j].lastmod // ISO dates sort lexically; recent first
	})
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.path)
	}
	return out
}

// toSameHostPath returns the absolute path of u only if u is on host (defends
// against a sitemap pointing off-site); "" otherwise.
func toSameHostPath(host, u string) string {
	u = strings.TrimSpace(u)
	if strings.HasPrefix(u, "/") {
		return u
	}
	for _, pre := range []string{"https://", "http://"} {
		if strings.HasPrefix(u, pre) {
			rest := u[len(pre):]
			slash := strings.IndexByte(rest, '/')
			h := rest
			path := "/"
			if slash >= 0 {
				h = rest[:slash]
				path = rest[slash:]
			}
			if strings.EqualFold(h, host) {
				return path
			}
			return ""
		}
	}
	return ""
}

// effectiveWarmupMax resolves the URL budget: a non-positive request falls back
// to the default, anything over the hard cap is clamped to it. The caller reports
// this as clamped_to so the panel can show when the requested limit was reduced
// (JAB-95 Phase 1).
func effectiveWarmupMax(requested int) int {
	m := requested
	if m <= 0 {
		m = cacheWarmupDefaultMax
	}
	if m > cacheWarmupHardMax {
		m = cacheWarmupHardMax
	}
	return m
}

func nginxCacheWarmupHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p cacheWarmupParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse params: %v", err)}
	}
	host := strings.TrimSpace(strings.ToLower(p.Host))
	if !probeDomainRe.MatchString(host) {
		return nil, csInvalidArg(fmt.Sprintf("invalid host %q", p.Host))
	}
	// One warm-up per host: a second call gets the conflict code, which the
	// panel treats as "already running". The lock is per host and is always
	// released, including on the error paths.
	release, ok := warmupSlots.TryAcquire(host)
	if !ok {
		return nil, &agentwire.AgentError{Code: agentwire.CodeAlreadyExists, Message: "a warm-up for this host is already running, or too many warm-ups are running"}
	}
	defer release()
	if len(p.Paths) > 0 {
		return warmExactPaths(ctx, host, p.Paths), nil
	}
	// JAB-95 Phase 1: report the effective limit instead of silently clamping,
	// and return rich stats so the panel/UI can show what actually happened.
	requested := p.MaxURLs
	max := effectiveWarmupMax(requested)
	clampedTo := max

	start := time.Now()
	var attempted, warmed, failed, consecFail int
	var firstError string
	note := func(path string, code int) {
		attempted++
		if code >= 200 && code < 400 {
			warmed++
			consecFail = 0
			return
		}
		failed++
		consecFail++
		if firstError == "" {
			firstError = fmt.Sprintf("%s -> %d", path, code)
		}
	}
	// JAB-95 Phase 2: homepage first, then sitemap URLs in priority order
	// (high-value pages before low-value archives) so a small budget warms the
	// pages most likely to be hit, not just the first sitemap entries.
	note("/", warmupFetch(ctx, host, "/"))
	warmed2 := 0
	circuitBroken := false
	for _, path := range prioritizeWarmPaths(sitemapEntries(ctx, host)) {
		if ctx.Err() != nil || warmed2 >= max-1 {
			break
		}
		if path == "/" {
			continue // homepage already warmed above
		}
		// JAB-95 Phase 4: stop early if the site keeps failing, so warmup
		// doesn't pound a struggling backend through the whole list.
		if consecFail >= cacheWarmupMaxConsecFail {
			circuitBroken = true
			firstError = fmt.Sprintf("circuit-broken after %d consecutive failures (first: %s)", consecFail, firstError)
			break
		}
		// Pace so warmup never spikes PHP-FPM.
		select {
		case <-time.After(cacheWarmupPaceDelay):
		case <-ctx.Done():
		}
		note(path, warmupFetch(ctx, host, path))
		warmed2++
	}
	return map[string]any{
		"ok":             true,
		"host":           host,
		"requested":      requested,
		"clamped_to":     clampedTo,
		"attempted":      attempted,
		"warmed":         warmed,
		"skipped":        0, // freshness detection lands in a later phase.
		"failed":         failed,
		"first_error":    firstError,
		"circuit_broken": circuitBroken,
		"duration_ms":    time.Since(start).Milliseconds(),
	}, nil
}

func init() {
	Default.Register("nginx.cache_warmup", nginxCacheWarmupHandler)
}
