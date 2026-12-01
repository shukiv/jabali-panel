package appseccfg

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// exclusions.go — JAB-227. Operator-managed CRS false-positive exclusions,
// rendered into the same before-plugin as the built-in ones.
//
// The built-in exclusions cover false positives jabali ships with. This covers
// the ones only the operator can see: a customer's WhatsApp webhook whose
// message bodies read as RFI, a plugin's REST route that trips libinjection on
// ordinary content. Before this existed the only options were editing a file on
// the box by hand — and knowing that only ctl:ruleRemoveById has any effect,
// since the target-scoped forms are silent no-ops — or leaving the customer
// blocked.
//
// Two invariants make this safe enough to expose:
//
//   - Scope is MANDATORY. ruleRemoveById drops the rule for the entire matched
//     request, so an exclusion must name both a host and a URI prefix. There is
//     deliberately no "whole host" or "whole server" form.
//   - IDs live in 9,597,000-9,597,999, kept clear of the built-in 9,599,xxx
//     range, so the WAF-hole guard can tell operator entries from shipped ones
//     and hold them to their own rule.

// OperatorExclusionIDBase is the first SecRule id used for operator-managed
// exclusions. Distinct from the built-in 9,599,xxx range on purpose.
const OperatorExclusionIDBase = 9597000

// maxOperatorExclusions caps how many entries render. Each one is a SecRule
// evaluated on every request, and an unbounded list is a performance problem
// the operator cannot see. Exceeding it is reported, never silently truncated.
const maxOperatorExclusions = 900

// MaxOperatorExclusions is the render cap, for callers that refuse to store an
// entry that would not render.
const MaxOperatorExclusions = maxOperatorExclusions

// TraversalGuard is the chain link every path-scoped exclusion ends with, up
// to its actions: the caller appends `,chain"` or `,ctl:…"`. The bouncer sends
// the request URI as the client wrote it, and nginx decodes it and resolves
// ".." segments before it picks a location. So "/excluded/../other" and
// "/excluded/%2e%2e/other" both begin with "/excluded/" here, yet nginx serves
// "/other": without the guard, the exclusion would follow them there. The URI
// is decoded twice, once for nginx and once for a proxied app that decodes it
// again, and the exclusion is refused if a ".." segment is left. A segment
// ends at "/", "?", ";" (Java servlet path parameters), "#" (nginx ends the
// path at a raw "#" in the request line) or the end. A ".."
// inside a name ("report..final.pdf") is not a segment and still matches, so a
// WebDAV exclusion keeps working for such files.
const TraversalGuard = `SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni`

// Exclusion is one operator-managed rule exclusion.
type Exclusion struct {
	Host      string `json:"host"`
	URIPrefix string `json:"uri_prefix"`
	RuleID    string `json:"rule_id"`
	Note      string `json:"note"`
	// WPLoginOnly narrows the drop to POSTs that carry a cookie named
	// wordpress_logged_in_*, for editor saves that post HTML. Only the name is
	// checked, so anyone can send one (LoginGateWarning). Not a
	// JSON field: on the agent wire a gated row travels only in
	// OperatorApplyParams.LoginGatedExclusions, which an older agent ignores,
	// so it drops the row instead of rendering it without the gate.
	WPLoginOnly bool `json:"-"`
}

// NormalizeExclusion returns e as it should be stored: surrounding space
// trimmed from every field, the host lowercased, and a CRS rule id in plain
// decimal ("0942100" and "+942100" are rule 942100). The renderer lowercases
// the host anyway; storing it that way too lets a duplicate check compare
// stored rows as they are. Validate the result, not the input.
func NormalizeExclusion(e Exclusion) Exclusion {
	id := strings.TrimSpace(e.RuleID)
	if n, err := strconv.Atoi(id); err == nil && n > 0 {
		id = strconv.Itoa(n)
	}
	return Exclusion{
		Host:        strings.ToLower(strings.TrimSpace(e.Host)),
		URIPrefix:   strings.TrimSpace(e.URIPrefix),
		RuleID:      id,
		Note:        strings.TrimSpace(e.Note),
		WPLoginOnly: e.WPLoginOnly,
	}
}

