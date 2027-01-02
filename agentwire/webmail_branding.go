package agentwire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Webmail branding (GH #2502). panel-api's reconciler sends
// webmail.branding.apply the server-wide brand text, one
// WebmailBrandingDomain per domain whose branding applies, and the webmail
// address of every domain with webmail (mail_hosts); the agent writes
// them to webmail's environment. The agent refuses the whole call over one
// value it doesn't take, which would freeze every domain's branding, so
// panel-api leaves out an entry that fails Validate before sending. Both
// sides use the rules below, so they cannot drift apart.

const (
	// WebmailBrandingMaxDomains is the most entries one call may carry.
	WebmailBrandingMaxDomains = 10000
	// WebmailBrandingMaxText is the most characters of a name.
	WebmailBrandingMaxText = 128
	// WebmailBrandingMaxLink is the most bytes of a link.
	WebmailBrandingMaxLink = 512
	// WebmailBrandingMaxHost is the most bytes of a host.
	WebmailBrandingMaxHost = 253
)

var (
	// webmailBrandingHostRe is a domain's webmail address, mail.<domain>,
	// lower case.
	webmailBrandingHostRe = regexp.MustCompile(`^mail(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?){2,}$`)
	// webmailBrandingPictureRe is a picture panel-api stored, as the webmail
	// vhost serves it (webmailbranding.PictureURL).
	webmailBrandingPictureRe = regexp.MustCompile(`^/jabali-webmail-branding/[0-9A-HJKMNP-TV-Z]{26}/(logo-light|logo-dark|favicon)\.png\?v=[0-9a-f]{1,64}$`)
)

// WebmailBrandingDomain is one entry of webmail.branding.apply's domains.
// Empty fields keep the server-wide branding.
type WebmailBrandingDomain struct {
	Host         string `json:"host"`
	AppName      string `json:"app_name,omitempty"`
	CompanyName  string `json:"company_name,omitempty"`
	WebsiteURL   string `json:"website_url,omitempty"`
	PrivacyURL   string `json:"privacy_url,omitempty"`
	ImprintURL   string `json:"imprint_url,omitempty"`
	LogoLightURL string `json:"logo_light_url,omitempty"`
	LogoDarkURL  string `json:"logo_dark_url,omitempty"`
	FaviconURL   string `json:"favicon_url,omitempty"`
}

// Validate reports the first value of d the agent does not take.
func (d WebmailBrandingDomain) Validate() error {
	if !ValidWebmailHost(d.Host) {
		return fmt.Errorf("host: %q is not a webmail address", d.Host)
	}
	for _, f := range []struct{ name, v string }{{"app_name", d.AppName}, {"company_name", d.CompanyName}} {
		if !ValidWebmailBrandingText(f.v) {
			return fmt.Errorf("%s: not a valid name", f.name)
		}
	}
	for _, f := range []struct{ name, v string }{{"website_url", d.WebsiteURL}, {"privacy_url", d.PrivacyURL}, {"imprint_url", d.ImprintURL}} {
		if !validWebmailBrandingLink(f.v) {
			return fmt.Errorf("%s: not an http(s) address", f.name)
		}
	}
	for _, f := range []struct{ name, v string }{{"logo_light_url", d.LogoLightURL}, {"logo_dark_url", d.LogoDarkURL}, {"favicon_url", d.FaviconURL}} {
		if f.v != "" && !webmailBrandingPictureRe.MatchString(f.v) {
			return fmt.Errorf("%s: not a stored branding picture", f.name)
		}
	}
	return nil
}

// ValidWebmailHost: a domain's webmail address, mail.<domain> in lower case.
func ValidWebmailHost(host string) bool {
	return len(host) <= WebmailBrandingMaxHost && webmailBrandingHostRe.MatchString(host)
}

// ValidWebmailBrandingText: a name webmail shows, at most
// WebmailBrandingMaxText characters, no control characters.
func ValidWebmailBrandingText(s string) bool {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > WebmailBrandingMaxText {
		return false
	}
	return strings.IndexFunc(s, unicode.IsControl) < 0
}

// CleanWebmailBrandingText makes s a name ValidWebmailBrandingText takes:
// control characters become spaces and it is cut to WebmailBrandingMaxText
// characters.
func CleanWebmailBrandingText(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > WebmailBrandingMaxText {
		s = string(r[:WebmailBrandingMaxText])
	}
	return strings.TrimSpace(s)
}

// validWebmailBrandingLink: empty, or an http(s) URL with a host and no
// user info.
func validWebmailBrandingLink(s string) bool {
	if s == "" {
		return true
	}
	if len(s) > WebmailBrandingMaxLink || strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil
}

// WebmailBrandingEnvBudget is the most bytes the DOMAIN_BRANDING line of
// webmail's environment file may take. Linux refuses to start a program
// whose single environment string is over 128 KiB (MAX_ARG_STRLEN, 131072
// bytes), so the budget keeps clear of that. The agent refuses a longer
// line; panel-api leaves out whole accounts' entries until the rest fits.
const WebmailBrandingEnvBudget = 120 << 10

// bulwarkDomainBranding is one DOMAIN_BRANDING entry, in Bulwark's names. A
// field left out falls back to the server-wide value.
type bulwarkDomainBranding struct {
	Host                  string `json:"host"`
	LoginServerID         string `json:"loginServerId,omitempty"`
	AppName               string `json:"appName,omitempty"`
	LoginCompanyName      string `json:"loginCompanyName,omitempty"`
	LoginWebsiteURL       string `json:"loginWebsiteUrl,omitempty"`
	LoginPrivacyPolicyURL string `json:"loginPrivacyPolicyUrl,omitempty"`
	LoginImprintURL       string `json:"loginImprintUrl,omitempty"`
	LoginLogoLightURL     string `json:"loginLogoLightUrl,omitempty"`
	LoginLogoDarkURL      string `json:"loginLogoDarkUrl,omitempty"`
	AppLogoLightURL       string `json:"appLogoLightUrl,omitempty"`
	AppLogoDarkURL        string `json:"appLogoDarkUrl,omitempty"`
	FaviconURL            string `json:"faviconUrl,omitempty"`
}

// SystemdEnvQuote is a value for a systemd EnvironmentFile line: in double
// quotes, with the backslash, the double quote, $ and ` escaped. systemd
// reads what is inside double quotes as is apart from those escapes, so a
// JSON value (full of double quotes) or a name with an apostrophe arrives
// unchanged. Values never hold a newline (Validate refuses control
// characters, and JSON encodes them).
func SystemdEnvQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`").Replace(s) + `"`
}

