package appseccfg

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// Single source of the crowdsecurity/jabali-appsec config (ADR-0083
// shape; ADR-0102 follow-up). Today the template is hand-written
// twice — install.sh (bash) + panel-agent security_crowdsec.go (Go,
// full-regenerate on geoblock Apply) — guaranteed to drift
// (feedback_cross_boundary_contracts). Render() is the one producer;
// both callers pass their host-dependent inband set.

func mustContain(t *testing.T, s, sub, why string) {
	t.Helper()
	if !strings.Contains(s, sub) {
		t.Fatalf("%s: missing %q\n--- got ---\n%s", why, sub, s)
	}
}

func mustNotContain(t *testing.T, s, sub, why string) {
	t.Helper()
	if strings.Contains(s, sub) {
		t.Fatalf("%s: unexpected %q\n--- got ---\n%s", why, sub, s)
	}
}

func TestRender_HeaderAndInband(t *testing.T) {
	out := Render(Opts{
		Mode:           "off",
		Inband:         []string{"crowdsecurity/base-config", "crowdsecurity/vpatch-*", "crowdsecurity/generic-*"},
		AdminAllowlist: true,
	})
	mustContain(t, out, "# Managed by jabali", "header")
	mustContain(t, out, "# jabali-mode: off", "mode header line")
	mustContain(t, out, "name: crowdsecurity/jabali-appsec", "config name")
	mustContain(t, out, "default_remediation: ban", "default remediation")
	// GH #1044: oversize request bodies inspect-partial-then-pass instead of
	// being dropped (the 10 MB body-size drop blocked large DB-restore chunks).
	// The 128 KB body limit keeps a large body's check within the bouncer's
	// timeout.
	mustContain(t, out, "on_load:\n - apply:\n    - SetMaxBodySize(131072)\n    - SetBodySizeExceededAction(\"partial\")\n", "128 KB cap + GH#1044 partial hook")
	// on_load must run before inband_rules (it's a startup hook).
	if strings.Index(out, "on_load:") > strings.Index(out, "inband_rules:") {
		t.Fatal("on_load must precede inband_rules")
	}
	mustContain(t, out, "inband_rules:\n - crowdsecurity/base-config\n - crowdsecurity/vpatch-*\n - crowdsecurity/generic-*\n", "inband list in order")
	// ADR-0102: panel-API allowlist present.
	mustContain(t, out, `on_match:
 - filter: (req.URL.Path startsWith "/api/v1/" || req.URL.Path startsWith "/phpmyadmin/" || req.URL.Path startsWith "/jabali-adminer/" || req.URL.Path startsWith "/dav/") && !(req.URL.Path contains "/../") && !(req.URL.Path endsWith "/..")
   apply:
    - CancelEvent()
    - CancelAlert()
    - SetRemediation("allow")
`, "ADR-0102 panel-API allowlist + GH#285 DB-tool allowlist + GH#1146 WebDAV")
	mustContain(t, out, `startsWith "/phpmyadmin/"`, "phpMyAdmin allowlisted from AppSec (GH#285)")
	mustContain(t, out, `startsWith "/jabali-adminer/"`, "Adminer allowlisted from AppSec (GH#285)")
	mustContain(t, out, `startsWith "/dav/"`, "WebDAV allowlisted from AppSec (GH#1146)")
	// No WebmailHosts → no webmail filter line.
	mustNotContain(t, out, `req.Host ==`, "no webmail allowlist when WebmailHosts empty")
	mustNotContain(t, out, `startsWith "mail."`, "must not emit unsafe req.Host startsWith")
	if strings.Contains(out, "pre_eval:") {
		t.Fatalf("mode=off must NOT emit pre_eval:\n%s", out)
	}
	// Deterministic order: inband_rules < on_match.
	if strings.Index(out, "inband_rules:") > strings.Index(out, "on_match:") {
		t.Fatal("inband_rules must precede on_match")
	}
}