// ValidateExclusion rejects anything that would break the seclang literal or
// widen the exclusion beyond its intended scope.
//
// The quoting checks are not cosmetic: these strings are interpolated into a
// SecRule, so a stray double-quote would end the directive early and could turn
// a scoped exclusion into something else entirely.
func ValidateExclusion(e Exclusion) error {
	host := strings.ToLower(strings.TrimSpace(e.Host))
	if host == "" {
		return fmt.Errorf("host is required — an unscoped exclusion would disable the rule server-wide")
	}
	if len(host) > 253 {
		return fmt.Errorf("host too long")
	}
	for _, r := range host {
		if !(r == '.' || r == '-' || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
			return fmt.Errorf("host %q has invalid characters (want [a-z0-9.-])", e.Host)
		}
	}

	uri := strings.TrimSpace(e.URIPrefix)
	if uri == "" {
		return fmt.Errorf("uri-prefix is required — an exclusion covering the whole host is a WAF hole")
	}
	if !strings.HasPrefix(uri, "/") {
		return fmt.Errorf("uri-prefix %q must start with /", uri)
	}
	if len(uri) > 512 {
		return fmt.Errorf("uri-prefix too long")
	}
	if strings.ContainsAny(uri, "\"\\") || hasLineBreakOrControl(uri) {
		return fmt.Errorf("uri-prefix %q contains a quote, backslash, line break or control character", uri)
	}

	id := strings.TrimSpace(e.RuleID)
	if IsRuleName(id) {
		if e.WPLoginOnly {
			return fmt.Errorf("the WordPress login gate applies to CRS rule ids only; an AppSec rule like %q is removed by name, with no request gate", id)
		}
		if err := validateRuleName(id); err != nil {
			return err
		}
	} else if err := validateCRSRuleID(id); err != nil {
		return err
	}

	if strings.ContainsAny(e.Note, "\"") || hasLineBreakOrControl(e.Note) {
		return fmt.Errorf("note contains a quote, line break or control character")
	}
	return nil
}

// loginGateUnsafeFamilies are the CRS attack families, by the first three
// digits of the rule id, that the WordPress login gate must not be trusted to
// cover.
var loginGateUnsafeFamilies = map[string]string{
	"932": "remote command execution",
	"933": "PHP injection",
	"934": "generic injection (Node.js, Perl, Ruby, SSRF)",
	"942": "SQL injection",
}

// LoginGateWarning says why a WordPress-login-only exclusion of e's rule is
// risky, or returns "" when it is not. The gate matches only the NAME of a
// cookie (wordpress_logged_in_*): the WAF cannot check that the login is real,
// so any client that sends such a cookie skips the rule too. That is a fair
// trade for an XSS rule on an editor save, but for command execution, PHP
// injection, generic injection or SQL injection it hands an attacker a way
// past the rule. A warning, not an error: the operator may still need it.
func LoginGateWarning(e Exclusion) string {
	if !e.WPLoginOnly {
		return ""
	}
	id := NormalizeExclusion(e).RuleID
	if len(id) != 6 {
		return ""
	}
	family, ok := loginGateUnsafeFamilies[id[:3]]
	if !ok {
		return ""
	}
	return fmt.Sprintf("rule %s is a %s rule. The WordPress login gate checks only that a cookie named "+
		"wordpress_logged_in_* is present, not that the login is real, so anyone can send one and skip this rule. "+
		"For this rule family, allowlist the editors' IP addresses instead (jabali crowdsec allowlists add)", id, family)
}

// hasLineBreakOrControl reports whether s holds a control character (which
// covers \n, \r and U+0085) or U+2028/U+2029. YAML ends a line at each of
// \n, \r, U+0085, U+2028 and U+2029, so any of them would end a comment or a
// scalar in jabali-appsec.yaml and load the rest as live config.
func hasLineBreakOrControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}) >= 0
}

