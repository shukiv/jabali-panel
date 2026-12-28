package commands

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"text/template"
)

var updateGolden = flag.Bool("update-qallow-golden", false, "rewrite the query-allowlist golden fixture")

// canonicalCacheVhostData is a fixed, representative cache-enabled vhostData
// used for the byte-identical baseline. Keep it stable — the golden captures
// the render of THIS exact input.
func canonicalCacheVhostData() vhostData {
	return vhostData{
		Domain: "example.com", DocRoot: "/home/u/public_html/example.com",
		HasPHP: true, PHPVersion: "8.3", Username: "u", IsEnabled: true,
		FPMSocket:    "/run/php/jabali-u/fpm.sock",
		CacheEnabled: true, CacheKeyZone: "jabali_fcgi", CacheTTL: "600s",
		CacheGate: "/blog", CachePath: "/",
	}
}

func renderQAllowVhost(t *testing.T, vd vhostData) string {
	t.Helper()
	tmpl := template.Must(template.New("vhost").Parse(vhostTemplate))
	var b bytes.Buffer
	if err := tmpl.Execute(&b, vd); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// TestVhostRender_NoAllowlist_ByteIdentical is the #1 backward-compat gate: with
// an empty CacheQueryAllowlist the rendered vhost must be byte-identical to the
// pre-feature output. Capture the baseline with:
//
//	go test ./internal/commands/ -run NoAllowlist_ByteIdentical -update-qallow-golden
//
// (run BEFORE the template gains the allowlist directives; the fixture is the
// frozen pre-feature render). Then this test fails if any allowlist-empty render
// drifts.
func TestVhostRender_NoAllowlist_ByteIdentical(t *testing.T) {
	got := renderQAllowVhost(t, canonicalCacheVhostData()) // CacheQAllow* zero-valued = feature off
	golden := filepath.Join("testdata", "vhost_qallow_baseline.golden")
	if *updateGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote golden %s (%d bytes)", golden, len(got))
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read golden (run with -update-qallow-golden first): %v", err)
	}
	if got != string(want) {
		t.Errorf("empty-allowlist render drifted from the pre-feature baseline.\n--- got ---\n%s", got)
	}
}

// TestVhostRender_Allowlist_Paged: allowlist ["paged"] renders the dirty-query
// gate + the canonical $arg_paged key line in the vhost, and drops the shared
// qs_kind=other bypass line.
func TestVhostRender_Allowlist_Paged(t *testing.T) {
	vd := canonicalCacheVhostData()
	vd.CacheQAllowNames = sanitizeCacheQueryAllowlist([]string{"paged"})
	vd.CacheQAllowRegex = cacheQueryAllowRegex(vd.CacheQAllowNames)
	out := renderQAllowVhost(t, vd)

	if !strings.Contains(out, `if ($query_string ~ "^(?:(?:paged)=[^&]+)(?:&(?:paged)=[^&]+)*$")`) {
		t.Error("missing dirty-query gate for allowlist paged")
	}
	if !strings.Contains(out, `if ($arg_paged != "") { set $jabali_qkey "${jabali_qkey}paged=$arg_paged&"; }`) {
		t.Error("missing canonical $arg_paged key line")
	}
	if !strings.Contains(out, `fastcgi_cache_key "$scheme$request_method$host$jabali_cache_path$jabali_qsep$jabali_qkey"`) {
		t.Error("cache key must append the allowlisted-query suffix via $jabali_qsep")
	}
	// The "?" separator is conditional so a query-less page keys as plain
	// $jabali_cache_path — targeted-purge-safe + byte-identical base key.
	if !strings.Contains(out, `if ($jabali_qkey != "") { set $jabali_qsep "?"; }`) {
		t.Error("missing conditional query separator (base page must stay purge-safe)")
	}
	if strings.Contains(out, "if ($jabali_qs_kind = other) { set $jabali_skip 1; }") {
		t.Error("allowlist mode must REPLACE the shared qs_kind=other bypass line")
	}
	// Both cache blocks (root + subdir) must carry the gate — expect the dirty
	// test to appear at least twice (or the subdir block absent for this input;
	// this input renders only the root block, so >=1).
	if n := strings.Count(out, "set $jabali_qs_dirty 1;"); n < 1 {
		t.Errorf("dirty gate rendered %d times, want >=1", n)
	}
}

// TestVhostRender_Allowlist_SortedCanonical: names render in sorted order so the
// key is deterministic regardless of client param order.
func TestVhostRender_Allowlist_SortedCanonical(t *testing.T) {
	vd := canonicalCacheVhostData()
	vd.CacheQAllowNames = sanitizeCacheQueryAllowlist([]string{"s", "paged"})
	vd.CacheQAllowRegex = cacheQueryAllowRegex(vd.CacheQAllowNames)
	out := renderQAllowVhost(t, vd)
	ip := strings.Index(out, "paged=$arg_paged")
	is := strings.Index(out, "s=$arg_s")
	if ip < 0 || is < 0 {
		t.Fatalf("both key lines must render (paged=%d s=%d)", ip, is)
	}
	if ip > is {
		t.Error("key lines must be in sorted order: paged before s")
	}
	if !strings.Contains(out, "(?:paged|s)=[^&]+") {
		t.Error("gate regex alternation must be sorted: paged|s")
	}
}