func TestRender_WebmailHostsExplicitEquality(t *testing.T) {
	// Mixed-case, dupes, and noise: should be lowercased, deduped,
	// sorted, and stripped of anything outside [a-z0-9.-].
	out := Render(Opts{
		Mode:           "off",
		Inband:         []string{"crowdsecurity/vpatch-*"},
		AdminAllowlist: true,
		WebmailHosts: []string{
			"Mail.Foo.Com",
			"autoconfig.foo.com",
			"mail.foo.com", // dup
			"mail.bar.com",
			"",                     // empty (skip)
			"mail.evil\"injection", // quote (skip)
			"mail..oops.com",       // double dot (skip)
		},
	})
	// Stable equality OR-chain, sorted.
	mustContain(t, out, `req.Host == "autoconfig.foo.com" || req.Host == "mail.bar.com" || req.Host == "mail.foo.com"`, "deterministic equality OR-chain")
	// Must NOT contain unsafe startsWith form anywhere.
	mustNotContain(t, out, `startsWith "mail."`, "explicit equality, never prefix")
	mustNotContain(t, out, `startsWith "autoconfig."`, "explicit equality, never prefix")
	mustNotContain(t, out, `injection`, "noise stripped")
	mustNotContain(t, out, `..oops`, "double-dot label stripped")
}

func TestRender_WebmailHostsOnlyEmitsOnMatchEvenWithoutAdmin(t *testing.T) {
	out := Render(Opts{
		Mode:           "off",
		Inband:         []string{"crowdsecurity/vpatch-*"},
		AdminAllowlist: false,
		WebmailHosts:   []string{"mail.foo.com"},
	})
	mustContain(t, out, "on_match:", "on_match emitted when only WebmailHosts present")
	mustContain(t, out, `req.Host == "mail.foo.com"`, "single-host equality")
	mustNotContain(t, out, `req.URL.Path startsWith "/api/v1/"`, "no admin allowlist filter when AdminAllowlist=false")
}

func TestRender_GeoblockModes(t *testing.T) {
	inb := []string{"crowdsecurity/vpatch-*", "crowdsecurity/generic-*"}

	allow := Render(Opts{Mode: "allow", Countries: []string{"IL", "US"}, Inband: inb, AdminAllowlist: true})
	mustContain(t, allow, "# jabali-mode: allow", "allow mode header")
	mustContain(t, allow, "# jabali-countries: IL,US", "countries header")
	mustContain(t, allow, `pre_eval:
 - filter: IsInBand == true && GeoIPEnrich(req.RemoteAddr)?.Country.IsoCode not in ["IL", "US", ""]
   apply:
    - DropRequest("Forbidden Country (jabali allow-list)")
`, "allow pre_eval (note trailing empty for allow)")

	deny := Render(Opts{Mode: "deny", Countries: []string{"RU"}, Inband: inb, AdminAllowlist: true})
	mustContain(t, deny, `pre_eval:
 - filter: IsInBand == true && GeoIPEnrich(req.RemoteAddr)?.Country.IsoCode in ["RU"]
   apply:
    - DropRequest("Forbidden Country (jabali deny-list)")
`, "deny pre_eval")
	// on_match must coexist with pre_eval, and precede it.
	mustContain(t, deny, "on_match:", "on_match present in deny mode")
	if strings.Index(deny, "on_match:") > strings.Index(deny, "pre_eval:") {
		t.Fatal("on_match must precede pre_eval")
	}
}

func TestRender_AllowlistOptOut(t *testing.T) {
	out := Render(Opts{Mode: "off", Inband: []string{"crowdsecurity/vpatch-*"}, AdminAllowlist: false})
	if strings.Contains(out, "on_match:") {
		t.Fatal("AdminAllowlist=false + no WebmailHosts must NOT emit on_match")
	}
}

func TestRender_GeoExprAgentParity(t *testing.T) {
	// Matches panel-agent renderAppSecGeoblockRule exactly.
	a0 := Render(Opts{Mode: "allow", Countries: nil, Inband: []string{"x"}})
	mustContain(t, a0, `not in [""]`, "allow + no countries → not in [\"\"]")
	d0 := Render(Opts{Mode: "deny", Countries: nil, Inband: []string{"x"}})
	mustContain(t, d0, `in []`, "deny + no countries → in []")
	a2 := Render(Opts{Mode: "allow", Countries: []string{"IL", "US"}, Inband: []string{"x"}})
	mustContain(t, a2, `not in ["IL", "US", ""]`, "allow + N → trailing empty")
	d2 := Render(Opts{Mode: "deny", Countries: []string{"RU"}, Inband: []string{"x"}})
	mustContain(t, d2, `in ["RU"]`, "deny + N")
}