// validateCRSRuleID accepts a CRS detection rule id: what a ctl:ruleRemoveById
// in the before-plugin can turn off.
func validateCRSRuleID(id string) error {
	n, err := strconv.Atoi(id)
	if err != nil || n <= 0 {
		return fmt.Errorf("rule-id %q must be a positive integer, or a rule name such as crowdsecurity/vpatch-CVE-2025-29927", id)
	}
	// Refuse to drop the anomaly-scoring machinery itself: removing 949110 or
	// 980170 disables blocking for the path wholesale, which is a path-allow
	// wearing a rule ID.
	switch n {
	case 949110, 949111, 980170:
		return fmt.Errorf("rule %d is the anomaly-score blocker — excluding it disables the WAF for that path, which is not what an exclusion is for", n)
	}
	if n >= 9500000 {
		return fmt.Errorf("rule %d is in the jabali/plugin reserved range, not a CRS detection rule", n)
	}
	return nil
}

// operatorBeforeFileHeader labels the standalone operator-managed before-plugin
// file (CRSPluginOperatorBeforePath). Split out of jabali-before.conf (GH #1655)
// so the agent's boot-time re-render of the built-in file — which has no
// database access — can no longer overwrite operator exclusions.
const operatorBeforeFileHeader = "# Managed by jabali — operator CRS \"before\" exclusions.\n" +
	"# DO NOT hand-edit. Written by `jabali appsec render-config` from the panel\n" +
	"# database (`jabali appsec exclusion add`/`rm`). Kept SEPARATE from\n" +
	"# jabali-before.conf so the agent's boot re-render of the built-in file cannot\n" +
	"# clobber these (GH #1655). Loaded before the CRS detection rules by the same\n" +
	"# crs-plugins/*/*-before.conf glob; order relative to jabali-before.conf does\n" +
	"# not matter (these are self-contained ctl:ruleRemoveById rules in phase 1).\n"

// RenderOperatorBeforeFile returns the full body of the standalone
// operator-managed before-plugin file, or "" when there are no operator
// exclusions by CRS rule id AND no host modes — the caller removes the file in
// that case so a since-removed entry cannot linger live. A non-empty set always
// yields a file, even if every entry fails validation: those render as SKIPPED
// comments (see RenderExclusions / RenderHostModes), the breadcrumb an operator
// needs to see WHY a rule vanished rather than debug the wrong thing. Exclusions
// (GH #1655) and host modes (GH #1641) share this one file: both are
// self-contained phase-1 ctl:ruleRemoveById rules, so order between the two
// sections does not matter. Exclusions that name an AppSec rule are not here:
// they render into the jabali-appsec config (RenderRuleExclusions).
func RenderOperatorBeforeFile(list []Exclusion, modes []HostMode) string {
	if len(crsExclusions(list)) == 0 && len(modes) == 0 {
		return ""
	}
	return operatorBeforeFileHeader + RenderExclusions(list) + RenderHostModes(modes)
}

