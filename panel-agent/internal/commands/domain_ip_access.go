package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"regexp"
	"strings"
)

// ipAccessRule is one Rule Builder ip_access rule (GH #2997), sent by the panel
// as its own param. It is NOT nginx text: the agent renders a request-wide
// geo + map check from it (buildIPAccess), so the rule applies to every request
// under Path, PHP and static files alike, and never needs a `location`.
type ipAccessRule struct {
	Path string   `json:"path"`
	Mode string   `json:"mode"` // allow_list | deny_list
	IPs  []string `json:"ips"`
}

// ipAccessPathClass classifies a stored path for rendering and returns the
// path to match. The input side (the panel's API validator) is strict; this
// side must render what old rows hold without ever leaving a rule open. Old rows
// were written as `location <path>`, and nginx's single-token location form
// strips a leading modifier, so a stored "=/p" was an exact match, "^~/a" a
// prefix and "~re" a regex. Those keep applying:
//
//	refuse  a control character anywhere: buildIPAccess blocks everyone on "/".
//	prefix  "/p" or "^~/p": prefix match on the path (modifier removed). A
//	        space, quote or backslash is made inert by QuoteMeta and ipAccessQuote.
//	exact   "=/p": the path "/p" only, anchored with \z.
//	regex   "~re", "~*re", "~ re": the rule applies to the whole site ("/"), a
//	        superset of what the regex covered, so it fails closed.
//	skip    anything else ("= /p", "=p", "^~p", "admin", "@name"): the old
//	        `location` never matched a request, a URI always starts with "/".
func ipAccessPathClass(p string) (class, path string) {
	for _, c := range p {
		if c < 0x20 || c == 0x7f {
			return "refuse", ""
		}
	}
	switch {
	case strings.HasPrefix(p, "/"):
		return "prefix", p
	case strings.HasPrefix(p, "=/"):
		return "exact", p[1:]
	case strings.HasPrefix(p, "^~/"):
		return "prefix", p[2:]
	case strings.HasPrefix(p, "~"):
		return "regex", "/"
	}
	return "skip", ""
}

// ipAccessNetwork returns the canonical network ("10.0.0.1" -> "10.0.0.1/32")
// for a valid IP or CIDR, or "" when s is neither. Two spellings of one network
// would be a duplicate in the geo block.
func ipAccessNetwork(s string) string {
	if ip := net.ParseIP(s); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			return v4.String() + "/32"
		}
		return ip.String() + "/128"
	}
	if _, n, err := net.ParseCIDR(s); err == nil {
		return n.String()
	}
	return ""
}

// ipAccessHash names the nginx variables of one domain: the first 12 hex chars
// of sha256 of the lowercased name. Never derived from the name's characters:
// a.b-c.com and a.b.c.com would collide, and a duplicate geo variable fails
// nginx -t for the whole server.
func ipAccessHash(domain string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(domain)))
	return hex.EncodeToString(sum[:])[:12]
}

// ipAccessQuote is quoteNginxString: backslash doubled, quote escaped. nginx
// turns \\ back into \ inside a quoted string, so the regex arrives exact.
func ipAccessQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

