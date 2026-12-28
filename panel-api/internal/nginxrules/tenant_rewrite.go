package nginxrules

import (
	"net/url"
	"strings"
	"unicode"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// Plain-language reasons returned by TenantRewriteRefusal.
const (
	tenantRewriteInternalReason = "an internal rewrite may use $1–$9 only after the ?, in the query string; to pass part of the path to a front controller, use the front_controller rule type"
	tenantRewriteSharedReason   = "rewrite target must be a path on this site (starts with /, no \"..\", only $1–$9)"
)

// TenantRewriteRefusal returns "" when a tenant's rewrite rule target is
// allowed, otherwise a short reason. The target must be a plain path on the
// same site: it starts with "/", has no ".." segment (as written or
// percent-decoded), uses only $1-$9 as variables, and holds no whitespace or
// any of ; { } " ' \.
//
// $1-$9 are filled from the request at run time, and a request segment such as
// "a..b" is legal, so a capture in the PATH of an internal rewrite (flag "",
// last, break) could still build a ".." segment. Internal rewrites therefore
// take captures only after the first "?". A redirect (redirect, permanent)
// sends the browser back through nginx, which normalises the new request, so
// its captures may appear anywhere.
func TenantRewriteRefusal(rep, flag string) string {
	rep = strings.TrimSpace(rep)
	if !strings.HasPrefix(rep, "/") || strings.ContainsAny(rep, ";{}\"'\\") {
		return tenantRewriteSharedReason
	}
	for _, r := range rep {
		if unicode.IsSpace(r) {
			return tenantRewriteSharedReason
		}
	}
	for i := 0; i < len(rep); i++ {
		if rep[i] == '$' && (i+1 >= len(rep) || rep[i+1] < '1' || rep[i+1] > '9') {
			return tenantRewriteSharedReason
		}
	}
	path, _, _ := strings.Cut(rep, "?")
	if strings.Contains(path, "$") && flag != "redirect" && flag != "permanent" {
		return tenantRewriteInternalReason
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == ".." {
			return tenantRewriteSharedReason
		}
		dec, err := url.PathUnescape(seg)
		if err != nil {
			return tenantRewriteSharedReason
		}
		for _, d := range strings.Split(dec, "/") {
			if d == ".." {
				return tenantRewriteSharedReason
			}
		}
	}
	return ""
}

// WithoutUnsafeTenantRewrites returns a copy of d whose rewrite rules that fail
// TenantRewriteRefusal are dropped, plus the indexes (into d.NginxRules) of the
// dropped rules. Rows saved before the check existed keep rendering except for
// these. d itself is not changed; with nothing to drop d is returned as is.
func WithoutUnsafeTenantRewrites(d *models.Domain) (*models.Domain, []int) {
	var skipped []int
	for i, r := range d.NginxRules {
		if r.Type == "rewrite" && TenantRewriteRefusal(r.Replacement, r.Flag) != "" {
			skipped = append(skipped, i)
		}
	}
	if len(skipped) == 0 {
		return d, nil
	}
	cp := *d
	cp.NginxRules = make(models.NginxRules, 0, len(d.NginxRules)-len(skipped))
	next := 0
	for i, r := range d.NginxRules {
		if next < len(skipped) && skipped[next] == i {
			next++
			continue
		}
		cp.NginxRules = append(cp.NginxRules, r)
	}
	return &cp, skipped
}
