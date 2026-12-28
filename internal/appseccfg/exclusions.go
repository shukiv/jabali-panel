package appseccfg

import (
	"cmp"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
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
//   - Exclusions use 9,597,xxx and their body guards use 9,596,xxx, clear
//     of the built-in 9,599,xxx range so the WAF-hole guard can distinguish
//     operator entries from shipped ones.

// OperatorExclusionIDBase is the first SecRule id used for operator-managed
// exclusions. Distinct from the built-in 9,599,xxx range on purpose.
const OperatorExclusionIDBase = 9597000

// OperatorRestRouteGuardIDBase uses a block disjoint from 9597000 (exclusions)
// and 9598000 (host modes).
const OperatorRestRouteGuardIDBase = 9596000

// maxOperatorExclusions caps how many scopes render. Each adds up to two rules
// evaluated on every request, and an unbounded list is a performance problem
// the operator cannot see. Exceeding it is reported, never silently truncated.
const maxOperatorExclusions = 900

// MaxOperatorExclusions is the render cap, for callers that refuse to store an
// entry that would not render.
const MaxOperatorExclusions = maxOperatorExclusions

// TraversalGuard is the traversal check in each path-scoped exclusion, up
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

	// Optional conditions, each AND-ed with the host and URI prefix. The zero
	// value means "not set". Like WPLoginOnly they are not JSON fields: on the
	// agent wire a row with a condition travels only in
	// OperatorApplyParams.ConditionedExclusions, which an older agent ignores,
	// so it drops the row instead of rendering it without its conditions.
	//
	// UserAgent must be the request's only User-Agent header and begin with
	// this text (UAMatch "prefix", the default) or equal it ("exact").
	UserAgent string `json:"-"`
	UAMatch   string `json:"-"`
	// ArgName and ArgPrefix go together: the query argument ArgName must be
	// sent once, in the query string only, with a value that begins with
	// ArgPrefix.
	ArgName   string `json:"-"`
	ArgPrefix string `json:"-"`
	// ExpiresAt is when the entry stops applying; nil means never. The rule
	// itself checks it (TIME_EPOCH), so an entry with one is a conditioned
	// entry too, with or without a user agent or argument. ActiveExclusions
	// drops the expired ones, which keeps the file tidy.
	ExpiresAt *time.Time `json:"-"`
}

// The values of Exclusion.UAMatch.
const (
	UAMatchPrefix = "prefix"
	UAMatchExact  = "exact"
)

// exclusionConditions are the optional conditions of one entry, trimmed, with
// an empty UAMatch read as "prefix" when a user agent is set and the expiry in
// whole seconds. Comparable, so it is part of the group key.
type exclusionConditions struct {
	userAgent, uaMatch, argName, argPrefix string
	// expires is ExpiresAt as Unix seconds; hasExpiry tells an unset one from
	// the epoch itself.
	hasExpiry bool
	expires   int64
}

func conditionsOf(e Exclusion) exclusionConditions {
	c := exclusionConditions{
		userAgent: strings.TrimSpace(e.UserAgent),
		uaMatch:   strings.TrimSpace(e.UAMatch),
		argName:   strings.TrimSpace(e.ArgName),
		argPrefix: strings.TrimSpace(e.ArgPrefix),
	}
	if c.userAgent != "" && c.uaMatch == "" {
		c.uaMatch = UAMatchPrefix
	}
	if e.ExpiresAt != nil {
		c.hasExpiry, c.expires = true, e.ExpiresAt.Unix()
	}
	return c
}

func (c exclusionConditions) any() bool { return c != exclusionConditions{} }

// onRequest reports whether c has a user agent or argument condition, or a
// part of one.
func (c exclusionConditions) onRequest() bool {
	return c.userAgent != "" || c.uaMatch != "" || c.argName != "" || c.argPrefix != ""
}

// HasCondition reports whether e carries an expiry, a user agent or argument
// condition, or a part of one (a UAMatch or ArgPrefix on its own still counts,
// so such a row is validated and refused rather than treated as a plain one).
func HasCondition(e Exclusion) bool { return conditionsOf(e).any() }

