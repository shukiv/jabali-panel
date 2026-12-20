package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/domainops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// The fakes embed the repository interfaces so only the methods
// validateAliasHostname actually calls need bodies.

type aliasTestDomains struct {
	repository.DomainRepository
	names map[string]*models.Domain
}

func (f aliasTestDomains) FindByName(_ context.Context, n string) (*models.Domain, error) {
	if d, ok := f.names[strings.ToLower(n)]; ok {
		return d, nil
	}
	return nil, repository.ErrNotFound
}

func (f aliasTestDomains) FindStrictSubdomains(ctx context.Context, name string) ([]models.Domain, error) {
	return rdcDomains(f.names).FindStrictSubdomains(ctx, name)
}

type aliasTestAliases struct {
	repository.WebDomainAliasRepository
	taken map[string]bool
}

func (f aliasTestAliases) FindByHostname(_ context.Context, h string) (*models.WebDomainAlias, error) {
	if f.taken[strings.ToLower(h)] {
		return &models.WebDomainAlias{Hostname: strings.ToLower(h)}, nil
	}
	return nil, repository.ErrNotFound
}

type aliasTestSettings struct {
	repository.ServerSettingsRepository
	hostname     string
	mailHostname string // the applied custom mail hostname; "" = derived
	err          error
}

func (f aliasTestSettings) Get(context.Context) (*models.ServerSettings, error) {
	if f.err != nil {
		return nil, f.err
	}
	s := &models.ServerSettings{Hostname: f.hostname, PublicIPv4: "203.0.113.9"}
	if f.mailHostname != "" {
		mh := f.mailHostname
		s.MailHostname = &mh
	}
	return s, nil
}

// GH #1625: validateAliasHostname is the security boundary — it must reject an
// alias that would hijack another tenant's apex or helper vhost (a duplicate
// nginx server_name silently lets the first server block win), the panel's own
// FQDN, the domain's own primary/www, an already-claimed alias, and any value
// that isn't a clean FQDN (config-injection). Everything else is accepted.
func TestValidateAliasHostname(t *testing.T) {
	dom := &models.Domain{ID: "d1", Name: "example.com", UserID: "u1"}
	other := &models.Domain{ID: "d2", Name: "other.com", UserID: "u2"}
	h := &domainAliasHandler{cfg: DomainAliasHandlerConfig{
		Domains: aliasTestDomains{names: map[string]*models.Domain{
			"example.com": dom,
			"other.com":   other,
		}},
		Aliases:  aliasTestAliases{taken: map[string]bool{"taken.example.net": true}},
		Settings: aliasTestSettings{hostname: "panel.host.com", mailHostname: "mx.mailhost.net"},
	}}

	cases := []struct {
		name string
		in   string
		code string // "" == accepted
	}{
		{"foreign subdomain accepted", "shop.brandy.io", ""},
		{"own subdomain accepted", "blog.example.com", ""},
		{"uppercase normalized + accepted", "Shop.Brandy.IO", ""},
		{"own primary rejected", "example.com", "alias_is_primary"},
		{"own www rejected", "www.example.com", "alias_is_www"},
		{"another domain apex rejected", "other.com", "alias_taken_by_domain"},
		{"another domain mail helper rejected", "mail.other.com", "alias_conflicts_helper"},
		{"another domain www helper rejected", "www.other.com", "alias_conflicts_helper"},
		{"another domain mta-sts helper rejected", "mta-sts.other.com", "alias_conflicts_helper"},
		{"panel FQDN rejected", "panel.host.com", "alias_reserved_panel"},
		{"panel mail hostname rejected (JAB-390)", "MX.mailhost.net", "alias_reserved_panel"},
		// No panel-primary row here, so the helper check cannot catch it.
		{"derived panel mail hostname rejected (JAB-390)", "Mail.Panel.host.com", "alias_reserved_panel"},
		{"a name under the derived mail hostname accepted", "a.mail.panel.host.com", ""},
		{"a name under the panel mail hostname accepted", "a.mx.mailhost.net", ""},
		{"already-claimed alias rejected", "taken.example.net", "alias_exists"},
		{"semicolon injection rejected", "evil.net; return 301 http://x", "invalid_hostname"},
		{"space rejected", "a b.net", "invalid_hostname"},
		{"newline rejected", "a.net\nb.net", "invalid_hostname"},
		{"single label rejected", "localhost", "invalid_hostname"},
		{"empty rejected", "", "invalid_hostname"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host, status, code, _ := h.validateAliasHostname(context.Background(), dom, tc.in, false)
			if tc.code == "" {
				if status != 0 {
					t.Fatalf("expected accept, got status=%d code=%q", status, code)
				}
				if host != strings.ToLower(strings.TrimSpace(tc.in)) {
					t.Errorf("normalized host = %q, want %q", host, strings.ToLower(strings.TrimSpace(tc.in)))
				}
				return
			}
			if code != tc.code {
				t.Fatalf("code = %q (status %d), want %q", code, status, tc.code)
			}
			if status == 0 {
				t.Errorf("rejection must carry a non-zero HTTP status")
			}
		})
	}
}

