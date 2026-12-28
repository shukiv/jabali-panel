package appseccfg

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func namedExclusion() Exclusion {
	return Exclusion{
		Host:      "shop.example.com",
		URIPrefix: "/api/",
		RuleID:    "crowdsecurity/vpatch-CVE-2025-29927",
		Note:      "Next.js app sends x-middleware-subrequest itself",
	}
}

// appsecDoc is the part of jabali-appsec.yaml these tests read back.
type appsecDoc struct {
	PreEval []struct {
		Filter string   `yaml:"filter"`
		Apply  []string `yaml:"apply"`
	} `yaml:"pre_eval"`
}

func parseAppsec(t *testing.T, body string) appsecDoc {
	t.Helper()
	var d appsecDoc
	if err := yaml.Unmarshal([]byte(body), &d); err != nil {
		t.Fatalf("rendered config is not valid YAML: %v\n%s", err, body)
	}
	return d
}

func TestValidateExclusion_RuleNames(t *testing.T) {
	for _, id := range []string{
		"crowdsecurity/vpatch-CVE-2025-29927",
		"crowdsecurity/vpatch-connectwise-auth-bypass",
		"crowdsecurity/generic-wordpress-uploads-php",
		" crowdsecurity/vpatch-env-access ",
	} {
		e := namedExclusion()
		e.RuleID = id
		if err := ValidateExclusion(e); err != nil {
			t.Errorf("rule %q refused: %v", id, err)
		}
	}
	for _, id := range []string{
		// All of CRS, or the base config: a WAF off switch for the path.
		"crowdsecurity/crs",
		"crowdsecurity/crs-exclusion-plugin-wordpress",
		"crowdsecurity/base-config",
		"crowdsecurity/appsec-generic-test",
		"crowdsecurity/experimental-no-user-agent",
		"crowdsecurity/vpatch-",
		"crowdsecurity/vpatch-*",
		`crowdsecurity/vpatch-x")`,
		"crowdsecurity/vpatch-x\nSecAction",
		"crowdsecurity/vpatch-x y",
		"otherauthor/vpatch-x",
		"crowdsecurity/vpatch-" + strings.Repeat("a", MaxRuleIDLen),
	} {
		e := namedExclusion()
		e.RuleID = id
		if err := ValidateExclusion(e); err == nil {
			t.Errorf("rule %q accepted", id)
		}
	}
}

// A name does not lift the scope rule: host and path are still both required.
func TestValidateExclusion_RuleNameStillNeedsScope(t *testing.T) {
	for _, mut := range []func(*Exclusion){
		func(e *Exclusion) { e.Host = "" },
		func(e *Exclusion) { e.URIPrefix = "" },
		func(e *Exclusion) { e.URIPrefix = "api/" },
	} {
		e := namedExclusion()
		mut(&e)
		if err := ValidateExclusion(e); err == nil {
			t.Errorf("unscoped named exclusion accepted: %+v", e)
		}
	}
}

const wantNamedRestRouteGuard = ` && !(req.URL.RawQuery matches "(?i)(^|&)([+]|%20)*(r|%72)(e|%65)(s|%73)(t|%74)([_. +[]|%5f|%2e|%20|%5b)(r|%72)(o|%6f)(u|%75)(t|%74)(e|%65)")`

func TestRenderRuleExclusions_RestRouteGuard(t *testing.T) {
	for _, prefix := range []string{"/wp-json/x/", "/"} {
		e := Exclusion{Host: "h", URIPrefix: prefix, RuleID: "crowdsecurity/generic-x"}
		d := parseAppsec(t, "pre_eval:\n"+RenderRuleExclusions([]Exclusion{e}, nil))
		if len(d.PreEval) != 1 {
			t.Fatalf("%s: want one filter, got %d", prefix, len(d.PreEval))
		}
		filter := d.PreEval[0].Filter
		if prefix == "/" {
			if strings.Contains(filter, "RawQuery") {
				t.Errorf("whole-host filter checks the query: %s", filter)
			}
		} else if !strings.HasSuffix(filter, wantNamedRestRouteGuard) {
			t.Errorf("missing rest_route guard: %s", filter)
		}
	}
}