// RenderExclusions emits the operator-managed section of the before-plugin.
//
// Deterministic: sorted by (host, uri, rule) so an unchanged set renders
// byte-identically and the write-on-diff reconcile stays quiet. Invalid entries
// are skipped with a comment rather than dropped silently — a rule that vanished
// without explanation is how an operator ends up debugging the wrong thing.
// Entries that name an AppSec rule are left out: RenderRuleExclusions renders
// them, and reports their own SKIPPED lines.
func RenderExclusions(list []Exclusion) string {
	sorted := sortedExclusions(crsExclusions(list))
	if len(sorted) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("#\n# ---- operator-managed exclusions (JAB-227) ----\n")
	b.WriteString("# Added via `jabali appsec exclusion add`. Each entry is scoped to ONE host and\n")
	b.WriteString("# ONE URI prefix, because ctl:ruleRemoveById drops the rule for the whole\n")
	b.WriteString("# matched request. Chained so the host is checked first: a URI prefix alone\n")
	b.WriteString("# would apply the exclusion to every tenant that happens to use that path.\n")
	b.WriteString("# The last link refuses a URI with a \"..\" segment, which nginx would serve\n")
	b.WriteString("# outside the prefix (see TraversalGuard). A WordPress-login entry adds two\n")
	b.WriteString("# more links: only a POST carrying a wordpress_logged_in_ cookie. Entries with\n")
	b.WriteString("# the same host, prefix and login setting share one rule that drops all their ids.\n")

	// Entries with the same scope (host, URI prefix, WordPress-login only)
	// render as ONE chained rule whose last link drops every rule id of that
	// scope: the same requests lose the same rules, but a site that needs a
	// hundred ids on one editor endpoint costs one rule per request, not a
	// hundred.
	var groups []*exclusionGroup
	byScope := map[exclusionScope]*exclusionGroup{}
	for _, e := range sorted {
		if err := ValidateExclusion(e); err != nil {
			// %q, never %s: an invalid entry is by definition untrusted, and a
			// raw newline in any field would end this comment and load the rest
			// as a live directive (GH #1650). The validator's own errors already
			// quote the values they name.
			fmt.Fprintf(&b, "# SKIPPED (%q %q rule %q): %v\n", e.Host, e.URIPrefix, e.RuleID, err)
			continue
		}
		s := scopeOf(e)
		g := byScope[s]
		if g == nil {
			g = &exclusionGroup{scope: s}
			byScope[s] = g
			groups = append(groups, g)
		}
		if id := strings.TrimSpace(e.RuleID); !slices.Contains(g.rules, id) {
			g.rules = append(g.rules, id)
		}
		if n := strings.TrimSpace(e.Note); n != "" && !slices.Contains(g.notes, n) {
			g.notes = append(g.notes, n)
		}
	}

	id := OperatorExclusionIDBase
	for i, g := range groups {
		if i >= maxOperatorExclusions {
			fmt.Fprintf(&b, "# !! %d further exclusion scope(s) NOT rendered — limit of %d reached.\n",
				len(groups)-i, maxOperatorExclusions)
			break
		}
		for _, n := range g.notes {
			fmt.Fprintf(&b, "# %s\n", n)
		}
		drops := "ctl:ruleRemoveById=" + strings.Join(g.rules, ",ctl:ruleRemoveById=")
		fmt.Fprintf(&b, "SecRule REQUEST_HEADERS:Host \"@streq %s\" \"id:%d,phase:1,pass,nolog,chain\"\n", g.scope.host, id)
		fmt.Fprintf(&b, "    SecRule REQUEST_URI \"@beginsWith %s\" \"t:none,chain\"\n", g.scope.uri)
		if g.scope.wpLoginOnly {
			fmt.Fprintf(&b, "    %s,chain\"\n", TraversalGuard)
			b.WriteString("    SecRule REQUEST_METHOD \"@streq POST\" \"t:none,chain\"\n")
			fmt.Fprintf(&b, "    SecRule REQUEST_COOKIES_NAMES \"@rx ^wordpress_logged_in_\" \"t:none,%s\"\n", drops)
		} else {
			fmt.Fprintf(&b, "    %s,%s\"\n", TraversalGuard, drops)
		}
		id++
	}
	return b.String()
}

// exclusionScope is what one rendered rule matches: host, URI prefix and
// whether only a POST with a wordpress_logged_in_* cookie.
type exclusionScope struct {
	host, uri   string
	wpLoginOnly bool
}

type exclusionGroup struct {
	scope exclusionScope
	rules []string
	notes []string
}

func scopeOf(e Exclusion) exclusionScope {
	return exclusionScope{
		host:        strings.ToLower(strings.TrimSpace(e.Host)),
		uri:         strings.TrimSpace(e.URIPrefix),
		wpLoginOnly: e.WPLoginOnly,
	}
}

// FitsRenderCap reports whether every entry of list renders: at most
// MaxOperatorExclusions scopes of CRS rule-id exclusions (each scope is one
// rule, however many ids it drops), and at most as many exclusions that name
// an AppSec rule (one rule each).
func FitsRenderCap(list []Exclusion) bool {
	return RenderOverflow(list) == 0
}

// RenderOverflow is how many rules of list would not render: CRS scopes past
// MaxOperatorExclusions plus AppSec rule-name exclusions past it. Callers that
// write the file report it, so a cut is never silent.
func RenderOverflow(list []Exclusion) int {
	scopes := map[exclusionScope]bool{}
	for _, e := range crsExclusions(list) {
		scopes[scopeOf(e)] = true
	}
	return max(0, len(scopes)-maxOperatorExclusions) + max(0, len(RuleNameExclusions(list))-maxOperatorExclusions)
}
