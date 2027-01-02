package agentwire

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestWebmailBrandingDomainValidate(t *testing.T) {
	ok := WebmailBrandingDomain{
		Host:         "mail.customer-a.com",
		AppName:      `Bob's "Mail"`,
		WebsiteURL:   "https://customer-a.com/?a=1",
		LogoLightURL: "/jabali-webmail-branding/01HZZZZZZZZZZZZZZZZZZZZZZZ/logo-light.png?v=0123456789ab",
	}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid entry refused: %v", err)
	}
	for name, change := range map[string]func(d *WebmailBrandingDomain){
		"host not mail.":       func(d *WebmailBrandingDomain) { d.Host = "customer-a.com" },
		"host upper case":      func(d *WebmailBrandingDomain) { d.Host = "mail.Customer-A.com" },
		"host underscore":      func(d *WebmailBrandingDomain) { d.Host = "mail.old_import.com" },
		"host too long":        func(d *WebmailBrandingDomain) { d.Host = "mail" + strings.Repeat(".abcdefghij", 25) },
		"javascript link":      func(d *WebmailBrandingDomain) { d.PrivacyURL = "javascript:alert(1)" },
		"link with user info":  func(d *WebmailBrandingDomain) { d.ImprintURL = "https://user@evil.example/" },
		"picture elsewhere":    func(d *WebmailBrandingDomain) { d.FaviconURL = "https://evil.example/x.png" },
		"picture path escapes": func(d *WebmailBrandingDomain) { d.LogoDarkURL = "/jabali-webmail-branding/../../etc/passwd" },
		"newline in a name":    func(d *WebmailBrandingDomain) { d.AppName = "A\nAPP_NAME=x" },
		"name too long":        func(d *WebmailBrandingDomain) { d.CompanyName = strings.Repeat("x", WebmailBrandingMaxText+1) },
	} {
		d := ok
		change(&d)
		if err := d.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// What CleanWebmailBrandingText returns is always a name the agent takes.
func TestCleanWebmailBrandingText(t *testing.T) {
	for in, want := range map[string]string{
		"Acme Hosting":           "Acme Hosting",
		"Acme\nAPP_NAME=x":       "Acme APP_NAME=x",
		"  Acme\t ":              "Acme",
		strings.Repeat("א", 200): strings.Repeat("א", WebmailBrandingMaxText),
		"bad \xff utf8":          "bad  utf8",
	} {
		got := CleanWebmailBrandingText(in)
		if got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
		if !ValidWebmailBrandingText(got) {
			t.Errorf("Clean(%q) = %q, which the agent refuses", in, got)
		}
	}
}

// brandingEntries is the DOMAIN_BRANDING list rendered for ds, as Bulwark
// reads it.
func brandingEntries(t *testing.T, ds []WebmailBrandingDomain) []map[string]string {
	t.Helper()
	line, err := WebmailBrandingEnvLine(ds)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]string
	if err := json.Unmarshal([]byte(unquoteSystemd(t, strings.TrimPrefix(line, "DOMAIN_BRANDING="))), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func entriesFor(entries []map[string]string, host string) []map[string]string {
	var out []map[string]string
	for _, e := range entries {
		if e["host"] == host {
			out = append(out, e)
		}
	}
	return out
}

// The alias the webmail vhosts name to /api/config is always bound to this
// server, with or without branding, and every entry binds its host: an
// unbound host gets the whole server list.
func TestWebmailBrandingEnvLine_EveryHostIsBound(t *testing.T) {
	for name, ds := range map[string][]WebmailBrandingDomain{
		"no domains":  nil,
		"two domains": {{Host: "mail.a.com", AppName: "A"}, {Host: "mail.b.com", AppName: "B"}},
	} {
		entries := brandingEntries(t, ds)
		want := []map[string]string{{"host": "*.jabali.invalid", "loginServerId": "jabali"}}
		if got := entriesFor(entries, "*.jabali.invalid"); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: wildcard = %v, want %v", name, got, want)
		}
		for _, e := range entries {
			if e["loginServerId"] != "jabali" {
				t.Errorf("%s: entry %v is not bound to this server", name, e)
			}
		}
		for _, d := range ds {
			for _, host := range []string{d.Host, d.Host + ".jabali.invalid"} {
				if got := entriesFor(entries, host); len(got) != 1 || got[0]["appName"] != d.AppName {
					t.Errorf("%s: entries for %s = %v, want one with the domain's branding", name, host, got)
				}
			}
		}
	}
}

// An alias over the longest host name gets no entry of its own.
func TestWebmailBrandingEnvLine_TooLongAliasFallsToTheWildcard(t *testing.T) {
	label := strings.Repeat("a", 59)
	fits := "mail." + strings.Join([]string{label, label, label, strings.Repeat("b", 53)}, ".") // 238 + 15 = 253
	long := fits + "b"
	for host, want := range map[string]int{fits: 3, long: 2} {
		d := WebmailBrandingDomain{Host: host, AppName: "A"}
		if err := d.Validate(); err != nil {
			t.Fatal(err)
		}
		entries := brandingEntries(t, []WebmailBrandingDomain{d})
		if len(entries) != want || len(entriesFor(entries, host)) != 1 {
			t.Errorf("host of %d bytes: %d entries, want %d, the host's own among them", len(host), len(entries), want)
		}
	}
}

// A domain named like another domain's alias can't take it: Bulwark keeps
// the first of two entries with one host.
func TestWebmailBrandingEnvLine_DomainUnderTheAliasSuffixIsLeftOut(t *testing.T) {
	victim := WebmailBrandingDomain{Host: "mail.example.org", AppName: "Victim"}
	taker := WebmailBrandingDomain{Host: "mail.example.org.jabali.invalid", AppName: "Taker"}
	root := WebmailBrandingDomain{Host: "mail.jabali.invalid", AppName: "Taker"}
	for name, ds := range map[string][]WebmailBrandingDomain{
		"victim first": {victim, taker, root},
		"victim last":  {root, taker, victim},
	} {
		entries := brandingEntries(t, ds)
		if got := entriesFor(entries, "mail.example.org.jabali.invalid"); len(got) != 1 || got[0]["appName"] != "Victim" {
			t.Errorf("%s: alias entries = %v, want one with example.org's branding", name, got)
		}
		for _, e := range entries {
			if e["appName"] == "Taker" {
				t.Errorf("%s: a domain under the alias suffix has an entry: %v", name, e)
			}
		}
	}
}