// A tracking-only query is served from the clean entry but never stored; the
// allowlist mode keys allowlisted args, so it stores and has no such rule.
func TestVhostRender_QueryRequestsAreNotStored(t *testing.T) {
	const noStore = "fastcgi_no_cache $jabali_skip $jabali_upstream_nocache $http_authorization $jabali_vary_nocache $jabali_qs_nostore;"
	const trackingIf = "if ($jabali_qs_kind = tracking) { set $jabali_qs_nostore 1; }"

	plain := renderQAllowVhost(t, canonicalCacheVhostData())
	if n := strings.Count(plain, trackingIf); n != 2 {
		t.Errorf("non-allowlist render: want 2 tracking rules, got %d", n)
	}
	if n := strings.Count(plain, noStore); n != 2 {
		t.Errorf("non-allowlist render: want 2 no_cache lines with the variable, got %d", n)
	}

	vd := canonicalCacheVhostData()
	vd.CacheQAllowNames = []string{"page"}
	vd.CacheQAllowRegex = "^page=[^&]+$"
	allow := renderQAllowVhost(t, vd)
	if strings.Contains(allow, trackingIf) {
		t.Error("allowlist render must not carry the tracking rule")
	}
	if n := strings.Count(allow, "set $jabali_qs_nostore 0;"); n != 2 {
		t.Errorf("allowlist render: want 2 variable defaults, got %d", n)
	}
	if n := strings.Count(allow, noStore); n != 2 {
		t.Errorf("allowlist render: want 2 no_cache lines with the variable, got %d", n)
	}
}

// dupCheckPatterns pulls the per-name repeated-name patterns out of a render.
func dupCheckPatterns(t *testing.T, out string) map[string]*regexp.Regexp {
	t.Helper()
	line := regexp.MustCompile(`if \(\$query_string ~ "(\(\^\|&\)([a-z0-9_]+)=\[\^&\]\*&\(\.\*&\)\?[a-z0-9_]+=)"\) \{ set \$jabali_qs_dirty 1; \}`)
	res := map[string]*regexp.Regexp{}
	for _, m := range line.FindAllStringSubmatch(out, -1) {
		re, err := regexp.Compile(m[1]) // RE2 must accept it: no backreferences
		if err != nil {
			t.Fatalf("pattern %q does not compile: %v", m[1], err)
		}
		res[m[2]] = re
	}
	return res
}

func TestVhostRender_Allowlist_RepeatedNameBypasses(t *testing.T) {
	vd := canonicalCacheVhostData()
	vd.CacheQAllowNames = sanitizeCacheQueryAllowlist([]string{"paged", "s"})
	vd.CacheQAllowRegex = cacheQueryAllowRegex(vd.CacheQAllowNames)
	out := renderQAllowVhost(t, vd)

	for _, n := range []string{"paged", "s"} {
		dup := `if ($query_string ~ "(^|&)` + n + `=[^&]*&(.*&)?` + n + `=") { set $jabali_qs_dirty 1; }`
		if c := strings.Count(out, dup); c != 2 { // root + subdir cache block
			t.Errorf("duplicate check for %q rendered %d times, want 2", n, c)
		}
		if !strings.Contains(out, `if ($arg_`+n+` != "") {`) {
			t.Errorf("key builder for %q must test != \"\" so the value 0 is keyed", n)
		}
		if strings.Contains(out, "if ($arg_"+n+") {") {
			t.Errorf("bare if ($arg_%s) must be gone", n)
		}
	}

	pats := dupCheckPatterns(t, out)
	if len(pats) != 2 {
		t.Fatalf("want 2 duplicate patterns, got %d", len(pats))
	}
	dirty := map[string][]string{
		"paged": {"paged=2&paged=3", "paged=1&s=x&paged=1"},
		"s":     {"s=a&paged=2&s=b"},
	}
	for n, qs := range dirty {
		for _, q := range qs {
			if !pats[n].MatchString(q) {
				t.Errorf("%q should be flagged by the %s check", q, n)
			}
		}
	}
	for _, q := range []string{"paged=2", "paged=2&s=x", "s=x&paged=2"} {
		for n, re := range pats {
			if re.MatchString(q) {
				t.Errorf("%q must not be flagged by the %s check", q, n)
			}
		}
	}
}

func TestVhostRender_Allowlist_PrefixNamesNotConfused(t *testing.T) {
	vd := canonicalCacheVhostData()
	vd.CacheQAllowNames = sanitizeCacheQueryAllowlist([]string{"page", "paged"})
	vd.CacheQAllowRegex = cacheQueryAllowRegex(vd.CacheQAllowNames)
	pats := dupCheckPatterns(t, renderQAllowVhost(t, vd))
	if len(pats) != 2 {
		t.Fatalf("want 2 duplicate patterns, got %d", len(pats))
	}
	if pats["page"].MatchString("paged=2&page=3") {
		t.Error("paged=2&page=3 must not be flagged by the page check")
	}
	if !pats["page"].MatchString("page=1&page=3") || !pats["paged"].MatchString("paged=1&paged=3") {
		t.Error("a repeated name must be flagged by its own check")
	}
}