const (
	// webmailLoginServerID is the id of this server's entry in Bulwark's
	// JMAP_SERVERS (install/bulwark/bulwark.env.tmpl).
	webmailLoginServerID = "jabali"
	// webmailAliasSuffix makes the host the webmail vhosts name to Bulwark's
	// /api/config: mail.<domain> with this after it. .invalid is reserved
	// (RFC 2606), so no such name exists.
	webmailAliasSuffix = ".jabali.invalid"
)

// WebmailBrandingEnvLine is the DOMAIN_BRANDING line of webmail's
// environment file for domains, without the newline. The agent writes it
// and panel-api measures with it (WebmailBrandingLineSize), so the two
// cannot disagree about its length.
//
// Bulwark's /api/config shows a host bound to a sign-in server
// (loginServerId) that server alone, and any other host the whole list. So
// every entry binds its host to this server, and a wildcard entry, there even
// with no branding at all, binds the alias every webmail vhost names to
// /api/config. A branded domain's alias gets an entry of its own, which wins
// over the wildcard and keeps its branding there.
func WebmailBrandingEnvLine(domains []WebmailBrandingDomain) (string, error) {
	entries := make([]bulwarkDomainBranding, 0, 2*len(domains)+1)
	entries = append(entries, bulwarkDomainBranding{Host: "*" + webmailAliasSuffix, LoginServerID: webmailLoginServerID})
	for _, d := range domains {
		// A domain under the alias suffix could take another domain's alias:
		// Bulwark keeps the first of two entries with one host. The wildcard
		// covers it.
		if strings.HasSuffix(d.Host, webmailAliasSuffix) {
			continue
		}
		e := bulwarkDomainBranding{
			Host:                  d.Host,
			LoginServerID:         webmailLoginServerID,
			AppName:               d.AppName,
			LoginCompanyName:      d.CompanyName,
			LoginWebsiteURL:       d.WebsiteURL,
			LoginPrivacyPolicyURL: d.PrivacyURL,
			LoginImprintURL:       d.ImprintURL,
			LoginLogoLightURL:     d.LogoLightURL,
			LoginLogoDarkURL:      d.LogoDarkURL,
			AppLogoLightURL:       d.LogoLightURL,
			AppLogoDarkURL:        d.LogoDarkURL,
			FaviconURL:            d.FaviconURL,
		}
		entries = append(entries, e)
		// Over the longest host name, the alias falls to the wildcard.
		if e.Host += webmailAliasSuffix; len(e.Host) <= WebmailBrandingMaxHost {
			entries = append(entries, e)
		}
	}
	var js bytes.Buffer
	enc := json.NewEncoder(&js)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(entries); err != nil {
		return "", fmt.Errorf("encode DOMAIN_BRANDING: %w", err)
	}
	return "DOMAIN_BRANDING=" + SystemdEnvQuote(strings.TrimSpace(js.String())), nil
}

// WebmailBrandingLineSize is the length in bytes of WebmailBrandingEnvLine
// for domains; it is -1 when the line cannot be rendered.
func WebmailBrandingLineSize(domains []WebmailBrandingDomain) int {
	line, err := WebmailBrandingEnvLine(domains)
	if err != nil {
		return -1
	}
	return len(line)
}