// ActiveExclusions returns the entries of list that have not expired at now:
// those without an ExpiresAt, or with one after now. The renderers take no
// clock, so a caller filters with this first.
func ActiveExclusions(list []Exclusion, now time.Time) []Exclusion {
	out := make([]Exclusion, 0, len(list))
	for _, e := range list {
		if e.ExpiresAt == nil || e.ExpiresAt.After(now) {
			out = append(out, e)
		}
	}
	return out
}

// NormalizeExclusion returns e as it should be stored: surrounding space
// trimmed from every field, the host lowercased, and a CRS rule id in plain
// decimal ("0942100" and "+942100" are rule 942100). The renderer lowercases
// the host anyway; storing it that way too lets a duplicate check compare
// stored rows as they are. The condition fields are trimmed too, and UAMatch
// becomes "prefix" when a user agent is set without one. An expiry becomes UTC
// in whole seconds, which is what the rule compares. Validate the result, not
// the input.
func NormalizeExclusion(e Exclusion) Exclusion {
	c := conditionsOf(e)
	var expires *time.Time
	if e.ExpiresAt != nil {
		t := e.ExpiresAt.UTC().Truncate(time.Second)
		expires = &t
	}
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
		UserAgent:   c.userAgent,
		UAMatch:     c.uaMatch,
		ArgName:     c.argName,
		ArgPrefix:   c.argPrefix,
		ExpiresAt:   expires,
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
	if _, rawQuery, ok := strings.Cut(uri, "?"); ok {
		query, err := url.QueryUnescape(rawQuery)
		if err != nil {
			return fmt.Errorf("uri-prefix %q has an invalid query string escape: %w", uri, err)
		}
		if restRouteQueryRe.MatchString(query) {
			return fmt.Errorf("uri-prefix %q selects a rest_route in the query string; use --uri-prefix / with --arg rest_route --arg-prefix <route prefix>", uri)
		}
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
	return validateConditions(e, uri, id)
}

// Match a parameter name in the decoded query, including PHP's alternate spellings.
var restRouteQueryRe = regexp.MustCompile(`(?:^|&)\s*rest[_. \[]route`)

// argNameRe is what a condition's argument name may be: lowercase words joined
// by single underscores. The renderer builds a regex from it (argNameFold), so
// nothing else is let through.
var argNameRe = regexp.MustCompile(`^[a-z0-9]+(?:_[a-z0-9]+)*$`)

// The bounds of an expiry. They only catch a nonsense value (a zero time, a
// milliseconds count read as seconds); a time already past is valid here,
// because a stored row expires and must still validate.
var (
	minExpiresAt = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	maxExpiresAt = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
)

// validateConditions checks the expiry and the user agent and argument
// conditions of e. A row without any passes untouched. uri and id are e's trimmed URI prefix and rule
// id. Every value is interpolated into a SecRule, hence the same quoting rules
// as the URI prefix, plus "%{", which seclang expands as a macro.
func validateConditions(e Exclusion, uri, id string) error {
	c := conditionsOf(e)
	if !c.any() {
		return nil
	}
	if c.hasExpiry {
		if IsRuleName(id) {
			return fmt.Errorf("an expiry applies to CRS rule ids only")
		}
		if e.ExpiresAt.Before(minExpiresAt) || e.ExpiresAt.After(maxExpiresAt) {
			return fmt.Errorf("expiry %s is outside 2020-01-01 to 2100-01-01", e.ExpiresAt.UTC().Format(time.RFC3339))
		}
	}
	if !c.onRequest() {
		return nil
	}
	if IsRuleName(id) {
		return fmt.Errorf("user agent and argument conditions apply to CRS rule ids only")
	}
	if e.WPLoginOnly {
		return fmt.Errorf("wp-login-only cannot be combined with a user agent or argument condition")
	}
	if c.userAgent == "" && c.uaMatch != "" {
		return fmt.Errorf("ua-match %q is set without a user agent", c.uaMatch)
	}
	if c.userAgent != "" {
		if len(c.userAgent) < 3 || len(c.userAgent) > 128 {
			return fmt.Errorf("user agent must be 3 to 128 characters")
		}
		if !printableASCII(c.userAgent, true) || strings.ContainsAny(c.userAgent, "\"\\") || strings.Contains(c.userAgent, "%{") {
			return fmt.Errorf("user agent %q must be printable ASCII without a quote, a backslash or %%{", c.userAgent)
		}
		if c.uaMatch != UAMatchPrefix && c.uaMatch != UAMatchExact {
			return fmt.Errorf("ua-match %q must be prefix or exact", c.uaMatch)
		}
	}
	if (c.argName == "") != (c.argPrefix == "") {
		return fmt.Errorf("--arg and --arg-prefix go together: give both or neither")
	}
	if c.argName != "" {
		if len(c.argName) > 64 || !argNameRe.MatchString(c.argName) {
			return fmt.Errorf("argument name %q must be lowercase letters and digits, in words joined by single underscores, at most 64 characters", c.argName)
		}
		if len(c.argPrefix) > 256 {
			return fmt.Errorf("argument prefix too long (at most 256 characters)")
		}
		if !printableASCII(c.argPrefix, false) || strings.ContainsAny(c.argPrefix, "\"\\") || strings.Contains(c.argPrefix, "%{") {
			return fmt.Errorf("argument prefix %q must be printable ASCII without a space, a quote, a backslash or %%{", c.argPrefix)
		}
		if slices.Contains(strings.Split(c.argPrefix, "/"), "..") {
			return fmt.Errorf("argument prefix %q must not contain a \"..\" path segment", c.argPrefix)
		}
		if c.argName == "rest_route" && !strings.HasPrefix(c.argPrefix, "/") {
			return fmt.Errorf("argument prefix %q must start with / for rest_route", c.argPrefix)
		}
	}
	return conditionNarrowsEnough(uri, c)
}

// conditionNarrowsEnough is the one place that decides whether an entry's
// conditions narrow it enough for its URI prefix. A user agent is chosen by the
// client, so it never narrows on its own: on the whole site ("/") an argument
// condition is required as well. An expiry narrows nothing and asks nothing.
func conditionNarrowsEnough(uri string, c exclusionConditions) error {
	if uri == "/" && c.userAgent != "" && c.argName == "" {
		return fmt.Errorf("a user agent is chosen by the client; with uri-prefix / also give --arg and --arg-prefix")
	}
	return nil
}

// printableASCII reports whether s is all printable ASCII: 0x20-0x7E with
// space, 0x21-0x7E without.
func printableASCII(s string, space bool) bool {
	low := byte(0x21)
	if space {
		low = 0x20
	}
	for i := 0; i < len(s); i++ {
		if s[i] < low || s[i] > 0x7E {
			return false
		}
	}
	return true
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
	"# not matter (these are self-contained ctl:ruleRemoveById rules in phase 1).\n" +
	"# An exclusion with a query-argument condition is a phase-2 rule, because it\n" +
	"# reads the request body. That works because this file loads before the CRS\n" +
	"# rules: within a phase, rules run in load order.\n"

// RenderOperatorBeforeFile returns the full body of the standalone
// operator-managed before-plugin file, or "" when there are no operator
// exclusions by CRS rule id, no rest_route body guards for exclusions by rule
// name, AND no host modes — the caller removes the file in
// that case so a since-removed entry cannot linger live. A non-empty set always
// yields a file, even if every entry fails validation: those render as SKIPPED
// comments (see RenderExclusions / RenderHostModes), the breadcrumb an operator
// needs to see WHY a rule vanished rather than debug the wrong thing. Exclusions
// (GH #1655) and host modes (GH #1641) share this one file: both are
// self-contained phase-1 ctl:ruleRemoveById rules, so order between the two
// sections does not matter. The exception is an exclusion with an argument
// condition: it is a phase-2 rule, since it reads the request body. Its ctl
// still runs before the CRS phase-2 rules, because this file is loaded before
// them and rules of one phase run in load order. Exclusions that name an AppSec
// rule render into the jabali-appsec config (RenderRuleExclusions); only their
// rest_route body guards are here (RenderNamedRestRouteCompanions).
func RenderOperatorBeforeFile(list []Exclusion, modes []HostMode, vhostNames map[string][]string) string {
	exclusions := RenderExclusions(list, vhostNames)
	companions := RenderNamedRestRouteCompanions(list)
	if exclusions == "" && companions == "" && len(modes) == 0 {
		return ""
	}
	return operatorBeforeFileHeader + exclusions + companions + RenderHostModes(modes, vhostNames)
}

// RenderExclusions emits the operator-managed section of the before-plugin.
//
// Deterministic: sorted by (host, uri, rule) so an unchanged set renders
// byte-identically and the write-on-diff reconcile stays quiet. Invalid entries
// are skipped with a comment rather than dropped silently — a rule that vanished
// without explanation is how an operator ends up debugging the wrong thing.
// Entries that name an AppSec rule are left out: RenderRuleExclusions renders
// them, and reports their own SKIPPED lines.
//
// Conditioned entries (an expiry, a user agent and/or a query argument) render
// after the plain ones, in the same id range with the same counter and cap.
// Each set of identical conditions on one host and prefix is its own rule, so
// the plain rules are byte-for-byte what they were. An expiry is a TIME_EPOCH
// link right after the prefix link: past that second the chain stops and the
// CRS rule is on again, whether or not anything re-renders the file. After the
// traversal link come, for a WordPress-login entry, its two links as above, or:
//
//   - user agent: exactly one User-Agent header, then its prefix or exact text;
//   - argument: the links below, each closing one way to show the WAF a value
//     the application does not read.
//
// A rule with an argument runs in phase 2, since ARGS_POST needs the request
// body; any other runs in phase 1, so a user-agent entry on a path can still
// drop a phase-1 CRS rule (913100, 920xxx). The argument links:
//
//   - &ARGS_GET:name @eq 1: sent once in the query string, as PHP reads the
//     last of several and the WAF the first;
//   - &ARGS_POST:name @eq 0: no body copy, which $_REQUEST may prefer;
//   - &ARGS_NAMES:/regex/ @eq 1: no second name that PHP folds to this one. PHP
//     skips leading white space, reads a space, a dot or the first "[" as "_",
//     and ends a name at a NUL. The selector holds no literal space and no "|",
//     because seclang splits the variable list on both;
//   - ARGS_GET:name @beginsWith prefix;
//   - no ".." segment in the value, decoded once more for an application that
//     decodes it again.
func RenderExclusions(list []Exclusion, vhostNames map[string][]string) string {
	var plain, conditioned []Exclusion
	for _, e := range crsExclusions(list) {
		if HasCondition(e) {
			conditioned = append(conditioned, e)
		} else {
			plain = append(plain, e)
		}
	}
	sorted := append(sortedExclusions(plain), sortedConditioned(conditioned)...)
	if len(sorted) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("#\n# ---- operator-managed exclusions (JAB-227) ----\n")
	b.WriteString("# Added via `jabali appsec exclusion add`. Each entry is scoped to ONE host and\n")
	b.WriteString("# ONE URI prefix, because ctl:ruleRemoveById drops the rule for the whole\n")
	b.WriteString("# matched request. Chained so the host is checked first: a URI prefix alone\n")
	b.WriteString("# would apply the exclusion to every tenant that happens to use that path.\n")
	b.WriteString("# A traversal check refuses a URI with a \"..\" segment, which nginx would serve\n")
	b.WriteString("# outside the prefix (see TraversalGuard). A WordPress-login entry adds two\n")
	b.WriteString("# more links: only a POST carrying a wordpress_logged_in_ cookie. Entries with\n")
	b.WriteString("# the same host, prefix and login setting share one rule that drops all their ids.\n")
	b.WriteString("# Unless the entry checks rest_route itself, a prefix narrower than / drops\n")
	b.WriteString("# rules only when the query has no rest_route. A phase-2 rule denies a body\n")
	b.WriteString("# rest_route on that path because WordPress would serve the named route.\n")

	// Entries with the same scope share a single drop list and, where
	// needed, one companion rule for the body.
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
	conditionedIntro := false
	for i, g := range groups {
		if i >= maxOperatorExclusions {
			fmt.Fprintf(&b, "# !! %d further exclusion scope(s) NOT rendered — limit of %d reached.\n",
				len(groups)-i, maxOperatorExclusions)
			break
		}
		cond := g.scope.cond
		restRouteGuard := g.scope.uri != "/" && cond.argName != "rest_route"
		if cond.any() && !conditionedIntro {
			conditionedIntro = true
			b.WriteString(conditionedIntroText)
		}
		for _, n := range g.notes {
			fmt.Fprintf(&b, "# %s\n", n)
		}
		drops := "ctl:ruleRemoveById=" + strings.Join(g.rules, ",ctl:ruleRemoveById=")
		phase := 1
		if cond.argName != "" {
			phase = 2
		}
		fmt.Fprintf(&b, "SecRule REQUEST_HEADERS:Host \"@streq %s\" \"id:%d,phase:%d,pass,nolog,chain\"\n", g.scope.host, id, phase)
		// Then the server block that serves the request must be one that lists
		// the host: the Host header alone is client-chosen.
		fmt.Fprintf(&b, "    %s\n", vhostSeclangLink(vhostSet(g.scope.host, vhostNames), "t:none,chain"))
		fmt.Fprintf(&b, "    SecRule REQUEST_URI \"@beginsWith %s\" \"t:none,chain\"\n", g.scope.uri)
		if cond.hasExpiry {
			fmt.Fprintf(&b, "    SecRule TIME_EPOCH \"@lt %d\" \"chain\"\n", cond.expires)
		}
		links := conditionLinks(cond)
		if g.scope.wpLoginOnly {
			links = append(links, wpLoginLinks...)
		}
		if restRouteGuard {
			links = append(links, conditionLink{`SecRule &ARGS_GET:` + restRouteSelector + ` "@eq 0"`, ""})
		}
		if len(links) == 0 {
			fmt.Fprintf(&b, "    %s,%s\"\n", TraversalGuard, drops)
		} else {
			fmt.Fprintf(&b, "    %s,chain\"\n", TraversalGuard)
		}
		for j, l := range links {
			last := "chain"
			if j == len(links)-1 {
				last = drops
			}
			fmt.Fprintf(&b, "    %s \"%s%s\"\n", l.rule, l.actions, last)
		}
		if restRouteGuard {
			companionID := OperatorRestRouteGuardIDBase + (id - OperatorExclusionIDBase)
			fmt.Fprintf(&b, "SecRule REQUEST_HEADERS:Host \"@streq %s\" \"id:%d,%s\"\n", g.scope.host, companionID, restRouteDenyActions)
			fmt.Fprintf(&b, "    SecRule REQUEST_URI \"@beginsWith %s\" \"t:none,chain\"\n", g.scope.uri)
			fmt.Fprintf(&b, "    SecRule &ARGS_POST:%s \"@gt 0\" \"t:none\"\n", restRouteSelector)
		}
		id++
	}
	return b.String()
}

var restRouteSelector = argNameSelector("rest_route")

const restRouteDenyActions = "phase:2,deny,status:403,log,msg:'rest_route parameter in the body on an excluded path',chain"

// conditionedIntroText heads the conditioned rules. It prints only when there
// is one, so a file without them is unchanged.
const conditionedIntroText = "# ---- entries with an expiry, user agent or query argument condition ----\n" +
	"# As above. An entry with an expiry stops matching at that time (TIME_EPOCH, in\n" +
	"# Unix seconds). The request must also carry the entry's user agent (in its only\n" +
	"# User-Agent header) and/or its query argument. An argument entry is a phase-2\n" +
	"# rule, since it reads the request body; it still runs before the CRS phase-2\n" +
	"# rules, because this file loads before them. The argument must be in the query\n" +
	"# string once and not in the body, under no second spelling that PHP reads as\n" +
	"# the same name, and its value must begin with the prefix and hold no \"..\"\n" +
	"# segment: the value checked here is then the one the application reads.\n"

// conditionLink is one chain link of a conditioned rule: the SecRule up to its
// operator, and its actions before the closing "chain" or ctl list (empty, or
// ending in a comma).
type conditionLink struct{ rule, actions string }

// wpLoginLinks require a POST carrying a WordPress login cookie.
var wpLoginLinks = []conditionLink{
	{`SecRule REQUEST_METHOD "@streq POST"`, "t:none,"},
	{`SecRule REQUEST_COOKIES_NAMES "@rx ^wordpress_logged_in_"`, "t:none,"},
}

// conditionLinks returns the links that follow the traversal guard, in order.
// The form of each was checked on a live CrowdSec; RenderExclusions says what
// each is for. c must have passed validateConditions.
func conditionLinks(c exclusionConditions) []conditionLink {
	var links []conditionLink
	if c.userAgent != "" {
		op := "@beginsWith"
		if c.uaMatch == UAMatchExact {
			op = "@streq"
		}
		links = append(links,
			conditionLink{`SecRule &REQUEST_HEADERS:User-Agent "@eq 1"`, ""},
			conditionLink{`SecRule REQUEST_HEADERS:User-Agent "` + op + ` ` + c.userAgent + `"`, "t:none,"},
		)
	}
	if c.argName != "" {
		links = append(links,
			conditionLink{`SecRule &ARGS_GET:` + c.argName + ` "@eq 1"`, ""},
			conditionLink{`SecRule &ARGS_POST:` + c.argName + ` "@eq 0"`, ""},
			conditionLink{`SecRule &ARGS_NAMES:` + argNameSelector(c.argName) + ` "@eq 1"`, ""},
			conditionLink{`SecRule ARGS_GET:` + c.argName + ` "@beginsWith ` + c.argPrefix + `"`, "t:none,"},
			conditionLink{`SecRule ARGS_GET:` + c.argName + ` "!@rx (?:^|/)\.\.(?:/|$)"`, "t:none,t:urlDecodeUni,"},
		)
	}
	return links
}

// argNameSelector also counts leading whitespace, array keys and NUL suffixes.
func argNameSelector(name string) string {
	return `/^\s*` + argNameFold(name) + `(?:[\[\x00][\s\S]*)?$/`
}

// argNameFold returns the regex for every spelling PHP reads as name: it turns
// a space, a dot and the first "[" of a name into "_". \x20 stands for the
// space, as a literal one would split the seclang variable list.
func argNameFold(name string) string {
	return strings.ReplaceAll(name, "_", `[_.\x20\[]`)
}

// sortedConditioned returns a copy of list in a total order over what renders
// (host, URI prefix, conditions, login gate, rule id, note), so the conditioned rules and
// their ids do not depend on the order the rows came in.
func sortedConditioned(list []Exclusion) []Exclusion {
	sorted := slices.Clone(list)
	slices.SortStableFunc(sorted, func(a, b Exclusion) int {
		sa, sb := scopeOf(a), scopeOf(b)
		return cmp.Or(
			cmp.Compare(sa.host, sb.host),
			cmp.Compare(sa.uri, sb.uri),
			cmp.Compare(sa.cond.userAgent, sb.cond.userAgent),
			cmp.Compare(sa.cond.uaMatch, sb.cond.uaMatch),
			cmp.Compare(sa.cond.argName, sb.cond.argName),
			cmp.Compare(sa.cond.argPrefix, sb.cond.argPrefix),
			cmp.Compare(sa.cond.expires, sb.cond.expires),
			cmp.Compare(btoi(sa.cond.hasExpiry), btoi(sb.cond.hasExpiry)),
			cmp.Compare(btoi(sa.wpLoginOnly), btoi(sb.wpLoginOnly)),
			cmp.Compare(strings.TrimSpace(a.RuleID), strings.TrimSpace(b.RuleID)),
			cmp.Compare(strings.TrimSpace(a.Note), strings.TrimSpace(b.Note)),
		)
	})
	return sorted
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// exclusionScope is what one rendered rule matches: host, URI prefix, whether
// only a POST with a wordpress_logged_in_* cookie, and the expiry, user agent
// and argument conditions (zero for a plain entry).
type exclusionScope struct {
	host, uri   string
	wpLoginOnly bool
	cond        exclusionConditions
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
		cond:        conditionsOf(e),
	}
}

// FitsRenderCap reports whether every entry of list renders: at most
// MaxOperatorExclusions scopes of CRS rule-id exclusions (regardless of drop
// count or companion rules), and at most as many exclusions that name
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
