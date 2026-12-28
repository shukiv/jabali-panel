// Package appseccfg is the single source of the
// crowdsecurity/jabali-appsec AppSec config (ADR-0083 shape;
// ADR-0102 follow-up). It replaces two hand-written copies — the
// bash heredoc in install.sh and the Go string template in
// panel-agent security_crowdsec.go (which fully regenerates the file
// on every geoblock Apply). Both now call Render so the schema, the
// ADR-0102 admin-API allowlist, and the geoblock pre_eval cannot
// drift.
//
// The inband-rule set is host-dependent (install.sh presence-gates it
// by stat'ing /etc/crowdsec/appsec-rules/*; the agent uses its fixed
// set) so it is a parameter, not baked in — only the template is
// single-sourced.
package appseccfg

import (
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// MaxBodyBytes is the AppSec engine's body limit (SetMaxBodySize); see the
// on_load comment in Render for what happens past it. CrowdSec's default is
// 10 MB, and the check costs a few ms per KB, so a 1.9 MB page-builder save
// took 8 s on the test box; at 128 KB the slowest body measured took 0.9 s,
// well within the bouncer's APPSEC_PROCESS_TIMEOUT (2026-11-29).
// SetMaxBodySize ships with SetBodySizeExceededAction (crowdsec #4355, 1.7.8).
const MaxBodyBytes = 128 * 1024

// MaxAppsecRoutines caps the AppSec engine's parallel routines.
const MaxAppsecRoutines = 4

// AppsecRoutines is the number of requests the AppSec engine inspects at once:
// one per CPU, at most MaxAppsecRoutines. CrowdSec's default is 1, so one slow
// request made every other request on the box wait behind it. Each routine
// adds ~4 MB RSS.
// install.sh computes the same value (min(nproc, 4)) for its copy of the acquis.
func AppsecRoutines() int {
	return max(1, min(runtime.NumCPU(), MaxAppsecRoutines))
}

// Opts is everything a caller must supply. Inband is the presence-gated
// rule list (caller decides which files exist). Mode is
// "off"|"allow"|"deny"; Countries are ISO-3166-1 alpha-2 codes used by
// the geoblock pre_eval for allow/deny modes.
type Opts struct {
	Mode           string
	Countries      []string
	Inband         []string
	AdminAllowlist bool
	// PanelHost (GH #706) scopes the admin path-allowlist to the panel host so a
	// tenant vhost serving /api/v1/, /phpmyadmin/, or /jabali-adminer/ paths cannot
	// bypass AppSec. Empty = path-only (fallback; never breaks the operator tools).
	// The scope takes the host bare and with the panel port (PanelHostForms).
	PanelHost string
	// PanelAddrs are IPv4 addresses that name the panel too, when an admin
	// opens it by address (LocalPanelAddrs). Used only with PanelHost.
	PanelAddrs []string
	// WebmailHosts is the explicit allowlist of FQDNs exempted from
	// CrowdSec AppSec. These are the dedicated webmail/autodiscover
	// vhosts served exclusively by Bulwark + Stalwart, both of which
	// auth-gate their own traffic — CRS rule 911100 ("Method not
	// allowed by policy") otherwise 403s Bulwark's PUT /api/auth/
	// session, which the SPA needs to hydrate the impersonation
	// session after the JWT exchange.
	//
	// Caller MUST populate from a managed source (the panel-api
	// reconciler writes /var/lib/jabali-panel/webmail-hosts.list from the
	// domain repo every pass; render-config + agent both read that
	// file). MUST NOT be derived from the request — `req.Host
	// startsWith "mail."` is bypassable via arbitrary Host headers
	// reaching the default_server (which serves phpMyAdmin).
	WebmailHosts []string
	// BotDetection selects AppSec bot-detection / challenge mode (CrowdSec
	// 1.8): "off" (default), "balanced" (reject fingerprint score >= 75) or
	// "permissive" (>= 100). It changes nothing in the jabali-appsec config
	// itself — it drives RenderAcquis (which composes the bot-challenge
	// configs via appsec_configs) and RenderBotExempt.
	//
	// SAFETY: emitting bot-challenge config on an engine < 1.8 FATALs
	// crowdsec (unknown appsec funcs) → AppSec AND all scenario enforcement
	// go down (fail-open). Callers MUST version-gate (engine >= 1.8, bouncer
	// >= 1.2.2) BEFORE turning this on, and validate the config before reload.
	BotDetection string
	// BotConfigs is the enabled bot-challenge appsec-CONFIG names the caller
	// discovered from cscli after installing the collection (e.g.
	// crowdsecurity/appsec-bot-challenge-scoring, -scoring-balanced,
	// -exclude-api, ...). The leaf set is version-dependent, so — like Inband
	// — it is a parameter, not hardcoded. Consumed only by RenderAcquis, and
	// only when BotDetection != "off". A collection NAME here would FATAL the
	// engine ("no appsec-config found"); pass leaf CONFIG names only.
	BotConfigs []string
	// BotExemptHosts is the operator's per-domain opt-out list: FQDNs whose
	// domains should NOT be bot-challenged even when the server-wide mode is
	// on (e.g. an API/webhook-heavy site). Consumed by RenderBotExempt as an
	// additional Host-equality ExemptFromChallenge, sanitised like WebmailHosts.
	// The caller expands www.<domain>; this only renders what it is given.
	BotExemptHosts []string
	// BotScope selects which sites the challenge applies to when BotDetection
	// is on: "all" (default — challenge every site, carve exceptions via
	// BotExemptHosts) or "selected" (challenge ONLY BotIncludeHosts; every
	// other Host is exempted). Unknown → "all" (fail-safe: never silently
	// un-challenge the whole box).
	BotScope string
	// BotIncludeHosts is the per-domain opt-IN list, used only when
	// BotScope=="selected": these Hosts are challenged and all others exempted.
	// Empty in selected mode means "challenge nothing" (rendered explicitly as
	// an unconditional exemption, not left to `not in []` edge semantics).
	// Caller expands www.<domain>; sanitised like the other host lists.
	BotIncludeHosts []string
	// BotPathExclusions are the per-path opt-outs: one path prefix of one host
	// (optionally for some methods) that skips the challenge, in either scope.
	// Validated as they render; see bot_path_exclusions.go.
	BotPathExclusions []BotPathExclusion
	// ChallengePage makes RenderBotExempt name the jabali challenge page
	// (challenge.template_path, CrowdSec >= 1.8.3). An older engine refuses
	// the key and does not start, so the agent sets it only on an engine it
	// read as >= 1.8.3, with a valid page file on disk.
	ChallengePage bool
	// RuleExclusions are the operator exclusions that name an AppSec rule
	// (crowdsecurity/vpatch-…): each renders as a pre_eval
	// RemoveInBandRuleByName scoped to one host and one path prefix, and the
	// list is recorded in the header (RuleExclusionsHeader) so the agent's
	// re-renders keep it. Entries by CRS rule id are ignored here; they render
	// into the operator before-plugin. See rule_exclusions.go.
	RuleExclusions []Exclusion
	// VhostNames maps a host name to the nginx server blocks that list it
	// (first server_name of each), from LocalVhostNames. Host-scoped entries
	// also require the serving block to be one of these. nil = each host's own
	// name (and, for www., the name without it).
	VhostNames map[string][]string
}

// botScope normalises Opts.BotScope to "all" (default) or "selected".
func botScope(o Opts) string {
	if o.BotScope == "selected" {
		return "selected"
	}
	return "all"
}

// AppsecListenAddr is the TCP loopback the AppSec engine listens on; the
// crowdsec-nginx-bouncer dials it via APPSEC_URL=http://127.0.0.1:7422.
const AppsecListenAddr = "127.0.0.1:7422"

// JabaliAppsecConfigName / JabaliBotExemptConfigName are the appsec-config
// `name:` values the acquisition references. The exempt config is composed
// into the acquis (alongside the upstream bot-challenge configs) only when
// bot detection is on.
const (
	JabaliAppsecConfigName    = "crowdsecurity/jabali-appsec"
	JabaliBotExemptConfigName = "crowdsecurity/jabali-bot-exempt"
)

// botDetectionMode normalises Opts.BotDetection to one of the three valid
// values, defaulting anything unknown to "off" (fail-safe: an unrecognised
// mode never composes bot-challenge config into the acquis).
func botDetectionMode(o Opts) string {
	switch o.BotDetection {
	case "balanced", "permissive":
		return o.BotDetection
	default:
		return "off"
	}
}

// allowExpr/denyExpr reproduce panel-agent renderAppSecGeoblockRule
// EXACTLY (byte parity is the point of single-sourcing):
//
//	no countries  → allow `""`         deny ``
//	N countries    → allow `"A", "B", ""`  deny `"A", "B"`
func geoExpr(codes []string, allow bool) string {
	if len(codes) == 0 {
		if allow {
			return `""`
		}
		return ""
	}
	q := make([]string, len(codes))
	for i, c := range codes {
		q[i] = `"` + c + `"`
	}
	j := strings.Join(q, ", ")
	if allow {
		return j + `, ""`
	}
	return j
}

// sanitizeWebmailHosts dedupes, lowercases, and rejects anything that
// would break the YAML literal or the seclang expr. Valid hostnames are
// strictly [a-z0-9.-], 1-253 chars; anything else is dropped. Returns
// a stable-sorted slice for deterministic output (write-on-diff stays
// stable even when the source list comes back in random order).
func sanitizeWebmailHosts(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, h := range in {
		h = strings.ToLower(strings.TrimSpace(h))
		if !validHostName(h) {
			continue
		}
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

// validHostName reports whether h (already lowercased) is a plain host name:
// 1-253 chars of [a-z0-9.-], no empty labels, no leading or trailing dot.
func validHostName(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, r := range h {
		if !(r == '.' || r == '-' || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return !strings.HasPrefix(h, ".") && !strings.HasSuffix(h, ".") && !strings.Contains(h, "..")
}

// CRSPluginBeforePath is the jabali-owned CRS "before" plugin file.
// crowdsecurity/crs globs crs-plugins/*/*-before.conf (via its
// seclang_files_rules) and runs them BEFORE the CRS detection rules
// (REQUEST-933 PHP-injection, REQUEST-949 anomaly blocking), which is
// exactly where a targeted exclusion must sit. The jabali/ subdir is
// not hub-managed, so it survives crowdsec hub updates; render-config
// rewrites it on every install + `jabali update`.
const CRSPluginBeforePath = "/var/lib/crowdsec/data/crs-plugins/jabali/jabali-before.conf"

// CRSPluginOperatorBeforePath holds the operator-managed exclusions, split out
// of CRSPluginBeforePath (GH #1655). The agent re-renders the built-in file
// (CRSPluginBefore) at every boot from static content and has no database
// access; when the operator section shared that file, each agent restart —
// update, crash, reboot, manual — rewrote it to built-ins-only and dropped
// every operator exclusion until the next `render-config`, silently re-banning
// users. A separate file in the same hub-free jabali/ subdir — matched by the
// same crs-plugins/*/*-before.conf glob — is written only by render-config and
// never touched by the agent, so operator exclusions survive a restart. Order
// relative to jabali-before.conf is irrelevant: operator rules are
// self-contained ctl:ruleRemoveById in phase 1, with no cross-file dependency.
const CRSPluginOperatorBeforePath = "/var/lib/crowdsec/data/crs-plugins/jabali/jabali-operator-before.conf"

// Elementor save rule IDs are intentionally limited to the observed XSS,
// RCE, PHP, Node and protocol false positives. SQLi IDs are separately listed
// because they are approved only for the actions field of Elementor saves.
const elementorSaveFieldIDs = "941100 941110 941130 941160 941170 941180 941190 941270 941310 941370 941390 932125 932130 932140 932230 932235 932260 933160 933210 934100 934101 920540"
const elementorSaveSQLiIDs = "942170 942230 942151"

// googleOAuthScopeRx permits only complete, space-delimited Google OAuth
// scope lists that can occur in the WordPress Login with Google callback.
// 930120 normalizes repeated URL slashes before evaluating its target; accept
// both the raw and normalized Google URL forms here.
const googleOAuthScopeRx = `^(?:openid|email|profile|https:/{1,2}www\.googleapis\.com/auth/userinfo\.(?:email|profile))(?: (?:openid|email|profile|https:/{1,2}www\.googleapis\.com/auth/userinfo\.(?:email|profile)))*$`

// CRSPluginBefore returns the body of the jabali CRS "before" plugin —
// targeted CrowdSec AppSec / CRS false-positive exclusions that must run
// before the detection + anomaly-scoring rules.
//
// Jabali CRS-plugin SecRule id range: 9,599,000–9,599,999.
//
// Keep every exclusion as narrow as the evidence. On 2026-12-14, A/B tests on
// CrowdSec 1.8.2 and 1.8.3 with CRS 4.0 confirmed that chained phase:2
// ctl:ruleRemoveTargetById=<rule>;ARGS:<field> works, and other arguments stay
// inspected. An August 2026 test on an older, unspecified CrowdSec version
// found these constructs ineffective; the reason for the different result is
// unknown. Tag removals and bare ;ARGS keys remain banned because they are
// broader than the field-scoped exclusions used here. A path-allow remains
// banned. The Google scope target removal below was verified on CrowdSec
// 1.8.3; on older versions it may be a no-op, so the false positive stays
// until that box upgrades.
func CRSPluginBefore() string {
	body := `# Managed by jabali — CRS "before" exclusion plugin.
# DO NOT hand-edit. Written by ` + "`jabali appsec render-config`" + `.
# Loaded by crowdsecurity/crs via the crs-plugins/*/*-before.conf glob,
# BEFORE REQUEST-933 (PHP injection) + REQUEST-949 (anomaly blocking).
#
# Activate the upstream crowdsecurity/crs-exclusion-plugin-wordpress (GH #594).
# It is installed + listed in jabali-appsec.yaml inband_rules but inert by
# default: wordpress-rule-exclusions-before.conf strips ALL its own rules
# (9507100-9507999) when tx.wordpress-rule-exclusions-plugin_enabled == 0, and
# nothing set it. Setting it here turns on the upstream-maintained, SURGICAL
# (per-rule, per-endpoint — NOT a path-allow) WordPress exclusion set, which
# clears many WP false-positives across the 942/941/932 families on the
# standard WP endpoints. This file sorts before wordpress/ in the
# crs-plugins/*/*-before.conf glob, so the flag is set before that plugin's
# self-strip check runs. Respects ADR-0147's "surgical, no blanket bypass".
# NOTE (GH #594): Elementor saves put widget HTML/CSS/JS in the actions field,
# where the upstream WordPress exclusions do not cover every observed false
# positive. The field-scoped rules below remove only the observed CRS rule IDs
# from that field when the privileged Elementor save action is present.
SecAction "id:9599000,phase:1,nolog,pass,setvar:tx.wordpress-rule-exclusions-plugin_enabled=1"
#
# Earlier broad tag removals (JAB-227) were removed rather than converted.
# Elementor false positives are now handled by the exact, field-scoped CRS ID
# list below; tag-wide removals remain prohibited. The Code Snippets false
# positive remains unaddressed pending evidence for a comparably narrow rule.
#
# Allow text/plain as a request Content-Type (arizot-e.com incident,
# 2026-08-02). CRS 920420 blocks any CT outside tx.allowed_request_content_type
# (+5 critical = instant anomaly block), and the CRS 4.0 default list omits
# text/plain. But text/plain is what navigator.sendBeacon() sends BY DEFAULT
# for string payloads, and a common jQuery $.ajax contentType habit in WP
# plugins (the stg-site street picker GETs its city JSON with it) — so stock
# WordPress/WooCommerce sites kept crossing the appsec-native threshold and
# banning real shoppers. cPanel/DirectAdmin stacks don't police CT, so plugin
# authors never see it. Trade-off: a text/plain body is not parsed into ARGS,
# so ARGS rules don't inspect such bodies — marginal, since attackers can
# already pick an allowed CT and almost no PHP endpoint parses text/plain.
# CRS 901162 only seeds the default when the var is unset, and this plugin
# file loads before the CRS rule files, so pre-seeding here wins. Full
# default list (REQUEST-901-INITIALIZATION.conf 901162) + text/plain:
SecAction "id:9599001,phase:1,nolog,pass,setvar:'tx.allowed_request_content_type=|application/x-www-form-urlencoded| |multipart/form-data| |multipart/related| |text/xml| |application/xml| |application/soap+xml| |application/json| |application/cloudevents+json| |application/cloudevents-batch+json| |text/plain|'"
#
# Every path-scoped exclusion below has a traversal guard in its chain: the
# REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" link. REQUEST_URI is the URI as the
# client wrote it, and nginx resolves ".." segments before it picks a location,
# so a URI can match an exclusion's prefix here and still be served outside
# it. The guard decodes the URI twice (for nginx,
# and for a proxied app that decodes again) and refuses the exclusion while a
# ".." segment is left. A ".." inside a name ("a..b") is not a segment.
#
# WordPress admin false positives that depend on a site's content or plugins
# (933120 on an admin list search, 942100 on content posted to admin-ajax.php)
# are per-site exclusions, not built-ins: a built-in turns the rule off on every
# WordPress site of every server. Add one with 'jabali appsec exclusion add'.
# --wp-login-only checks only the name of a wordpress_logged_in_* cookie, which
# anyone can send: fine for XSS rules (941...), not for these injection rules,
# where an IP allowlist for the editors is the safe choice.
#
# 911100 / 942550 / 932370 vs WordPress page builders (GH #404). Saving an
# Elementor page POSTs arbitrary HTML/CSS/JSON markup that trips method-
# enforcement (911100), JSON-SQLi (942550) and the RCE rule (932370),
# pushing the inbound anomaly score past 949110 -> a ~4h AppSec ban on the
# editor's OWN IP. Drop ONLY those three rule IDs, ONLY on the builder
# endpoints. Every other rule still inspects these paths, so XSS (941),
# LFI (930), path traversal, other SQLi/RCE rules, etc. stay fully active
# (surgical, not a path-allow). Replaces the rejected on_match
# blanket-allow exemption (ADR-0147 revised).
#
# Elementor and term-editor false positives (2026-12-14). The Elementor
# exception is keyed to the exact privileged POST action and actions field;
# editedtag is keyed to the exact privileged POST action and description field.
# These field-scoped drops leave every CRS rule on every other argument
# inspected. SQLi remains on except the explicitly listed IDs on Elementor's
# actions field, and CrowdSec virtual-patch rules remain active. No cookie gate
# is needed because WordPress's privileged handlers enforce capability and
# nonce checks. Residual risk: contributor+
# stored XSS inside Elementor's actions JSON is no longer caught by these CRS
# IDs. This lets operators stop allowlisting editor IP addresses for these saves.
# A rest_route parameter can make WordPress serve a different REST route.
SecRule REQUEST_URI "@rx ^/wp-json/elementor/"       "id:9599200,phase:1,pass,nolog,chain"
    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,chain"
    SecRule &ARGS_GET:` + restRouteSelector + ` "@eq 0" "ctl:ruleRemoveById=911100,ctl:ruleRemoveById=942550,ctl:ruleRemoveById=932370"
SecRule &ARGS_POST "@gt 0" "id:9599203,` + restRouteDenyActions + `"
    SecRule REQUEST_URI "@rx ^/wp-json/elementor/" "t:none,chain"
    SecRule &ARGS_POST:` + restRouteSelector + ` "@gt 0" "t:none"
# WordPress does not route REST requests through the wp-admin paths below.
SecRule REQUEST_URI "@rx ^/wp-admin/post\.php"       "id:9599202,phase:1,pass,nolog,chain"
    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,ctl:ruleRemoveById=911100,ctl:ruleRemoveById=942550,ctl:ruleRemoveById=932370"
SecRule REQUEST_URI "@rx ^/wp-admin/admin-ajax\.php" "id:9599201,phase:1,pass,nolog,chain"
    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,ctl:ruleRemoveById=911100,ctl:ruleRemoveById=942550,ctl:ruleRemoveById=932370"
# Elementor save: remove only evidenced rule IDs from the actions field of the
# exact POST action, with no GET action/actions ambiguity or array action.
SecRule REQUEST_URI "@rx ^(?:/[^/?#]+)*/wp-admin/admin-ajax\.php(?:[?#]|$)" "id:9599400,phase:2,pass,nolog,chain"
    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,chain"
    SecRule &ARGS:action "@eq 1" "chain"
    SecRule &ARGS_NAMES:/^action\[/ "@eq 0" "chain"
    SecRule ARGS_POST:action "@streq elementor_ajax" "chain"
    SecRule &ARGS_GET:actions "@eq 0" "chain"
    SecRule ARGS_POST:actions "@contains \"save_builder\"" "__ELEMENTOR_SAVE_CTL__"
# Hebrew editedtag description can trip 941310. Keep other fields and actions
# fully inspected; require the exact privileged POST action.
SecRule REQUEST_URI "@rx ^(?:/[^/?#]+)*/wp-admin/edit-tags\.php(?:[?#]|$)" "id:9599401,phase:2,pass,nolog,chain"
    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,chain"
    SecRule &ARGS:action "@eq 1" "chain"
    SecRule &ARGS_NAMES:/^action\[/ "@eq 0" "chain"
    SecRule ARGS_POST:action "@streq editedtag" "chain"
    SecRule &ARGS_GET:description "@eq 0" "chain"
    SecRule ARGS_POST:description "@rx .+" "ctl:ruleRemoveTargetById=941310;ARGS:description"
# Google OAuth callbacks can include userinfo.profile, whose .profile
# suffix appears in lfi-os-files.data and triggers CRS 930120. Exclude only
# 930120 on ARGS:scope, only for an exact allowlisted Google scope list, and
# only when exactly one scope argument exists. Other 930xxx rules continue to
# inspect the request. This target removal needs a CrowdSec version where ctl
# target removal works; see the CRSPluginBefore header above (verified on
# 1.8.3). On older versions it is a no-op and the false positive stays until
# that box upgrades.
SecRule &ARGS:scope "@eq 1" "id:9599410,phase:2,pass,nolog,chain"
    SecRule ARGS:scope "@rx ` + googleOAuthScopeRx + `" "t:none,t:utf8toUnicode,t:urlDecodeUni,t:normalizePathWin,ctl:ruleRemoveTargetById=930120;ARGS:scope"
#
# Code Snippets plugin (JAB-193). POST /wp-json/code-snippets/v1/snippets/<id>
# saves a PHP snippet, so the JSON body legitimately IS PHP source — <?php,
# function calls, superglobals. CRS scores it exactly as it would score an RCE
# payload (observed on a production editor: rce: 5, php_injection: 5,
# anomaly: 10 -> inline 403) and the editor simply cannot save their work. The
# stopgap was allowlisting that one contractor's IP out of the ENTIRE WAF,
# permanently — strictly worse than a scoped rule drop.
#
# There is no narrower content signal available here: accepting code IS the
# endpoint's purpose, so no payload shape distinguishes a legitimate save from
# an injection attempt. Scope on identity and reach instead:
#   - Chained on a wordpress_logged_in_* cookie. An UNAUTHENTICATED request to
#     the same path keeps FULL rce + php-injection scoring. A forged cookie
#     buys an attacker nothing by itself — the route is capability-gated
#     (manage_options) and nonce-checked by the plugin, so WordPress answers
#     401/403 long before a snippet is written; the cookie only decides whether
#     CRS scores the body, never whether the write is allowed.
#   - Only the two families that fire on source text, and only on ARGS +
#     REQUEST_BODY. Headers, cookies and the URI stay inspected, and every
#     other family (SQLi, XSS, LFI, traversal, scanner detection) stays fully
#     active on this path.
#   - v[0-9]+ so a future API version can't silently re-break saves.
# 933120 vs WooCommerce checkout (arizot-e.com incident, 2026-08-02).
# WooCommerce 8.5+ order attribution submits a field literally named
# wc_order_attribution_user_agent with every checkout AJAX call — and
# "user_agent" is an entry in php-config-directives.data, so CRS 933120
# (PHP config directive found, PL1/CRITICAL, +5 = anomaly threshold) fires
# on EVERY legitimate checkout: on the flat arg at ?wc-ajax=checkout and
# via the serialized post_data blob at ?wc-ajax=update_order_review. A few
# field edits in one session cross the appsec-native scenario threshold and
# hand a paying customer a 4h IP ban mid-purchase.
# Drop ONLY 933120's inspection of ONLY those two args, ONLY on wc-ajax
# endpoints. All other rules still inspect both args (a real attack value
# there is still caught), and 933120 stays active everywhere else.
SecRule REQUEST_URI "@contains wc-ajax=" "id:9599300,phase:1,pass,nolog,chain"
    SecRule &ARGS_GET:` + restRouteSelector + ` "@eq 0" "ctl:ruleRemoveById=933120"
SecRule &ARGS_POST "@gt 0" "id:9599301,` + restRouteDenyActions + `"
    SecRule REQUEST_URI "@contains wc-ajax=" "t:none,chain"
    SecRule &ARGS_POST:` + restRouteSelector + ` "@gt 0" "t:none"
#
# 932120 vs DokuWiki sprintdoc icons (GH #1641, docs.itflow.org). The sprintdoc
# template serves its UI icons through lib/tpl/sprintdoc/svg.php?svg=<name>, and
# icon names like "format-list-bulleted-square" contain "format-list" — an entry
# in windows-powershell-commands.data — so CRS 932120 ("Windows PowerShell
# Command Found", RCE) fires on every page that renders that icon. Observed: 40
# blocks across 10 distinct source IPs on that one asset path — the textbook
# shape of a false positive, and it hands legit readers a ~4h AppSec ban.
# This is a platform default, not a per-host exclusion: Jabali installs DokuWiki
# itself (DefaultSubdirectory "wiki"), so without it an operator installs
# DokuWiki + the common sprintdoc template and real users get banned with no clue
# why. Safe to ship built-in: 932120 detects *Windows* PowerShell on a Linux/PHP
# box, the target is a static-icon handler that executes nothing, and every other
# rule still inspects the path. Drop ONLY 932120, ONLY on sprintdoc's svg.php.
# The optional leading segment matches both a root install (/lib/tpl/...) and the
# default /wiki/ subdir install (/wiki/lib/tpl/...); [^/?]+ is one path segment,
# never crossing into a deeper path or the query string.
SecRule REQUEST_URI "@rx ^(/[^/?]+)?/lib/tpl/sprintdoc/svg\.php" "id:9599310,phase:1,pass,nolog,chain"
    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,ctl:ruleRemoveById=932120"
`
	return strings.Replace(body, "__ELEMENTOR_SAVE_CTL__", elementorSaveTargetControls(), 1)
}

func elementorSaveTargetControls() string {
	ids := strings.Fields(elementorSaveFieldIDs + " " + elementorSaveSQLiIDs)
	controls := make([]string, 0, len(ids))
	for _, id := range ids {
		controls = append(controls, "ctl:ruleRemoveTargetById="+id+";ARGS:actions")
	}
	return strings.Join(controls, ",")
}

// CRSPluginAfterPath is the jabali-owned CRS "after" plugin file.
// crowdsecurity/crs loads crs-plugins/*/*-after.conf LAST, after every
// REQUEST-9xx rule is defined, so a config-time SecRuleUpdateTargetById there
// has a rule to update. In the before file the same directive runs before the
// rule exists and does nothing.
const CRSPluginAfterPath = "/var/lib/crowdsec/data/crs-plugins/jabali/jabali-after.conf"

// CRSPluginAfter returns the body of the jabali CRS "after" plugin: targets a
// CRS rule should not inspect, removed from that one rule only. Each line
// stays as narrow as CRS's own exclusions (932230 already skips the __utm
// analytics cookies). Verified on CrowdSec 1.8.2: the WooCommerce cookie
// passes, the same value in any other cookie is still blocked by 932230, and
// a command inside an sbjs_ cookie is still blocked by the other RCE rules.
func CRSPluginAfter() string {
	return `# Managed by jabali — CRS "after" plugin. DO NOT hand-edit.
# Written by ` + "`jabali appsec render-config`" + ` and by jabali-agent at start.
# Loaded by crowdsecurity/crs via the crs-plugins/*/*-after.conf glob, after the
# CRS rules, so SecRuleUpdateTargetById finds the rule it narrows.
#
# WooCommerce (8.5+) Order Attribution sets the sourcebuster cookies sbjs_* on
# every visitor, in the form "typ=typein|||src=(direct)|||...|||id=(none)". 932230
# (Unix command injection, 2-3 chars) reads "|id" as a command, so a WooCommerce
# shop's visitors were blocked. Only 932230 stops reading those cookies.
SecRuleUpdateTargetById 932230 "!REQUEST_COOKIES:/^sbjs_/"
`
}

// VhostHeader is the request header install/nginx/jabali-host-match.conf sets
// to the nginx server block that serves the request.
const VhostHeader = "X-Jabali-Vhost"

// geoDropCond is the condition under which the geoblock drops a request
// (without the IsInBand guard); "" when the mode is off. allow-list: drop
// everything NOT in the set; the trailing "" keeps requests whose GeoIP lookup
// yields no country (local / private ranges) reachable.
func geoDropCond(mode string, countries []string) string {
	switch mode {
	case "allow":
		return `GeoIPEnrich(req.RemoteAddr)?.Country.IsoCode not in [` + geoExpr(countries, true) + `]`
	case "deny":
		return `GeoIPEnrich(req.RemoteAddr)?.Country.IsoCode in [` + geoExpr(countries, false) + `]`
	}
	return ""
}

// webmailFilter matches a request for one of the (sanitized) webmail hosts
// that nginx also serves from that host's own server block: the Host header
// alone is client-chosen and nginx falls back to the socket's default block
// when no name matches.
func webmailFilter(hosts []string) string {
	eq := make([]string, len(hosts))
	q := make([]string, len(hosts))
	for i, h := range hosts {
		eq[i] = `req.Host == "` + h + `"`
		q[i] = `"` + h + `"`
	}
	return "(" + strings.Join(eq, " || ") + `) && req.Header.Get("` + VhostHeader + `") in [` + strings.Join(q, ", ") + "]"
}

// Render returns the full jabali-appsec.yaml body. Deterministic:
// header(+inband) → on_match (ADR-0102) → pre_eval (geoblock, then the
// operator rule exclusions by name).
func Render(o Opts) string {
	mode := o.Mode
	if mode == "" {
		mode = "off"
	}
	csv := strings.Join(o.Countries, ",")

	var b strings.Builder
	b.WriteString("# Managed by jabali — M27 AppSec config.\n")
	b.WriteString("# DO NOT hand-edit. Set via the admin Security → CrowdSec tab OR\n")
	b.WriteString("# POST /api/v1/admin/security/crowdsec/appsec/geoblock.\n")
	b.WriteString("# jabali-mode: " + mode + "\n")
	b.WriteString("# jabali-countries: " + csv + "\n")
	// Round-trips the bot-detection mode so --reconcile preserves the
	// operator's choice (same mechanism as jabali-mode/jabali-countries).
	// This config is unchanged by the mode — bot-challenge composition lives
	// in RenderAcquis + RenderBotExempt — but the header is the state anchor.
	b.WriteString("# jabali-bot-detection: " + botDetectionMode(o) + "\n")
	// Scope round-trips alongside the mode so --reconcile / the agent readback
	// preserve "selected" across re-renders (a reset to "all" would challenge
	// every site on the box at once).
	b.WriteString("# jabali-bot-detection-scope: " + botScope(o) + "\n")
	b.WriteString(ruleExclusionsHeaderLine(o.RuleExclusions))
	b.WriteString("name: " + JabaliAppsecConfigName + "\n")
	b.WriteString("default_remediation: ban\n")

	// GH #1044: the CrowdSec AppSec engine drops any request whose body
	// exceeds its max (default 10 MB) BEFORE rule evaluation — earlier than
	// the /api/v1/ on_match allowlist below can cancel it, so a large chunked
	// DB restore (or admin File-Manager upload) POST to the panel API returns
	// an opaque "403 CrowdSec Access Forbidden". The 10 MB default surfaced
	// once the DB-restore chunk size was bumped to 80 MB (#1394); it also bit
	// every other big-body panel route. Switch the oversize behaviour from
	// "drop" to "partial": the first MaxBodyBytes are still inspected (WAF
	// attacks live in the first bytes, and the inspection cost stays bounded —
	// see MaxBodyBytes), but an oversized body is then PASSED instead
	// of blocked. This is engine-wide (the AppSec listener is shared by every
	// vhost), which is the deliberate tradeoff: no vhost blocks purely on
	// body size, all vhosts keep full inspection of the first MaxBodyBytes. Set via
	// the on_load hook (the supported mechanism — max_body_size /
	// body_size_exceeded_action are not plain AppsecConfig fields).
	b.WriteString("on_load:\n")
	b.WriteString(" - apply:\n")
	b.WriteString("    - SetMaxBodySize(" + strconv.Itoa(MaxBodyBytes) + ")\n")
	b.WriteString("    - SetBodySizeExceededAction(\"partial\")\n")

	b.WriteString("inband_rules:\n")
	for _, r := range o.Inband {
		b.WriteString(" - " + r + "\n")
	}

	// ADR-0102 (amended 2026-05-19): the ENTIRE panel API (/api/v1/)
	// is Kratos-session-gated, same-origin SPA control plane — not
	// public web attack surface. The CRS generic ruleset false-
	// positives on legitimate REST: rule 911100 "Method not allowed
	// by policy" blocks every PATCH/PUT/DELETE (DNS records, etc.),
	// and body-inspection flags JSON/ULID payloads. Narrowing to
	// /api/v1/admin/ left the SPA's own mutations (e.g.
	// PATCH /api/v1/dns/records/:id) WAF-blocked with an opaque 403.
	// Exempt the whole prefix; public vhosts keep full AppSec.
	//
	// M6.6 follow-up (2026-06-01): the webmail vhosts (mail.<dom> /
	// autoconfig.<dom>) are served exclusively by Bulwark + Stalwart,
	// both of which auth-gate their own traffic. CRS rule 911100
	// blocks Bulwark's PUT /api/auth/session — the SPA's session
	// rehydration call AFTER /api/auth/impersonate sets cookies — so
	// every webmail SSO landed on a logged-out SPA (symptom: "SSO not
	// working" even though the JWT was accepted and impersonation
	// cookies were set). JMAP batch POSTs also trip body-inspector
	// false-positives. Allowlist these hostnames with EXPLICIT
	// equality, never a `startsWith` prefix — req.Host is a client-
	// controlled header and nginx falls back to default_server (which
	// serves phpMyAdmin) when no vhost matches.
	hosts := sanitizeWebmailHosts(o.WebmailHosts)
	if o.AdminAllowlist || len(hosts) > 0 {
		b.WriteString("on_match:\n")
	}
	if o.AdminAllowlist {
		// /api/v1/ — the Kratos-session-gated SPA control plane (above).
		// /phpmyadmin/ + /jabali-adminer/ — the SSO-gated DB admin tools
		// (GH #285). Their whole JOB is to run arbitrary SQL, so CRS SQLi /
		// RCE body rules (942xxx/932xxx) categorically false-positive on a
		// legit SQL import or query and CrowdSec bans the operator's own IP.
		// The SSO gate (signon) is the real boundary; behavioral log-based
		// scenarios + the firewall bouncer for already-banned IPs are
		// unaffected (this only skips AppSec body inspection). Path-prefix,
		// matching the /api/v1/ precedent — both are jabali-owned paths not
		// routed on tenant vhosts.
		//
		// /dav/ — WebDAV for FTP/SFTP subaccounts (GH #1146). Its non-standard
		// methods (PROPFIND/MKCOL/MOVE/COPY/PUT) and XML request bodies
		// categorically trip CRS method/protocol/body rules, so the WAF 403-bans
		// every WebDAV request (verified live). The real boundary is the
		// per-request auth_request authenticator (unix_chkpwd + jabali-webdav
		// group), exactly as the signon gate is for the DB tools; IP-reputation
		// banning still applies (this only skips AppSec body inspection).
		adminFilter := `(req.URL.Path startsWith "/api/v1/" || req.URL.Path startsWith "/phpmyadmin/" || req.URL.Path startsWith "/jabali-adminer/" || req.URL.Path startsWith "/dav/") && ` + noDotDotPath
		if geoCond := geoDropCond(mode, o.Countries); geoCond != "" {
			// These paths skip the WAF rules but not Block Country: the
			// geoblock is a pre_eval drop that this entry's allow would cancel.
			// Before the host clause: PanelHostFromConfig reads the line's tail.
			adminFilter += " && !(" + geoCond + ")"
		}
		if hf := panelHostFilter(o); hf != "" {
			// GH #706: only skip AppSec for these paths ON THE PANEL HOST, so a
			// tenant vhost serving the same paths is still WAF-inspected. req.Host
			// equality (never a prefix — it is a client-controlled header).
			adminFilter = "(" + adminFilter + ") && " + hf
		}
		b.WriteString(" - filter: " + adminFilter + "\n")
		b.WriteString("   apply:\n")
		b.WriteString("    - CancelEvent()\n")
		b.WriteString("    - CancelAlert()\n")
		b.WriteString("    - SetRemediation(\"allow\")\n")
	}
	if len(hosts) > 0 {
		wf := webmailFilter(hosts)
		if cond := geoDropCond(mode, o.Countries); cond != "" {
			// Webmail skips the WAF rules but not Block Country: the
			// geoblock is a pre_eval drop that this entry's allow would cancel.
			wf += " && !(" + cond + ")"
		}
		b.WriteString(" - filter: " + wf + "\n")
		b.WriteString("   apply:\n")
		b.WriteString("    - CancelEvent()\n")
		b.WriteString("    - CancelAlert()\n")
		b.WriteString("    - SetRemediation(\"allow\")\n")
	}

	// pre_eval: the geoblock (ADR-0060) first, then the operator rule
	// exclusions by name. Geoblock off = no geoblock entry.
	var geo string
	switch mode {
	case "allow":
		geo = ` - filter: IsInBand == true && ` + geoDropCond(mode, o.Countries) + `
   apply:
    - DropRequest("Forbidden Country (jabali allow-list)")
`
	case "deny":
		geo = ` - filter: IsInBand == true && ` + geoDropCond(mode, o.Countries) + `
   apply:
    - DropRequest("Forbidden Country (jabali deny-list)")
`
	}
	rules := RenderRuleExclusions(o.RuleExclusions, o.VhostNames)
	if geo != "" || rules != "" {
		b.WriteString("pre_eval:\n" + geo + rules)
	}
	return b.String()
}

// acmeChallengeFilter matches only a challenge-file request: the whole path, token characters only, no query
// string, GET or HEAD.
const acmeChallengeFilter = `req.URL.Path matches "^/[.]well-known/acme-challenge/[A-Za-z0-9_-]+$" && req.URL.RawQuery == "" && req.Method in ["GET", "HEAD"]`

// noDotDotPath is ANDed onto the path-prefix allowlists: they do not apply to a path with a ".." segment.
// Not "/.", which would also refuse /.ory/.
const noDotDotPath = `!(req.URL.Path contains "/../") && !(req.URL.Path endsWith "/..")`

// RenderBotExempt returns the crowdsecurity/jabali-bot-exempt appsec-config:
// the pre_eval ExemptFromChallenge twins of the jabali-appsec on_match
// allowlist. The upstream appsec-bot-challenge scoring config calls
// SendChallenge() in pre_eval on EVERY request, so anything that cannot
// solve a JS / proof-of-work challenge must be exempted here or it breaks:
//
//   - /.well-known/acme-challenge/ — Let's Encrypt HTTP-01 validators can't
//     run JS. Omitting this fails cert renewals SILENTLY; certs expire weeks
//     later. Exempt on EVERY host (every tenant domain renews).
//   - /api/v1/ + /.ory/ — the SPA control plane and the Kratos login/session
//     XHR. Challenging these breaks panel login and every authed API call.
//   - /phpmyadmin/, /jabali-adminer/, /dav/ — SSO/auth_request-gated tools and
//     WebDAV clients that are not browsers and can't solve a challenge.
//   - webmail vhosts — Bulwark/Stalwart JMAP is not browser traffic (M6.6:
//     challenging it re-breaks webmail SSO).
//
// The exempt config is composed into the acquis ONLY when bot detection is on
// (RenderAcquis), so it never loads on an engine that lacks ExemptFromChallenge.
// This is a SEPARATE config (not folded into jabali-appsec) so the jabali-appsec
// schema stays engine-version-agnostic — it must keep loading on fleet boxes
// still on CrowdSec 1.7.x.
func RenderBotExempt(o Opts) string {
	var b strings.Builder
	b.WriteString("# Managed by jabali — AppSec bot-detection challenge exemptions.\n")
	b.WriteString("# DO NOT hand-edit. Written by `jabali appsec render-config`.\n")
	b.WriteString("# Twins of the jabali-appsec on_match allowlist: SendChallenge runs in\n")
	b.WriteString("# pre_eval on every request, so clients that cannot solve a challenge\n")
	b.WriteString("# (ACME HTTP-01, panel API + login, DB tools, WebDAV, webmail JMAP) are\n")
	b.WriteString("# exempted here. Composed into the AppSec acquis only when bot detection\n")
	b.WriteString("# is on (RenderAcquis).\n")
	b.WriteString("name: " + JabaliBotExemptConfigName + "\n")
	b.WriteString("inband:\n")
	b.WriteString("  pre_eval:\n")

	// ACME HTTP-01 — ALWAYS exempt, on every host. Highest-severity miss if
	// omitted: silent cert-renewal failure.
	b.WriteString("    - filter: " + acmeChallengeFilter + "\n")
	b.WriteString("      apply:\n")
	b.WriteString(`        - ExemptFromChallenge("jabali-acme-http01")` + "\n")

	// Panel-owned paths — twins of the ADR-0102 on_match allowlist, scoped to
	// the panel host (when known) exactly like that allowlist, so a tenant
	// vhost serving the same paths is still challenge-eligible. req.Host is a
	// client-controlled header → equality, never a prefix.
	pathExpr := `(req.URL.Path startsWith "/api/v1/" || req.URL.Path startsWith "/.ory/" || req.URL.Path startsWith "/phpmyadmin/" || req.URL.Path startsWith "/jabali-adminer/" || req.URL.Path startsWith "/dav/") && ` + noDotDotPath
	if hf := panelHostFilter(o); hf != "" {
		pathExpr = "(" + pathExpr + ") && " + hf
	}
	b.WriteString("    - filter: " + pathExpr + "\n")
	b.WriteString("      apply:\n")
	b.WriteString(`        - ExemptFromChallenge("jabali-panel-paths")` + "\n")

	// Webmail vhosts — explicit host equality (same managed source + sanitiser
	// as the on_match webmail allowlist).
	hosts := sanitizeWebmailHosts(o.WebmailHosts)
	if len(hosts) > 0 {
		b.WriteString("    - filter: " + webmailFilter(hosts) + "\n")
		b.WriteString("      apply:\n")
		b.WriteString(`        - ExemptFromChallenge("jabali-webmail")` + "\n")
	}

	// Per-domain scoping (after the built-in exemptions above, which always win
	// so ACME / panel / webmail are never challenged in either scope).
	switch botScope(o) {
	case "selected":
		// Opt-in: challenge ONLY the listed hosts — exempt everything else.
		include := sanitizeWebmailHosts(o.BotIncludeHosts)
		if len(include) == 0 {
			// No domains selected ⇒ challenge nothing. Render it explicitly
			// (an unconditional exempt) rather than relying on `not in []`.
			b.WriteString("    - filter: true\n")
			b.WriteString("      apply:\n")
			b.WriteString(`        - ExemptFromChallenge("jabali-selected-none")` + "\n")
		} else {
			parts := make([]string, len(include))
			for i, h := range include {
				parts[i] = `"` + h + `"`
			}
			b.WriteString("    - filter: req.Host not in [" + strings.Join(parts, ", ") + "] || " +
				"req.Header.Get(\"" + VhostHeader + "\") not in [" + vhostList(vhostUnion(include, o.VhostNames)) + "]\n")
			b.WriteString("      apply:\n")
			b.WriteString(`        - ExemptFromChallenge("jabali-selected-exclude")` + "\n")
		}
	default: // "all"
		// Opt-out: challenge everything, exempt the listed hosts. Distinct label
		// so the "Exempt" metric separates operator domain opt-outs from the
		// built-in exemptions. Explicit host equality (req.Host is a
		// client-controlled header — never a prefix).
		optout := sanitizeWebmailHosts(o.BotExemptHosts)
		if len(optout) > 0 {
			parts := make([]string, len(optout))
			for i, h := range optout {
				parts[i] = `req.Host == "` + h + `"`
			}
			b.WriteString("    - filter: (" + strings.Join(parts, " || ") + ") && " + vhostExpr(vhostUnion(optout, o.VhostNames)) + "\n")
			b.WriteString("      apply:\n")
			b.WriteString(`        - ExemptFromChallenge("jabali-domain-optout")` + "\n")
		}
	}
	// Per-path opt-outs, in both scopes. An exemption only adds to the ones
	// above, so its place in the list does not matter.
	b.WriteString(renderBotPathExclusions(o.BotPathExclusions, o.VhostNames))
	if o.ChallengePage {
		b.WriteString("challenge:\n")
		b.WriteString("  template_path: " + ChallengePageRelPath + "\n")
	}
	return b.String()
}

// RenderAcquis returns the AppSec acquisition file body (the datasource that
// binds the AppSec engine to AppsecListenAddr). It is single-sourced here so
// install.sh and the agent can't drift (the same reason Render exists) — both
// write it via `jabali appsec render-config`.
//
// Off (default): the singular `appsec_config: crowdsecurity/jabali-appsec`,
// exactly the pre-1.8 shape. On: the CrowdSec 1.8 plural `appsec_configs:`
// list composing jabali-appsec + jabali-bot-exempt + the caller-discovered
// bot-challenge leaf configs. BotConfigs is sorted for deterministic,
// write-on-diff-stable output. If BotConfigs is empty the acquis stays in the
// singular form even when the mode is set — nothing to compose, so we never
// emit a plural list that references no bot config.
func RenderAcquis(o Opts) string {
	var b strings.Builder
	b.WriteString("# Managed by jabali — AppSec acquisition (crowdsec-nginx-bouncer dials\n")
	b.WriteString("# APPSEC_URL=http://" + AppsecListenAddr + "). Written by\n")
	b.WriteString("# `jabali appsec render-config`; do not hand-edit.\n")

	if botDetectionMode(o) != "off" && len(o.BotConfigs) > 0 {
		cfgs := append([]string(nil), o.BotConfigs...)
		sort.Strings(cfgs)
		b.WriteString("appsec_configs:\n")
		b.WriteString(" - " + JabaliAppsecConfigName + "\n")
		b.WriteString(" - " + JabaliBotExemptConfigName + "\n")
		for _, c := range cfgs {
			b.WriteString(" - " + c + "\n")
		}
	} else {
		b.WriteString("appsec_config: " + JabaliAppsecConfigName + "\n")
	}
	b.WriteString("labels:\n")
	b.WriteString("  type: appsec\n")
	b.WriteString("listen_addr: " + AppsecListenAddr + "\n")
	b.WriteString("routines: " + strconv.Itoa(AppsecRoutines()) + "\n")
	b.WriteString("source: appsec\n")
	return b.String()
}