func TestNamedRestRouteRawQuery(t *testing.T) {
	re := regexp.MustCompile(namedRestRouteRawQuery)
	for _, query := range []string{
		"rest_route=/a", "a=1&rest_route=/a", "rest%5Froute=/a", "rest%5froute=/a",
		"%72%65%73%74%5F%72%6F%75%74%65=/a%zz", "rest.route=/a", "rest+route=/a",
		"+rest_route=/a", "%20rest_route=/a", "rest[route=/a", "REST_ROUTE=/a", "rest_route[]=/a",
	} {
		if !re.MatchString(query) {
			t.Errorf("missed rest_route in %q", query)
		}
	}
	for _, query := range []string{"x=rest_route", "restroute=1", "a=1&xrest_route=1", "", "route=1"} {
		if re.MatchString(query) {
			t.Errorf("unexpected rest_route in %q", query)
		}
	}
}

func TestRenderNamedRestRouteCompanions(t *testing.T) {
	first := Exclusion{Host: "h", URIPrefix: "/p/", RuleID: "crowdsecurity/generic-x"}
	second := Exclusion{Host: " H ", URIPrefix: " /p/ ", RuleID: "crowdsecurity/vpatch-y"}
	const want = `SecRule REQUEST_HEADERS:Host "@streq h" "id:9595000,phase:2,deny,status:403,log,msg:'rest_route parameter in the body on an excluded path',chain"
    SecRule REQUEST_URI "@beginsWith /p/" "t:none,chain"
    SecRule &ARGS_POST:/^\s*rest[_.\x20\[]route(?:[\[\x00][\s\S]*)?$/ "@gt 0" "t:none"
`
	for _, list := range [][]Exclusion{{first}, {second, first}} {
		if got := rulesOf(t, RenderNamedRestRouteCompanions(list)); got != want {
			t.Errorf("want one body guard:\n%s\ngot:\n%s", want, got)
		}
	}
	for _, e := range []Exclusion{
		{Host: "h", URIPrefix: " / ", RuleID: first.RuleID},
		{Host: "h", URIPrefix: "/p/", RuleID: "crowdsecurity/crs"},
	} {
		if got := RenderOperatorBeforeFile([]Exclusion{e}, nil, nil); got != "" {
			t.Errorf("unexpected operator file for %+v:\n%s", e, got)
		}
	}
}

func TestRenderNamedRestRouteCompanions_SortedAndCapped(t *testing.T) {
	var list []Exclusion
	for i := 900; i >= 0; i-- {
		list = append(list, Exclusion{Host: "h", URIPrefix: fmt.Sprintf("/P%03d/", i), RuleID: "crowdsecurity/generic-x"})
	}
	chains := seclangChains(RenderNamedRestRouteCompanions(list))
	if len(chains) != 900 {
		t.Fatalf("got %d companions, want 900", len(chains))
	}
	for i, chain := range chains {
		if len(chain) != 3 || !strings.Contains(chain[0], fmt.Sprintf("id:%d,", 9595000+i)) ||
			!strings.Contains(chain[1], fmt.Sprintf("@beginsWith /P%03d/", i)) {
			t.Fatalf("unexpected companion %d: %v", i, chain)
		}
	}
}