// CrowdSec 1.8 AppSec bot detection (per-server, default OFF).

func TestRender_BotDetectionHeaderRoundTrips(t *testing.T) {
	off := Render(Opts{Mode: "off", Inband: []string{"x"}})
	mustContain(t, off, "# jabali-bot-detection: off", "default off header")
	// jabali-appsec itself must stay engine-version-agnostic: NONE of the 1.8
	// challenge funcs may leak into it (it must keep loading on CrowdSec 1.7.x).
	mustNotContain(t, off, "ExemptFromChallenge", "no challenge funcs in jabali-appsec")
	mustNotContain(t, off, "SendChallenge", "no challenge funcs in jabali-appsec")

	bal := Render(Opts{Mode: "off", Inband: []string{"x"}, BotDetection: "balanced"})
	mustContain(t, bal, "# jabali-bot-detection: balanced", "balanced header")
	mustNotContain(t, bal, "ExemptFromChallenge", "exemptions live in RenderBotExempt, never in jabali-appsec")

	// Unknown mode fails safe to off.
	weird := Render(Opts{Mode: "off", Inband: []string{"x"}, BotDetection: "aggressive"})
	mustContain(t, weird, "# jabali-bot-detection: off", "unknown mode → off")
}

func TestRenderAcquis_OffSingular(t *testing.T) {
	out := RenderAcquis(Opts{})
	mustContain(t, out, "appsec_config: crowdsecurity/jabali-appsec\n", "singular form when off")
	mustNotContain(t, out, "appsec_configs:", "no plural list when off")
	mustContain(t, out, "listen_addr: 127.0.0.1:7422\n", "listener addr")
	mustContain(t, out, "source: appsec\n", "appsec source")
}

// CrowdSec runs one AppSec routine unless the acquis says otherwise, and then
// one slow body holds up every request on the box. Both acquis forms carry it.
func TestRenderAcquis_Routines(t *testing.T) {
	n := AppsecRoutines()
	if n < 1 || n > MaxAppsecRoutines || n > max(1, runtime.NumCPU()) {
		t.Fatalf("AppsecRoutines() = %d, want 1..min(NumCPU=%d, %d)", n, runtime.NumCPU(), MaxAppsecRoutines)
	}
	want := "routines: " + strconv.Itoa(n) + "\n"
	mustContain(t, RenderAcquis(Opts{}), want, "singular acquis sets routines")
	mustContain(t, RenderAcquis(Opts{BotDetection: "balanced", BotConfigs: []string{"crowdsecurity/x"}}), want, "plural acquis sets routines")
}

func TestRenderAcquis_OnComposesSortedLeafConfigs(t *testing.T) {
	out := RenderAcquis(Opts{
		BotDetection: "balanced",
		BotConfigs: []string{
			"crowdsecurity/appsec-bot-challenge-scoring",
			"crowdsecurity/appsec-bot-challenge-scoring-balanced",
			"crowdsecurity/appsec-bot-challenge-exclude-api",
		},
	})
	mustContain(t, out, "appsec_configs:\n", "plural composition form")
	mustNotContain(t, out, "appsec_config: crowdsecurity", "must not also emit the singular key")
	// jabali-appsec + jabali-bot-exempt lead, then the sorted leaf configs.
	mustContain(t, out, ` - crowdsecurity/jabali-appsec
 - crowdsecurity/jabali-bot-exempt
 - crowdsecurity/appsec-bot-challenge-exclude-api
 - crowdsecurity/appsec-bot-challenge-scoring
 - crowdsecurity/appsec-bot-challenge-scoring-balanced
`, "ordered: jabali configs first, then sorted leaf configs")
}

func TestRenderAcquis_ModeOnButNoConfigsStaysSingular(t *testing.T) {
	// Belt: a mode with no discovered leaf configs must NOT emit a plural list
	// referencing nothing (which would be a pointless/needless composition).
	out := RenderAcquis(Opts{BotDetection: "balanced"})
	mustContain(t, out, "appsec_config: crowdsecurity/jabali-appsec\n", "singular when no BotConfigs")
	mustNotContain(t, out, "appsec_configs:", "no empty plural list")
}