func aliasSuffixDomains() aliasOwnershipDomains {
	dom := &models.Domain{ID: "d1", Name: "mine.test", UserID: "u1"}
	return aliasOwnershipDomains{byID: dom, aliasTestDomains: aliasTestDomains{names: map[string]*models.Domain{
		dom.Name:     dom,
		"other.test": {Name: "other.test", UserID: "u2"},
	}}}
}

func TestCheckAliasHostname_TenantSuffix(t *testing.T) {
	domains := aliasSuffixDomains()
	delegated := aliasSuffixDomains()
	delegated.names["other.test"].AllowSubdomainDelegation = true
	child := rdcDomains{"child.parent.test": {Name: "child.parent.test", UserID: "u2", AllowSubdomainDelegation: true}}
	down := &stubDomainRepo{subsErr: errors.New("lookup failed")}
	for _, tc := range []struct {
		name, host string
		domains    domainops.SuffixDomainFinder
		admin      bool
		wantStatus int
		wantCode   string
	}{
		{"another owner", "x.other.test", domains, false, http.StatusConflict, "alias_conflicts_tenant"},
		{"admin", "x.other.test", domains, true, 0, ""},
		{"delegated parent", "x.other.test", delegated, false, 0, ""},
		{"wraps another domain", "parent.test", child, false, http.StatusConflict, "alias_conflicts_tenant"},
		{"lookup error", "free.test", down, false, http.StatusInternalServerError, "alias_suffix_lookup"},
		{"same owner", "x.mine.test", domains, false, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := aliasHostnameDeps{Domains: tc.domains, Aliases: aliasTestAliases{}, ActorIsAdmin: tc.admin}
			host, status, code, _ := checkAliasHostname(context.Background(), deps, domains.byID, tc.host)
			wantHost := ""
			if tc.wantStatus == 0 {
				wantHost = tc.host
			}
			if host != wantHost || status != tc.wantStatus || code != tc.wantCode {
				t.Fatalf("got %q %d %q, want %q %d %q", host, status, code, wantHost, tc.wantStatus, tc.wantCode)
			}
		})
	}
}

// GH #1625: a web-disabled domain (DNS-only / mail-only) has no vhost, so an
// alias would never render into a server_name — the row would be inert yet
// squat a globally-unique hostname. validateAliasHostname must refuse it.
func TestValidateAliasHostname_WebDisabled(t *testing.T) {
	dom := &models.Domain{ID: "d1", Name: "example.com", UserID: "u1", WebDisabled: true}
	h := &domainAliasHandler{cfg: DomainAliasHandlerConfig{
		Domains: aliasTestDomains{names: map[string]*models.Domain{"example.com": dom}},
		Aliases: aliasTestAliases{},
	}}
	_, status, code, _ := h.validateAliasHostname(context.Background(), dom, "shop.brandy.io", false)
	if code != "domain_has_no_web" {
		t.Fatalf("code = %q (status %d), want domain_has_no_web", code, status)
	}
	if status != 400 {
		t.Errorf("status = %d, want 400", status)
	}
}