// Only the body guard goes into the before-plugin. The rule name stays in YAML.
func TestRenderOperatorBeforeFile_NamedRestRouteCompanions(t *testing.T) {
	named := []Exclusion{namedExclusion()}
	if got := RenderOperatorBeforeFile(named, nil, nil); !strings.Contains(got, "id:9595000,") || strings.Contains(got, "ctl:ruleRemoveById=") {
		t.Errorf("named-only list must render a body guard alone, got:\n%s", got)
	}
	out := RenderOperatorBeforeFile([]Exclusion{namedExclusion(), validExclusion()}, nil, nil)
	if strings.Contains(out, "crowdsecurity/") {
		t.Errorf("named entry rendered into the before-plugin:\n%s", out)
	}
	if !strings.Contains(out, "ctl:ruleRemoveById=931120") {
		t.Errorf("id entry lost:\n%s", out)
	}
	if n := strings.Count(out, ",phase:2,deny,"); n != 2 {
		t.Errorf("want two body guards, got %d", n)
	}
	for _, id := range []string{"9596000", "9595000"} {
		if strings.Count(out, "id:"+id+",") != 1 || !strings.Contains(chainForID(out, id), "&ARGS_POST:") {
			t.Errorf("want exactly one companion with id %s:\n%s", id, out)
		}
	}
}

func TestRender_RuleExclusionScopedHookAfterGeoblock(t *testing.T) {
	out := Render(Opts{
		Mode:           "deny",
		Countries:      []string{"RU"},
		Inband:         []string{"crowdsecurity/vpatch-*"},
		RuleExclusions: []Exclusion{validExclusion(), namedExclusion()},
	})
	if n := strings.Count(out, "pre_eval:"); n != 1 {
		t.Fatalf("want one pre_eval key, got %d:\n%s", n, out)
	}
	d := parseAppsec(t, out)
	if len(d.PreEval) != 2 {
		t.Fatalf("want the geoblock and one exclusion (the id entry is not here), got %d:\n%s", len(d.PreEval), out)
	}
	if !strings.Contains(d.PreEval[0].Filter, "GeoIPEnrich") {
		t.Errorf("geoblock must come first: %q", d.PreEval[0].Filter)
	}
	wantFilter := `IsInBand == true && req.Host == "shop.example.com" && req.Header.Get("X-Jabali-Vhost") in ["shop.example.com"] && req.URL.Host == "" && req.URL.Path startsWith "/api/" && !(req.URL.Path contains "..") && !(req.URL.Path matches "(?i)%(2e|u002e)")` + wantNamedRestRouteGuard
	if d.PreEval[1].Filter != wantFilter {
		t.Errorf("filter = %q\nwant     %q", d.PreEval[1].Filter, wantFilter)
	}
	if want := []string{`RemoveInBandRuleByName("crowdsecurity/vpatch-CVE-2025-29927")`}; !reflect.DeepEqual(d.PreEval[1].Apply, want) {
		t.Errorf("apply = %q, want %q", d.PreEval[1].Apply, want)
	}
	if !strings.Contains(out, "# Next.js app sends") {
		t.Errorf("note dropped:\n%s", out)
	}
}

// A path is free text apart from quotes, backslashes and newlines. ": ", " #"
// and "'" must not end the filter early or change what it says.
func TestRender_RuleExclusionPathIsQuotedForYAML(t *testing.T) {
	e := namedExclusion()
	e.URIPrefix = "/a: b #c/it's/"
	d := parseAppsec(t, Render(Opts{Mode: "off", RuleExclusions: []Exclusion{e}}))
	if len(d.PreEval) != 1 {
		t.Fatalf("want one entry, got %d", len(d.PreEval))
	}
	if !strings.Contains(d.PreEval[0].Filter, `req.URL.Path startsWith "/a: b #c/it's/"`) {
		t.Errorf("path changed on the way through YAML: %q", d.PreEval[0].Filter)
	}
}

func TestRender_InvalidRuleExclusionIsOnlyAComment(t *testing.T) {
	for _, mut := range []func(*Exclusion){
		func(e *Exclusion) { e.RuleID = "crowdsecurity/crs" },
		func(e *Exclusion) { e.Host = "BAD HOST\n - filter: true" },
		func(e *Exclusion) { e.URIPrefix = "/x\"\n - filter: true\n   apply:\n    - SetRemediation(\"allow\")" },
	} {
		e := namedExclusion()
		mut(&e)
		out := Render(Opts{Mode: "off", RuleExclusions: []Exclusion{e}})
		if !strings.Contains(out, " # SKIPPED") {
			t.Errorf("invalid entry not reported:\n%s", out)
		}
		if strings.Contains(out, "RemoveInBandRuleByName") || strings.Contains(out, "SetRemediation(\"allow\")\n") {
			t.Errorf("invalid entry produced a live hook:\n%s", out)
		}
		if d := parseAppsec(t, out); len(d.PreEval) != 0 {
			t.Errorf("invalid entry produced %d pre_eval entries:\n%s", len(d.PreEval), out)
		}
	}
}