// GH #2982: the exemption matches only challenge-file paths. The filter
// anchors the whole path, allows only token characters, and takes no query
// and only GET/HEAD.
const acmeExemptFilter = `req.URL.Path matches "^/[.]well-known/acme-challenge/[A-Za-z0-9_-]+$" && req.URL.RawQuery == "" && req.Method in ["GET", "HEAD"]`

// The admin path allowlists and their bot-exempt twin do not apply to a path
// that climbs out of the prefix.
const noDotDotGuard = `!(req.URL.Path contains "/../") && !(req.URL.Path endsWith "/..")`

func TestRenderBotExempt_PanelPathsRefuseDotDot(t *testing.T) {
	paths := `(req.URL.Path startsWith "/api/v1/" || req.URL.Path startsWith "/.ory/" || req.URL.Path startsWith "/phpmyadmin/" || req.URL.Path startsWith "/jabali-adminer/" || req.URL.Path startsWith "/dav/")`
	mustContain(t, RenderBotExempt(Opts{}), "- filter: "+paths+" && "+noDotDotGuard+"\n", "panel paths guarded")
	mustContain(t, RenderBotExempt(Opts{PanelHost: "panel.example.com"}),
		"- filter: ("+paths+" && "+noDotDotGuard+`) && req.Host in ["panel.example.com", "panel.example.com:8443"]`+"\n", "panel paths guarded and host-scoped")
}

func TestRender_AdminAllowlistRefusesDotDot(t *testing.T) {
	paths := `(req.URL.Path startsWith "/api/v1/" || req.URL.Path startsWith "/phpmyadmin/" || req.URL.Path startsWith "/jabali-adminer/" || req.URL.Path startsWith "/dav/")`
	mustContain(t, Render(Opts{AdminAllowlist: true}), " - filter: "+paths+" && "+noDotDotGuard+"\n", "admin allowlist guarded")
	mustContain(t, Render(Opts{AdminAllowlist: true, PanelHost: "panel.example.com"}),
		" - filter: ("+paths+" && "+noDotDotGuard+`) && req.Host in ["panel.example.com", "panel.example.com:8443"]`+"\n", "admin allowlist guarded and host-scoped")
}

func TestRenderBotExempt_AlwaysExemptsAcme(t *testing.T) {
	out := RenderBotExempt(Opts{})
	mustContain(t, out, "name: crowdsecurity/jabali-bot-exempt", "config name")
	mustContain(t, out, "inband:\n  pre_eval:\n", "inband pre_eval hook (matches upstream exclude configs)")
	// ACME is the highest-severity exemption: unconditional, every host.
	mustContain(t, out, "- filter: "+acmeExemptFilter, "acme exempt filter")
	mustNotContain(t, out, `startsWith "/.well-known/acme-challenge/"`, "prefix-only acme exemption is gone")
	mustContain(t, out, `ExemptFromChallenge("jabali-acme-http01")`, "acme exempt action")
	// Panel + login + tools paths, incl. Kratos /.ory/ (the M6.6/login twin).
	mustContain(t, out, `startsWith "/api/v1/"`, "panel api exempt")
	mustContain(t, out, `startsWith "/.ory/"`, "kratos login exempt")
	mustContain(t, out, `startsWith "/dav/"`, "webdav exempt")
	mustContain(t, out, `ExemptFromChallenge("jabali-panel-paths")`, "panel paths exempt action")
}

func TestRenderBotExempt_PanelHostScopesPanelPathsButNotAcme(t *testing.T) {
	out := RenderBotExempt(Opts{PanelHost: "panel.example.com"})
	// Panel paths get host-scoped exactly like the on_match allowlist.
	mustContain(t, out, `) && req.Host in ["panel.example.com", "panel.example.com:8443"]`, "panel paths scoped to panel host")
	// ...but ACME is NOT host-scoped (every tenant domain renews certs).
	acmeLine := "    - filter: " + acmeExemptFilter + "\n"
	if !strings.Contains(out, acmeLine) {
		t.Fatalf("acme exemption must stay host-agnostic; got:\n%s", out)
	}
}