// JAB-390: an unreadable panel mail hostname refuses the alias rather than
// risk handing the panel's mail hostname to a tenant vhost.
func TestValidateAliasHostname_MailHostnameLookupFailsClosed(t *testing.T) {
	dom := &models.Domain{ID: "d1", Name: "example.com", UserID: "u1"}
	h := &domainAliasHandler{cfg: DomainAliasHandlerConfig{
		Domains:  aliasTestDomains{names: map[string]*models.Domain{"example.com": dom}},
		Aliases:  aliasTestAliases{},
		Settings: aliasTestSettings{err: errors.New("db down")},
	}}
	_, status, code, _ := h.validateAliasHostname(context.Background(), dom, "shop.brandy.io", false)
	if code != "db_mail_hostname_lookup" || status != 500 {
		t.Fatalf("code = %q status = %d, want db_mail_hostname_lookup 500", code, status)
	}
}

// GH #1625: aliasCollision is the REVERSE guard — domain-create/rename must
// reject a name whose apex OR any of its rendered server_names (www + the four
// mail helpers) is already claimed by another domain's alias. Without it, a
// domain created after a matching alias reopens the cross-tenant hijack hole
// (duplicate nginx server_name → first-loaded wins).
func TestAliasCollision(t *testing.T) {
	aliases := aliasTestAliases{taken: map[string]bool{
		"claimed.example.net":  true, // another domain's alias == this apex
		"www.wwwclaimed.com":   true, // == this domain's www server_name
		"mail.mailclaimed.com": true, // == this domain's mail helper server_name
	}}
	cases := []struct {
		name    string
		in      string
		wantHit string
		clash   bool
	}{
		{"apex collides", "claimed.example.net", "claimed.example.net", true},
		{"www helper collides", "wwwclaimed.com", "www.wwwclaimed.com", true},
		{"mail helper collides", "mailclaimed.com", "mail.mailclaimed.com", true},
		{"uppercase normalized then collides", "Claimed.Example.NET", "claimed.example.net", true},
		{"free name passes", "free.example.org", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hit, clash, err := AliasCollision(context.Background(), aliases, tc.in)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if clash != tc.clash {
				t.Fatalf("clash = %v, want %v (hit %q)", clash, tc.clash, hit)
			}
			if clash && hit != tc.wantHit {
				t.Errorf("hit = %q, want %q", hit, tc.wantHit)
			}
		})
	}
	// A nil repo means the feature is unwired — fail-open, never a collision.
	if _, clash, err := AliasCollision(context.Background(), nil, "claimed.example.net"); clash || err != nil {
		t.Fatalf("nil repo must not report a collision or error (clash=%v err=%v)", clash, err)
	}
	// An empty name is not a lookup.
	if _, clash, err := AliasCollision(context.Background(), aliases, ""); clash || err != nil {
		t.Fatalf("empty name must not report a collision or error (clash=%v err=%v)", clash, err)
	}
}

// aliasErrRepo fails every hostname lookup with a non-ErrNotFound error, standing
// in for a live DB failure (connection lost, timeout).
type aliasErrRepo struct {
	repository.WebDomainAliasRepository
}

func (aliasErrRepo) FindByHostname(context.Context, string) (*models.WebDomainAlias, error) {
	return nil, errors.New("db unavailable")
}

// SECURITY (JAB-279): a live lookup error must abort the caller (fail CLOSED),
// never collapse into "no collision" — swallowing it would let a create/rename
// claim a server_name the guard could not clear, reopening the cross-tenant
// hijack. Every adapter (HTTP create/rename, docker-app, CLI) relies on this.
func TestAliasCollision_FailsClosedOnLookupError(t *testing.T) {
	hit, clash, err := AliasCollision(context.Background(), aliasErrRepo{}, "whatever.example.com")
	if err == nil {
		t.Fatal("a live lookup error must surface as err != nil, not be swallowed")
	}
	if clash {
		t.Errorf("clash must be false on a lookup error (got hit %q)", hit)
	}
}