// buildIPAccess renders the ip_access rules of one domain (GH #2997).
//
// preamble holds, per rule, a geo block (is this client blocked for the rule's
// list?) and a map block (is this request under the rule's path while blocked?).
// It sits in http scope, before the first `server {` of the vhost file.
//
// check is one `if ($var) { return 403; }` line per rule, for the top of every
// server block that serves content and the top of every location that serves
// the site's content. Rules AND together, and with the M36 ACL.
//
// The map key is "<geo>:<port>:<uri>". Every map is `volatile`: nginx caches a
// variable for the whole request, and an internal redirect (error_page,
// try_files fallback, rewrite) would keep the value from the old URI.
//
// Exemptions come before the path line because map regexes match in order:
// the ACME challenge path on port 80 only (the only server with a static ACME
// location; on any other port a blocked client reaching it could run a .php),
// and the three branded error pages (the only ones with exact `internal`
// locations). The error-page exemption is rendered only when errorPages is true,
// that is when the vhost renders those pages (no root override).
//
// Fail closed, never fail the render. A mode other than deny_list is
// allow_list. A legacy location modifier in a stored path is honoured ("=/p"
// exact, "^~/p" prefix); a regex path ("~re") applies the rule to the whole
// site. Any other path without a leading "/" is skipped and logged. A path with a
// control character becomes an allow_list with no addresses on "/": everyone is
// blocked on the whole site. A deny_list with an invalid address becomes an
// allow_list with no addresses on the same path: everyone is blocked there. The
// ACME and error-page exemptions still apply to both. An invalid address in an
// allow_list is dropped (the list gets narrower, never wider). Logs name the
// domain and rule index, never the path or an address. The panel API validator
// is strict, so these cases are rows it could not have created.
func buildIPAccess(domain string, rules []ipAccessRule, errorPages bool) (preamble, check, previewCheck string) {
	h := ipAccessHash(domain)
	var pre, chk, pchk strings.Builder
	n := 0
	for i, r := range rules {
		class, path := ipAccessPathClass(r.Path)
		switch class {
		case "refuse":
			log.Printf("domain.create %s: ip_access rule %d: control character in the path, blocking everyone on the site", domain, i)
			r = ipAccessRule{Path: "/", Mode: "allow_list"}
			path = "/"
		case "regex":
			log.Printf("domain.create %s: ip_access rule %d: regex path, applying the rule to the whole site", domain, i)
		case "skip":
			log.Printf("domain.create %s: skipping ip_access rule %d: path has no leading /", domain, i)
			continue
		}
		deny := r.Mode == "deny_list"
		var addrs strings.Builder
		seen := map[string]bool{}
		for _, raw := range r.IPs {
			cidr := ipAccessNetwork(raw)
			if cidr == "" {
				if deny {
					log.Printf("domain.create %s: ip_access rule %d: invalid address in a deny list, blocking everyone on the rule's path", domain, i)
					deny = false
					addrs.Reset()
					break
				}
				log.Printf("domain.create %s: dropping invalid ip_access address in rule %d", domain, i)
				continue
			}
			if seen[cidr] {
				continue
			}
			seen[cidr] = true
			hit := "0"
			if deny {
				hit = "1"
			}
			fmt.Fprintf(&addrs, "    %s %s;\n", cidr, hit)
		}
		n++
		def := "1" // allow_list: everyone blocked but the listed addresses
		if deny {
			def = "0"
		}
		geo := fmt.Sprintf("jabali_ipacc_%s_%d", h, n)
		blocked := geo + "_b"
		fmt.Fprintf(&pre, "geo $%s {\n    default %s;\n%s}\n", geo, def, addrs.String())
		fmt.Fprintf(&pre, "map \"$%s:$server_port:$uri\" $%s {\n    volatile;\n    default 0;\n", geo, blocked)
		exempt := []struct{ key, val string }{{`~^1:80:/\.well-known/acme-challenge/`, "0"}}
		if errorPages {
			// \z, not $: PCRE's $ also matches before a trailing newline.
			exempt = append(exempt, struct{ key, val string }{`~^1:\d+:/jabali-err-(?:403|404|500)\.html\z`, "0"})
		}
		key := `~^1:\d+:` + regexp.QuoteMeta(path)
		if class == "exact" {
			key += `\z`
		}
		exempt = append(exempt, struct{ key, val string }{key, "1"})
		for _, e := range exempt {
			fmt.Fprintf(&pre, "    %s %s;\n", ipAccessQuote(e.key), e.val)
		}
		pre.WriteString("}\n")
		fmt.Fprintf(&chk, "    if ($%s) { return 403; }\n", blocked)
		// The preview proxies to the site, so it checks the visitor itself: a
		// visitor that a rule blocks gets 403 on every preview URI. No ACME or
		// error-page exemption: the preview uses the shared wildcard cert.
		fmt.Fprintf(&pchk, "    if ($%s) { return 403; }\n", geo)
	}
	return pre.String(), chk.String(), pchk.String()
}

// ipAccessErrorPages reports whether the vhost renders the branded error pages:
// the same inputs writeVhost uses for RootOverridden.
func ipAccessErrorPages(p domainCreateParams) bool {
	return !directivesOverrideRoot(p.CustomDirectives, p.RuleDirectives)
}