func TestRenderBotExempt_PerDomainOptOut(t *testing.T) {
	out := RenderBotExempt(Opts{
		BotExemptHosts: []string{"Api.Example.com", "www.api.example.com", "api.example.com"},
	})
	mustContain(t, out, `req.Host == "api.example.com" || req.Host == "www.api.example.com"`, "sorted, deduped opt-out hosts")
	mustContain(t, out, `ExemptFromChallenge("jabali-domain-optout")`, "distinct opt-out label")
	// ACME + panel exemptions always present alongside.
	mustContain(t, out, `ExemptFromChallenge("jabali-acme-http01")`, "acme still exempt")
	mustNotContain(t, out, `startsWith "api."`, "host equality, never prefix")
}

func TestRenderBotExempt_NoOptOutWhenListEmpty(t *testing.T) {
	out := RenderBotExempt(Opts{})
	mustNotContain(t, out, "jabali-domain-optout", "no opt-out filter when list empty")
	// Default scope is "all" — never the selected-mode exemptions.
	mustNotContain(t, out, "jabali-selected", "default scope=all emits no selected-mode exempt")
}

func TestRender_BotScopeHeaderRoundTrips(t *testing.T) {
	all := Render(Opts{Mode: "off", Inband: []string{"x"}, BotDetection: "balanced"})
	mustContain(t, all, "# jabali-bot-detection-scope: all", "default scope header")
	sel := Render(Opts{Mode: "off", Inband: []string{"x"}, BotDetection: "balanced", BotScope: "selected"})
	mustContain(t, sel, "# jabali-bot-detection-scope: selected", "selected scope header")
	weird := Render(Opts{Mode: "off", Inband: []string{"x"}, BotScope: "bogus"})
	mustContain(t, weird, "# jabali-bot-detection-scope: all", "unknown scope → all")
}

func TestRenderBotExempt_SelectedChallengesOnlyIncluded(t *testing.T) {
	out := RenderBotExempt(Opts{
		BotScope:        "selected",
		BotIncludeHosts: []string{"Shop.example.com", "www.shop.example.com", "shop.example.com"},
	})
	// Exempt everyone NOT in the include set → only included hosts are challenged.
	mustContain(t, out, `req.Host not in ["shop.example.com", "www.shop.example.com"]`, "sorted, deduped include set, negated")
	mustContain(t, out, `ExemptFromChallenge("jabali-selected-exclude")`, "selected-exclude label")
	mustNotContain(t, out, "jabali-domain-optout", "opt-out block not emitted in selected scope")
	// ACME still always exempt.
	mustContain(t, out, `ExemptFromChallenge("jabali-acme-http01")`, "acme still exempt in selected scope")
}

func TestRenderBotExempt_SelectedEmptyChallengesNothing(t *testing.T) {
	out := RenderBotExempt(Opts{BotScope: "selected"})
	mustContain(t, out, "- filter: true\n", "unconditional exempt when nothing selected")
	mustContain(t, out, `ExemptFromChallenge("jabali-selected-none")`, "selected-none label")
}

func TestRenderBotExempt_ExemptListIgnoredInSelectedScope(t *testing.T) {
	// A stale opt-out list must not leak challenges through in selected mode.
	out := RenderBotExempt(Opts{
		BotScope:        "selected",
		BotIncludeHosts: []string{"a.com"},
		BotExemptHosts:  []string{"b.com"},
	})
	mustNotContain(t, out, `req.Host == "b.com"`, "exempt list is inert in selected scope")
	mustContain(t, out, `req.Host not in ["a.com"]`, "only the include set drives selected scope")
}

func TestRenderBotExempt_WebmailHostEqualityNeverPrefix(t *testing.T) {
	out := RenderBotExempt(Opts{WebmailHosts: []string{"Mail.Foo.com", "mail.foo.com", "mail.bar.com"}})
	mustContain(t, out, `req.Host == "mail.bar.com" || req.Host == "mail.foo.com"`, "sorted, deduped host equality")
	mustContain(t, out, `ExemptFromChallenge("jabali-webmail")`, "webmail exempt action")
	mustNotContain(t, out, `startsWith "mail."`, "never a client-controlled Host prefix")
}