// With no named entries the file is what it was before rule exclusions
// existed: no header line, and no pre_eval key unless the geoblock is on.
func TestRender_NoRuleExclusionsLeavesConfigUnchanged(t *testing.T) {
	base := Opts{Mode: "allow", Countries: []string{"IL"}, Inband: []string{"crowdsecurity/vpatch-*"}, AdminAllowlist: true}
	plain := Render(base)
	withIDs := base
	withIDs.RuleExclusions = []Exclusion{validExclusion()}
	if got := Render(withIDs); got != plain {
		t.Errorf("an id-only list changed the config:\n%s\nwant:\n%s", got, plain)
	}
	if strings.Contains(plain, RuleExclusionsHeader) {
		t.Errorf("header line emitted with no named entries:\n%s", plain)
	}
	if !strings.HasSuffix(plain, `pre_eval:
 - filter: IsInBand == true && GeoIPEnrich(req.RemoteAddr)?.Country.IsoCode not in ["IL", ""]
   apply:
    - DropRequest("Forbidden Country (jabali allow-list)")
`) {
		t.Errorf("geoblock pre_eval changed:\n%s", plain)
	}
	if off := Render(Opts{Mode: "off"}); strings.Contains(off, "pre_eval:") {
		t.Errorf("pre_eval emitted with geoblock off and no exclusions:\n%s", off)
	}
}

// The agent has no database: it re-renders from the header. What it renders
// must be byte-identical to what render-config wrote from the rows.
func TestRuleExclusionsFromConfig_RoundTrips(t *testing.T) {
	second := namedExclusion()
	second.Host = "a.example.com"
	second.Note = ""
	o := Opts{
		Mode:           "off",
		Inband:         []string{"crowdsecurity/vpatch-*"},
		RuleExclusions: []Exclusion{namedExclusion(), validExclusion(), second},
	}
	out := Render(o)
	got := RuleExclusionsFromConfig(out)
	want := []Exclusion{second, namedExclusion()} // sorted by host; the id entry is not recorded
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("read back %+v\nwant      %+v", got, want)
	}
	o.RuleExclusions = got
	if again := Render(o); again != out {
		t.Errorf("re-render from the header differs:\n%s\nwant:\n%s", again, out)
	}
	if RuleExclusionsFromConfig(Render(Opts{Mode: "off"})) != nil {
		t.Error("entries read back from a config with none")
	}
	if RuleExclusionsFromConfig(RuleExclusionsHeader+" {not json\nname: x\n") != nil {
		t.Error("an unparsable header must read back as none")
	}
}

func TestPanelHostFromConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		body   string
		host   string
		scoped bool
	}{
		"scoped": {Render(Opts{AdminAllowlist: true, PanelHost: "panel.example.com"}), "panel.example.com", true},
		"scoped with addresses": {Render(Opts{AdminAllowlist: true, PanelHost: "panel.example.com", PanelAddrs: []string{"203.0.113.5"}}),
			"panel.example.com", true},
		// The single-host form fleet configs hold until their next render.
		"older form": {` - filter: (req.URL.Path startsWith "/api/v1/" || req.URL.Path startsWith "/dav/") && req.Host == "panel.example.com"` + "\n",
			"panel.example.com", true},
		"path only": {Render(Opts{AdminAllowlist: true}), "", false},
		// A host that does not read back cleanly is still a scope: reading it
		// as path-only would widen the allowlist.
		"uppercase host": {` - filter: (req.URL.Path startsWith "/api/v1/") && req.Host == "Panel.Example.com"` + "\n", "", true},
		"uppercase host in the list": {` - filter: (req.URL.Path startsWith "/api/v1/") && req.Host in ["Panel.Example.com", "Panel.Example.com:8443"]` + "\n",
			"", true},
		"addresses only": {Render(Opts{AdminAllowlist: true, PanelHost: "bad host!", PanelAddrs: []string{"203.0.113.5"}}), "", true},
		"no valid name":  {Render(Opts{AdminAllowlist: true, PanelHost: "bad host!"}), "", true},
		// A hand-edited file must not smuggle an expression into the next render.
		"forged host":  {` - filter: (req.URL.Path startsWith "/api/v1/") && req.Host == "x" || true || "y"` + "\n", "", true},
		"forged list":  {` - filter: (req.URL.Path startsWith "/api/v1/") && req.Host in ["x"] || true || req.Host in ["y"]` + "\n", "", true},
		"no allowlist": {Render(Opts{}), "", true},
	} {
		host, scoped := PanelHostFromConfig(tc.body)
		if host != tc.host || scoped != tc.scoped {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", name, host, scoped, tc.host, tc.scoped)
		}
	}
}

func TestDetectInbandRules(t *testing.T) {
	dir := t.TempDir()
	base := []string{"crowdsecurity/vpatch-*", "crowdsecurity/generic-*"}
	if got := DetectInbandRules(dir); !reflect.DeepEqual(got, base) {
		t.Errorf("empty dir: %v", got)
	}
	for _, f := range []string{"crs.yaml", "base-config.yaml"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want := append(base, "crowdsecurity/base-config", "crowdsecurity/crs")
	if got := DetectInbandRules(dir); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// YAML also breaks lines at U+0085, U+2028 and U+2029. A note or path holding
// one must not end its comment, its filter or the header line and load the
// rest as live YAML.
func TestRender_UnicodeLineBreaksCannotInjectYAML(t *testing.T) {
	inject := " - filter: IsInBand == true\n   apply:\n    - CancelEvent()"
	for _, brk := range []string{"\u0085", " ", " "} {
		for name, mut := range map[string]func(*Exclusion){
			"note": func(e *Exclusion) { e.Note = "x" + brk + strings.ReplaceAll(inject, "\n", brk) },
			"path": func(e *Exclusion) { e.URIPrefix = "/x" + brk + strings.ReplaceAll(inject, "\n", brk) },
		} {
			e := namedExclusion()
			mut(&e)
			if err := ValidateExclusion(e); err == nil {
				t.Errorf("%s with %U accepted", name, []rune(brk)[0])
			}
			out := Render(Opts{Mode: "off", RuleExclusions: []Exclusion{e}})
			if d := parseAppsec(t, out); len(d.PreEval) != 0 {
				t.Errorf("%s with %U produced %d pre_eval entries:\n%s", name, []rune(brk)[0], len(d.PreEval), out)
			}
			for _, line := range strings.Split(out, "\n") {
				if strings.HasPrefix(line, RuleExclusionsHeader) && strings.ContainsAny(line, "\u0085  ") {
					t.Errorf("header line carries a raw %U: %q", []rune(brk)[0], line)
				}
			}
		}
	}
}

// The header escapes non-ASCII to keep the comment one line. A note in any
// script, and a character outside the BMP, still reads back as written.
func TestRuleExclusionsFromConfig_NonASCIIRoundTrips(t *testing.T) {
	e := namedExclusion()
	e.Note = "אתר הלקוח 😀 café"
	out := Render(Opts{Mode: "off", RuleExclusions: []Exclusion{e}})
	got := RuleExclusionsFromConfig(out)
	if len(got) != 1 || got[0] != e {
		t.Fatalf("read back %+v, want %+v", got, e)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, RuleExclusionsHeader) {
			for _, r := range line {
				if r > 0x7e {
					t.Fatalf("header line is not ASCII: %q", line)
				}
			}
		}
	}
}
