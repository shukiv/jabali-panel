package api

import (
	"net"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssrfguard"
)

// Input validation for a tenant's own backup destinations (GH #2907). Each
// function returns "" when the value is fine, else one of the error codes the
// API documents. They run at the API boundary only.

var (
	tbdNameRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,63}$`)
	tbdHostLabelRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	tbdUserRe      = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	tbdSFTPPathRe  = regexp.MustCompile(`^/?[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*/?$`)
	tbdKeyNameRe   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	tbdBucketRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	tbdPrefixRe    = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	tbdRegionRe    = regexp.MustCompile(`^[a-z0-9-]{0,32}$`)
	tbdAccessKeyRe = regexp.MustCompile(`^[!-~]{1,128}$`)
	tbdS3SecretRe  = regexp.MustCompile(`^[!-~]{1,256}$`)
)

const (
	tbdSFTPPort = 22
	tbdS3Port   = "443"
)

func tbdValidName(name string) string {
	if !tbdNameRe.MatchString(name) {
		return "invalid_name"
	}
	return ""
}

// tbdNoDotSegments reports whether no "/"-separated segment is "." or ".."
// or starts with "-" (it could be read as an option later).
func tbdNoDotSegments(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." || strings.HasPrefix(seg, "-") {
			return false
		}
	}
	return true
}

// tbdValidHost checks a destination host: an RFC 1123 hostname or an IP
// literal. It returns the canonical form (lower-case, one trailing dot
// removed) and "", or "" and invalid_host / blocked_host.
//
// An IP literal in a range the tenant's own sandbox must not reach (loopback,
// private, link-local, CGNAT, unspecified, multicast, reserved) is refused
// with the same set the notification senders use (ssrfguard.CheckIP). A name
// whose last label is all digits or 0x-hex ("127.1", "2130706433",
// "0x7f.0.0.1") is refused: libc resolvers read those as IPv4 shorthand that
// net.ParseIP does not see.
func tbdValidHost(host string) (string, string) {
	h := strings.ToLower(host)
	h = strings.TrimSuffix(h, ".")
	if h == "" || len(h) > 253 {
		return "", "invalid_host"
	}
	if ip := net.ParseIP(h); ip != nil {
		if ssrfguard.CheckIP(ip, false) != nil {
			return "", "blocked_host"
		}
		return h, ""
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return "", "blocked_host"
	}
	labels := strings.Split(h, ".")
	for _, l := range labels {
		if !tbdHostLabelRe.MatchString(l) {
			return "", "invalid_host"
		}
	}
	last := labels[len(labels)-1]
	if strings.HasPrefix(last, "0x") || strings.Trim(last, "0123456789") == "" {
		return "", "invalid_host"
	}
	return h, ""
}

// tbdSFTPPortValue returns the port to store: absent means 22, and only 22 is
// allowed (the tenant's firewall opens :22 and nothing else).
func tbdSFTPPortValue(port *int) (int, string) {
	if port == nil {
		return tbdSFTPPort, ""
	}
	if *port < 1 || *port > 65535 {
		return 0, "invalid_port"
	}
	if *port != tbdSFTPPort {
		return 0, "port_not_allowed"
	}
	return tbdSFTPPort, ""
}

func tbdValidSFTPUser(u string) string {
	if !tbdUserRe.MatchString(u) || u[0] == '-' {
		return "invalid_user"
	}
	return ""
}

func tbdValidSFTPPath(p string) string {
	if len(p) > 255 || !tbdSFTPPathRe.MatchString(p) || !tbdNoDotSegments(p) {
		return "invalid_path"
	}
	return ""
}

func tbdValidKeyName(n string) string {
	if !tbdKeyNameRe.MatchString(n) || n == "." || n == ".." || n[0] == '-' {
		return "invalid_key_name"
	}
	return ""
}

// tbdValidEndpoint checks an S3 endpoint: https only, a valid host, no port
// or :443, no userinfo, path, query or fragment. It returns the stored form
// (https://host[:443]) and "", or "" and a code.
func tbdValidEndpoint(raw string) (string, string) {
	if raw == "" || len(raw) > 255 {
		return "", "invalid_endpoint"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Host == "" ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" {
		return "", "invalid_endpoint"
	}
	host, code := tbdValidHost(u.Hostname())
	if code != "" {
		return "", code
	}
	if p := u.Port(); p != "" && p != tbdS3Port {
		return "", "port_not_allowed"
	}
	out := host
	if strings.Contains(host, ":") {
		out = "[" + host + "]"
	}
	if u.Port() != "" {
		out += ":" + u.Port()
	}
	return "https://" + out, ""
}

func tbdValidBucket(b string) string {
	if !tbdBucketRe.MatchString(b) || strings.Contains(b, "..") || net.ParseIP(b) != nil {
		return "invalid_bucket"
	}
	return ""
}

func tbdValidPrefix(p string) string {
	if p == "" {
		return ""
	}
	if len(p) > 200 || !tbdPrefixRe.MatchString(p) || !tbdNoDotSegments(p) {
		return "invalid_prefix"
	}
	return ""
}

func tbdValidRegion(r string) string {
	if !tbdRegionRe.MatchString(r) {
		return "invalid_region"
	}
	return ""
}

func tbdValidAccessKey(k string) string {
	if !tbdAccessKeyRe.MatchString(k) {
		return "invalid_access_key"
	}
	return ""
}

func tbdValidS3Secret(s string) string {
	if !tbdS3SecretRe.MatchString(s) {
		return "invalid_secret"
	}
	return ""
}

// tbdValidRepoPassword: 12 to 256 characters, no control characters. The
// 256 limit is in bytes so a sealed value always fits the column.
func tbdValidRepoPassword(p string) string {
	if !utf8.ValidString(p) || len(p) > 256 || utf8.RuneCountInString(p) < 12 {
		return "invalid_repo_password"
	}
	for _, r := range p {
		if unicode.IsControl(r) {
			return "invalid_repo_password"
		}
	}
	return ""
}