func TestSanitizeWebmailHosts(t *testing.T) {
	in := []string{
		"  Mail.Example.Com  ",
		"mail.example.com", // dup post-lowercase
		"mail.bar.com",
		"",                // empty
		".leading.dot",    // leading dot
		"trailing.dot.",   // trailing dot
		"double..dot.com", // empty label
		"weird\nhost",     // newline
		"quote\"host",     // quote
		"a.com",
		strings.Repeat("a", 254), // too long
	}
	got := sanitizeWebmailHosts(in)
	want := []string{"a.com", "mail.bar.com", "mail.example.com"}
	if len(got) != len(want) {
		t.Fatalf("len(got)=%d want=%d (got=%v)", len(got), len(want), got)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("got[%d]=%q want %q", i, got[i], want[i])
		}
	}
}

// GH #404 (revised, ADR-0147): the WordPress page-builder exemption is a
// SCOPED CRS rule-ID drop in the before-plugin, NOT an on_match blanket
// allow. Render() must therefore emit NO WP path-allow / SetRemediation for
// any wp path — that surface moved entirely into CRSPluginBefore().
func TestRender_NoWordPressBlanketAllow(t *testing.T) {
	out := Render(Opts{Mode: "off", Inband: []string{"crowdsecurity/vpatch-*"}, AdminAllowlist: true})
	mustNotContain(t, out, "wp-json/elementor", "no WP path-allow in the rendered yaml")
	mustNotContain(t, out, "wordpress_logged_in_", "no cookie-gated WP exemption in the yaml")
	mustNotContain(t, out, "/wp-admin/admin-ajax.php", "no WP admin-ajax allow in the yaml")
	// /api/v1/ admin allowlist is unaffected.
	mustContain(t, out, `startsWith "/api/v1/"`, "admin /api/v1/ allowlist intact")
}

// GH #404: the builder false-positive rules are dropped surgically in the
// CRS before-plugin — only 911100/942550/932370, only on the builder paths,
// and never as a SetRemediation("allow") blanket exemption.
func TestCRSPluginBefore_WordPressBuilderExclusions(t *testing.T) {
	out := CRSPluginBefore()
	for _, id := range []string{"911100", "942550", "932370"} {
		mustContain(t, out, "ctl:ruleRemoveById="+id, "drops builder FP rule "+id)
	}
	mustContain(t, out, `"@rx ^/wp-json/elementor/"`, "scoped to elementor REST")
	mustContain(t, out, `^/wp-admin/admin-ajax`, "scoped to admin-ajax")
	mustContain(t, out, `^/wp-admin/post`, "scoped to post.php")
	// wp/v2 is deliberately NOT excluded — public read surface stays fully inspected.
	mustNotContain(t, out, `^/wp-json/wp/v2/`, "public wp/v2 REST must keep full CRS coverage")
	// GH #594: the upstream WordPress CRS-exclusion plugin is activated, which
	// covers admin-ajax/builder false positives (incl. 942151) comprehensively.
	mustContain(t, out, "tx.wordpress-rule-exclusions-plugin_enabled=1", "WP exclusion plugin activated")
	// Elementor admin-ajax drops are limited to the approved CRS IDs on the
	// actions field and exact privileged POST action.
	mustContain(t, out, `id:9599400,phase:2,pass,nolog,chain`, "field-scoped Elementor rule present")
	mustContain(t, out, `ctl:ruleRemoveTargetById=942151;ARGS:actions`, "SQLi ID scoped to actions")
	mustContain(t, out, `ctl:ruleRemoveTargetById=941310;ARGS:description`, "Hebrew description ID scoped to description")
	mustNotContain(t, out, `id:9599210`, "JAB-227: no-op-only rule removed, must not be resurrected")
	mustNotContain(t, out, "ctl:ruleRemoveTargetByTag=attack-sqli", "tag-wide removal must not return")
	// admin-ajax phase-1 rule must NOT carry the broad tag drop (only narrow ById).
	mustContain(t, out, `^/wp-admin/admin-ajax\.php" "id:9599201,phase:1,pass,nolog,chain"`+"\n    "+TraversalGuard+`,ctl:ruleRemoveById=911100,ctl:ruleRemoveById=942550,ctl:ruleRemoveById=932370"`, "admin-ajax phase-1 keeps only narrow ById drops")
	// Surgical, not blanket: no path-allow, no remediation override.
	mustNotContain(t, out, `SetRemediation`, "before-plugin must not blanket-allow")
}

// JAB-193 / JAB-227: the Code Snippets exclusion (9599220) is GONE.
//
// It expressed "stand down rce + php-injection on this authenticated REST save"
// entirely through ctl:ruleRemoveTargetByTag. The August 2026 test found this
// construct ineffective on the then-tested CrowdSec version; why that differed
// from 1.8.2/1.8.3 is unknown. Converting it would mean
// dropping ~27 rules (attack-rce + attack-injection-php at PL1) on that path — a
// far bigger hole than the false positive it was fixing, and exactly what the
// WAF-hole guard in crs_plugin_test.go exists to forbid.
//
// So that FP remains unaddressed rather than papered over by a directive that
// does not have supporting current-version evidence. Reopen with
// per-rule evidence: which single rules actually fire on that endpoint.
func TestCRSPluginBefore_CodeSnippetsExclusionRemoved(t *testing.T) {
	out := CRSPluginBefore()
	mustNotContain(t, out, "id:9599220", "no-op-only rule must not be resurrected")
	mustNotContain(t, out, "ctl:ruleRemoveTargetByTag=attack-rce", "dead construct must not return")
	mustNotContain(t, out, "ctl:ruleRemoveTargetByTag=attack-injection-php", "dead construct must not return")
}

const (
	testVhostClauses = `(req.Host == "autoconfig.a.test" || req.Host == "mail.a.test")`
	testVhostList    = `req.Header.Get("X-Jabali-Vhost") in ["autoconfig.a.test", "mail.a.test"]`
)

var testVhostHosts = []string{"mail.a.test", "autoconfig.a.test"}

// lineWith returns the line of s that contains sub ("" when none).
func lineWith(s, sub string) string {
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, sub) {
			return l
		}
	}
	return ""
}

func TestRender_WebmailFilterNamesServerBlock(t *testing.T) {
	out := Render(Opts{Mode: "off", Inband: []string{"crowdsecurity/vpatch-*"}, AdminAllowlist: true, WebmailHosts: testVhostHosts})
	want := ` - filter: ` + testVhostClauses + ` && ` + testVhostList
	if got := lineWith(out, `req.Host == "autoconfig.a.test"`); got != want {
		t.Fatalf("webmail filter:\n got %q\nwant %q", got, want)
	}
	// The admin-path entry is untouched.
	wantAdmin := ` - filter: (req.URL.Path startsWith "/api/v1/" || req.URL.Path startsWith "/phpmyadmin/" || req.URL.Path startsWith "/jabali-adminer/" || req.URL.Path startsWith "/dav/") && ` + noDotDotPath
	if got := lineWith(out, `startsWith "/api/v1/"`); got != wantAdmin {
		t.Fatalf("admin filter changed:\n got %q\nwant %q", got, wantAdmin)
	}
}

func TestRenderBotExempt_WebmailFilterNamesServerBlock(t *testing.T) {
	out := RenderBotExempt(Opts{WebmailHosts: testVhostHosts})
	want := `    - filter: ` + testVhostClauses + ` && ` + testVhostList
	if got := lineWith(out, `req.Host == "autoconfig.a.test"`); got != want {
		t.Fatalf("webmail exempt filter:\n got %q\nwant %q", got, want)
	}
}

func TestVhostHeader_AbsentWithoutWebmailHosts(t *testing.T) {
	mustNotContain(t, Render(Opts{Mode: "off", Inband: []string{"x"}, AdminAllowlist: true}), VhostHeader, "Render, no webmail hosts")
	mustNotContain(t, RenderBotExempt(Opts{}), VhostHeader, "RenderBotExempt, no webmail hosts")
}

func TestHostMatchConf_SetsVhostHeaderFirst(t *testing.T) {
	raw, err := os.ReadFile("../../install/nginx/jabali-host-match.conf")
	if err != nil {
		t.Fatal(err)
	}
	conf := string(raw)
	setLine := `ngx.req.set_header("` + VhostHeader + `", ngx.var.server_name)`
	set := strings.Index(conf, setLine)
	if set < 0 {
		t.Fatalf("host-match conf does not contain %q", setLine)
	}
	block := strings.Index(conf, "rewrite_by_lua_block {")
	if block < 0 || set < block {
		t.Fatal("header is not set inside the rewrite block")
	}
	// Skip the comment lines: only code `return` counts.
	for _, l := range strings.Split(conf[block:set], "\n") {
		if strings.Contains(l, "return") {
			t.Fatalf("a return precedes the header: %q", l)
		}
	}
}

func TestRender_WebmailFilterKeepsBlockCountry(t *testing.T) {
	inb := []string{"crowdsecurity/vpatch-*"}
	base := ` - filter: ` + testVhostClauses + ` && ` + testVhostList
	const ip = `GeoIPEnrich(req.RemoteAddr)?.Country.IsoCode`
	cases := []struct {
		name      string
		o         Opts
		want      string
		wantGeo   string
		geoAbsent bool
	}{
		{"allow", Opts{Mode: "allow", Countries: []string{"IL", "US"}},
			base + ` && !(` + ip + ` not in ["IL", "US", ""])`,
			` - filter: IsInBand == true && ` + ip + ` not in ["IL", "US", ""]`, false},
		{"deny", Opts{Mode: "deny", Countries: []string{"CN"}},
			base + ` && !(` + ip + ` in ["CN"])`,
			` - filter: IsInBand == true && ` + ip + ` in ["CN"]`, false},
		{"off", Opts{Mode: "off"}, base, "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.o.Inband, c.o.AdminAllowlist, c.o.WebmailHosts = inb, true, testVhostHosts
			out := Render(c.o)
			if got := lineWith(out, `req.Host == "autoconfig.a.test"`); got != c.want {
				t.Fatalf("webmail filter:\n got %q\nwant %q", got, c.want)
			}
			if c.geoAbsent {
				mustNotContain(t, out, "GeoIPEnrich", "no geo text with geoblock off")
			} else if got := lineWith(out, "IsInBand == true && GeoIPEnrich"); got != c.wantGeo {
				t.Fatalf("pre_eval line:\n got %q\nwant %q", got, c.wantGeo)
			}
		})
	}
}

func TestRender_AdminPathsKeepBlockCountry(t *testing.T) {
	const paths = `req.URL.Path startsWith "/api/v1/" || req.URL.Path startsWith "/phpmyadmin/" || req.URL.Path startsWith "/jabali-adminer/" || req.URL.Path startsWith "/dav/"`
	const ip = `GeoIPEnrich(req.RemoteAddr)?.Country.IsoCode`
	const host = `req.Host in ["panel.example.com", "panel.example.com:8443"]`
	allow := ` && !(` + ip + ` not in ["IL", "US", ""])`
	deny := ` && !(` + ip + ` in ["CN"])`
	pd := `(` + paths + `) && ` + noDotDotPath
	cases := []struct {
		name string
		o    Opts
		want string
	}{
		{"allow with panel host", Opts{Mode: "allow", Countries: []string{"IL", "US"}, PanelHost: "panel.example.com"},
			` - filter: (` + pd + allow + `) && ` + host},
		{"deny with panel host", Opts{Mode: "deny", Countries: []string{"CN"}, PanelHost: "panel.example.com"},
			` - filter: (` + pd + deny + `) && ` + host},
		{"allow without panel host", Opts{Mode: "allow", Countries: []string{"IL", "US"}},
			` - filter: ` + pd + allow},
		{"off with panel host", Opts{Mode: "off", PanelHost: "panel.example.com"},
			` - filter: (` + pd + `) && ` + host},
		{"off without panel host", Opts{Mode: "off"}, ` - filter: ` + pd},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.o.Inband, c.o.AdminAllowlist = []string{"crowdsecurity/vpatch-*"}, true
			if got := lineWith(Render(c.o), `startsWith "/api/v1/"`); got != c.want {
				t.Fatalf("admin filter:\n got %q\nwant %q", got, c.want)
			}
		})
	}
}

func TestPanelHostFromConfig_RoundTripsWithBlockCountry(t *testing.T) {
	modes := []Opts{{Mode: "off"}, {Mode: "allow", Countries: []string{"IL", "US"}}, {Mode: "deny", Countries: []string{"CN"}}}
	for _, m := range modes {
		for _, ph := range []string{"", "panel.example.com"} {
			o := m
			o.Inband, o.AdminAllowlist, o.PanelHost = []string{"crowdsecurity/vpatch-*"}, true, ph
			host, scoped := PanelHostFromConfig(Render(o))
			if host != ph || scoped != (ph != "") {
				t.Errorf("mode %q panel host %q: read back (%q, %v)", m.Mode, ph, host, scoped)
			}
		}
	}
}
