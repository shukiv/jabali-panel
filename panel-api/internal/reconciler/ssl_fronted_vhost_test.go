package reconciler

// JAB-237 — the vhost gates for CDN-fronted domains. The 2026-08-11 fleet
// outage: an le-mode domain parked on its self-signed bootstrap cert
// rendered :80-only, and Cloudflare Full (which dials origin :443) 520'd
// every zone. Pinned here:
//
//  1. Fronted + self-signed → serve_https TRUE, redirect_https FALSE
//     (the 520 fix: :443 exists; no origin 301, which loops CF Flexible).
//  2. Fronted + issued → same shape (the latent Flexible-loop guard).
//  3. Direct + self-signed bootstrap → both FALSE (GH #896 preserved).
//  4. Direct + issued → both TRUE (unchanged).
//  5. Inconclusive apex lookup keeps the last cached fronted value —
//     a resolver blip must not re-render fronted vhosts :80-only.
//  6. A dns-01-issued cert implies fronted without any lookup.
//  7. An empty answer, an unreachable resolver or an unknown own address
//     is not evidence: the cached value stays, and with nothing cached
//     :443 stays up. Only an answer pointing at this server ends it.
//  8. A failed certificate lookup defers the dispatch (no HTTP-only render).

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

const (
	frontedTestOwnIP    = "203.0.113.7"
	selfSignedCertPath  = "/etc/ssl/jabali-selfsigned/f.example/fullchain.pem"
	selfSignedKeyPath   = "/etc/ssl/jabali-selfsigned/f.example/privkey.pem"
	letsEncryptCertPath = "/etc/letsencrypt/live/f.example/fullchain.pem"
	letsEncryptKeyPath  = "/etc/letsencrypt/live/f.example/privkey.pem"
)

func frontedVhostFixture(t *testing.T, certPath, keyPath string, apexAddrs []string, queried bool) (*Reconciler, *fakeAgent, *models.Domain, *fakeSSLCertRepo) {
	t.Helper()
	uname := "u1"
	dr := newFakeDomainRepo()
	ur := &fakeUserRepo{users: map[string]*models.User{
		"u1": {ID: "u1", Email: "u1@example.com", Username: &uname},
	}}
	sc := newFakeSSLCertRepo()
	srv := &fakeServerSettingsRepo{settings: &models.ServerSettings{PublicIPv4: frontedTestOwnIP}}
	ag := &fakeAgent{}

	dom := &models.Domain{
		ID: "d1", Name: "f.example", UserID: "u1",
		DocRoot: "/home/u1/domains/f.example/public_html",
		SSLMode: models.SSLModeLE, IsEnabled: true,
	}
	dr.domains[dom.ID] = dom
	sc.byDomain[dom.ID] = &models.SSLCertificate{
		ID: "c1", DomainID: dom.ID, Status: models.SSLStatusSelfSigned,
		CertPath: &certPath, KeyPath: &keyPath,
	}

	r := New(dr, ur, ag, slog.Default(), Config{}).
		WithSSLCerts(sc).
		WithDNSRepos(nil, nil, srv)
	r.dnsPreflight = func(context.Context, string) ([]string, bool) {
		return apexAddrs, queried
	}
	return r, ag, dom, sc
}

func vhostHTTPSParams(t *testing.T, ag *fakeAgent) (redirect, serve bool) {
	t.Helper()
	call, ok := findAgentCall(ag, "domain.create")
	if !ok {
		t.Fatal("domain.create was not dispatched")
	}
	params := call.params.(map[string]any)
	redirect, rOK := params["redirect_https"].(bool)
	serve, sOK := params["serve_https"].(bool)
	if !rOK || !sOK {
		t.Fatalf("redirect_https/serve_https missing or untyped in params: %v / %v", params["redirect_https"], params["serve_https"])
	}
	return redirect, serve
}

func TestFrontedVhost_SelfSignedServes443NoRedirect(t *testing.T) {
	r, ag, dom, _ := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, cfEdgeAddrs, true)

	r.createDomainOnAgent(context.Background(), dom, true)

	redirect, serve := vhostHTTPSParams(t, ag)
	if !serve {
		t.Error("fronted + self-signed must SERVE :443 — CF Full dials origin :443 and 520s on a closed port (the 2026-08-11 outage)")
	}
	if redirect {
		t.Error("fronted domain must not origin-redirect :80 — CF Flexible fetches over :80 and a 301 loops it")
	}
}

func TestFrontedVhost_IssuedServes443NoRedirect(t *testing.T) {
	r, ag, dom, sc := frontedVhostFixture(t, letsEncryptCertPath, letsEncryptKeyPath, cfEdgeAddrs, true)
	sc.byDomain[dom.ID].Status = models.SSLStatusIssued

	r.createDomainOnAgent(context.Background(), dom, true)

	redirect, serve := vhostHTTPSParams(t, ag)
	if !serve || redirect {
		t.Errorf("fronted + issued: (redirect=%v, serve=%v), want (false, true) — the origin redirect loops CF Flexible the moment a real cert lands", redirect, serve)
	}
}

func TestDirectVhost_SelfSignedBootstrapStaysHTTPOnly(t *testing.T) {
	r, ag, dom, _ := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, []string{frontedTestOwnIP}, true)

	r.createDomainOnAgent(context.Background(), dom, true)

	redirect, serve := vhostHTTPSParams(t, ag)
	if redirect || serve {
		t.Errorf("direct + self-signed bootstrap: (redirect=%v, serve=%v), want (false, false) — GH #896's no-cert-warning window must survive JAB-237", redirect, serve)
	}
}

func TestDirectVhost_IssuedRedirectsAndServes(t *testing.T) {
	r, ag, dom, sc := frontedVhostFixture(t, letsEncryptCertPath, letsEncryptKeyPath, []string{frontedTestOwnIP}, true)
	sc.byDomain[dom.ID].Status = models.SSLStatusIssued

	r.createDomainOnAgent(context.Background(), dom, true)

	redirect, serve := vhostHTTPSParams(t, ag)
	if !redirect || !serve {
		t.Errorf("direct + issued: (redirect=%v, serve=%v), want (true, true)", redirect, serve)
	}
}

// JAB-271 defect #2: the reporter hypothesised the vhost "was never
// re-rendered after the cert went self-signed→LE". It is: createDomainOnAgent
// re-derives redirect_https/serve_https from the LIVE cert row on EVERY tick
// (the reconciler dispatches domain.create unconditionally each pass, SSL
// converging first, and the agent's writeVhost gate compares full rendered
// bytes). Drive one direct domain through the transition and assert the params
// flip on the second dispatch — a guard against a future reconciler-level
// dispatch hash that omits cert state (which WOULD strand the :80 shape).
func TestDirectVhost_SelfSignedToLETransitionReRenders(t *testing.T) {
	r, ag, dom, sc := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, []string{frontedTestOwnIP}, true)

	// Tick 1: still on the self-signed bootstrap placeholder.
	r.createDomainOnAgent(context.Background(), dom, true)
	if redirect, serve := vhostHTTPSParams(t, ag); redirect || serve {
		t.Fatalf("pre-transition: (redirect=%v, serve=%v), want (false, false)", redirect, serve)
	}

	// LE lands: the cert row's path moves to the letsencrypt live dir.
	leCert, leKey := letsEncryptCertPath, letsEncryptKeyPath
	sc.byDomain[dom.ID].Status = models.SSLStatusIssued
	sc.byDomain[dom.ID].CertPath = &leCert
	sc.byDomain[dom.ID].KeyPath = &leKey

	ag.mu.Lock()
	ag.calls = nil
	ag.mu.Unlock()

	// Tick 2: the very next dispatch must reflect the trusted cert.
	r.createDomainOnAgent(context.Background(), dom, true)
	if redirect, serve := vhostHTTPSParams(t, ag); !redirect || !serve {
		t.Fatalf("post-transition: (redirect=%v, serve=%v), want (true, true) — the :80 shape must update the tick a real cert lands", redirect, serve)
	}
}

func TestFrontedVhost_InconclusiveLookupKeepsCachedValue(t *testing.T) {
	r, ag, dom, _ := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, cfEdgeAddrs, true)

	// First render: definitive fronted answer, cached.
	r.createDomainOnAgent(context.Background(), dom, true)
	// Expire the entry, then blind the resolvers.
	r.frontedMu.Lock()
	e := r.frontedCache[dom.Name]
	e.expires = time.Now().Add(-time.Minute)
	r.frontedCache[dom.Name] = e
	r.frontedMu.Unlock()
	r.dnsPreflight = func(context.Context, string) ([]string, bool) { return nil, false }

	ag.mu.Lock()
	ag.calls = nil
	ag.mu.Unlock()
	r.createDomainOnAgent(context.Background(), dom, true)

	redirect, serve := vhostHTTPSParams(t, ag)
	if !serve || redirect {
		t.Errorf("resolver blip: (redirect=%v, serve=%v), want the cached fronted shape kept — flapping to :80-only re-creates the 520 outage", redirect, serve)
	}
}

func TestFrontedVhost_DNS01IssueMethodImpliesFronted(t *testing.T) {
	// Apex lookup says "direct" (stale DNS view), but the cert was issued
	// via DNS-01 — which only happens for fronted domains.
	r, ag, dom, sc := frontedVhostFixture(t, letsEncryptCertPath, letsEncryptKeyPath, []string{frontedTestOwnIP}, true)
	sc.byDomain[dom.ID].Status = models.SSLStatusIssued
	sc.byDomain[dom.ID].IssueMethod = issueMethodDNS01

	r.createDomainOnAgent(context.Background(), dom, true)

	redirect, serve := vhostHTTPSParams(t, ag)
	if !serve || redirect {
		t.Errorf("dns-01 lineage: (redirect=%v, serve=%v), want (false, true) without trusting the apex lookup", redirect, serve)
	}
}

// rerenderWithApexAnswer expires the cached fronted decision, swaps the public
// DNS answer and renders the vhost again, so the new answer is really asked.
func rerenderWithApexAnswer(t *testing.T, r *Reconciler, ag *fakeAgent, dom *models.Domain, addrs []string, queried bool) {
	t.Helper()
	r.frontedMu.Lock()
	if e, ok := r.frontedCache[dom.Name]; ok {
		e.expires = time.Now().Add(-time.Minute)
		r.frontedCache[dom.Name] = e
	}
	r.frontedMu.Unlock()
	r.dnsPreflight = func(context.Context, string) ([]string, bool) { return addrs, queried }
	ag.mu.Lock()
	ag.calls = nil
	ag.mu.Unlock()
	r.createDomainOnAgent(context.Background(), dom, true)
}

// An answer with no address (NXDOMAIN / NODATA) says nothing about where the
// name points: it must not replace a cached "fronted" with "not fronted".
func TestFrontedVhost_EmptyAnswerKeepsCachedValue(t *testing.T) {
	r, ag, dom, _ := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, cfEdgeAddrs, true)
	r.createDomainOnAgent(context.Background(), dom, true)

	rerenderWithApexAnswer(t, r, ag, dom, nil, true)

	redirect, serve := vhostHTTPSParams(t, ag)
	if !serve || redirect {
		t.Errorf("empty answer after fronted: (redirect=%v, serve=%v), want (false, true) — an empty answer is not proof the name points here", redirect, serve)
	}
}

func TestFrontedVhost_EmptyThenInconclusiveKeepsCachedValue(t *testing.T) {
	r, ag, dom, _ := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, cfEdgeAddrs, true)
	r.createDomainOnAgent(context.Background(), dom, true)

	rerenderWithApexAnswer(t, r, ag, dom, nil, true)
	rerenderWithApexAnswer(t, r, ag, dom, nil, false)

	redirect, serve := vhostHTTPSParams(t, ag)
	if !serve || redirect {
		t.Errorf("empty then inconclusive: (redirect=%v, serve=%v), want (false, true) — no later blip may extend a \"not fronted\" that was never proven", redirect, serve)
	}
}

// Process start with the resolvers unreachable: nothing is known, so :443
// stays up on the placeholder certificate.
func TestFrontedVhost_ColdCacheInconclusiveServes443(t *testing.T) {
	r, ag, dom, sc := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, nil, false)
	sc.byDomain[dom.ID].Status = models.SSLStatusPendingACMERetry

	r.createDomainOnAgent(context.Background(), dom, true)

	redirect, serve := vhostHTTPSParams(t, ag)
	if !serve || redirect {
		t.Errorf("cold cache + inconclusive: (redirect=%v, serve=%v), want (false, true)", redirect, serve)
	}
	if len(r.frontedCache) != 0 {
		t.Errorf("an inconclusive lookup must cache nothing, got %v", r.frontedCache)
	}
}

func TestFrontedVhost_OwnAddressUnknownServes443(t *testing.T) {
	r, ag, dom, _ := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, cfEdgeAddrs, true)
	r.serverSettings.(*fakeServerSettingsRepo).settings = &models.ServerSettings{}

	r.createDomainOnAgent(context.Background(), dom, true)

	redirect, serve := vhostHTTPSParams(t, ag)
	if !serve || redirect {
		t.Errorf("own address unknown: (redirect=%v, serve=%v), want (false, true)", redirect, serve)
	}
}

// A failed certificate lookup is not "no certificate": the domain is not
// dispatched HTTP-only; it goes out, with its certificate, on the next run.
func TestFrontedVhost_CertLookupErrorDefersDispatch(t *testing.T) {
	r, ag, dom, sc := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, cfEdgeAddrs, true)
	r.WithSSLCerts(errSSLCertRepo{sc})

	r.createDomainOnAgent(context.Background(), dom, true)
	if _, ok := findAgentCall(ag, "domain.create"); ok {
		t.Error("domain.create was dispatched although the certificate lookup failed — it renders the vhost HTTP-only")
	}

	r.WithSSLCerts(sc)
	ag.mu.Lock()
	ag.calls = nil
	ag.mu.Unlock()
	r.createDomainOnAgent(context.Background(), dom, true)
	call, ok := findAgentCall(ag, "domain.create")
	if !ok {
		t.Fatal("domain.create was not dispatched once the lookup worked again")
	}
	if got := call.params.(map[string]any)["ssl_cert_path"]; got != selfSignedCertPath {
		t.Errorf("ssl_cert_path = %v, want %s", got, selfSignedCertPath)
	}
}

// Only an answer that points at this server ends the fronted shape (GH #896
// then applies by design), and that change is logged once.
func TestFrontedVhost_DirectAnswerFlipsAndLogsOnce(t *testing.T) {
	r, ag, dom, _ := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, cfEdgeAddrs, true)
	var logs bytes.Buffer
	r.log = slog.New(slog.NewTextHandler(&logs, nil))
	r.createDomainOnAgent(context.Background(), dom, true)
	if n := strings.Count(logs.String(), "CDN-fronted check changed"); n != 0 {
		t.Errorf("a cold first decision must not log a change, got %d line(s)", n)
	}

	rerenderWithApexAnswer(t, r, ag, dom, []string{frontedTestOwnIP}, true)

	redirect, serve := vhostHTTPSParams(t, ag)
	if redirect || serve {
		t.Errorf("direct answer after fronted: (redirect=%v, serve=%v), want (false, false)", redirect, serve)
	}
	if n := strings.Count(logs.String(), "CDN-fronted check changed"); n != 1 {
		t.Errorf("want one \"CDN-fronted check changed\" line, got %d:\n%s", n, logs.String())
	}

	// Same answer again: no second line.
	rerenderWithApexAnswer(t, r, ag, dom, []string{frontedTestOwnIP}, true)
	if n := strings.Count(logs.String(), "CDN-fronted check changed"); n != 1 {
		t.Errorf("an unchanged answer must not log, got %d line(s)", n)
	}
}

// A name with no public address is asked once per TTL, not on every run, and
// the remembered "unknown" is never read as "not fronted".
func TestFrontedVhost_EmptyAnswerColdIsCachedAsUnknown(t *testing.T) {
	r, ag, dom, _ := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, nil, true)
	var logs bytes.Buffer
	r.log = slog.New(slog.NewTextHandler(&logs, nil))
	lookups := 0
	r.dnsPreflight = func(context.Context, string) ([]string, bool) {
		lookups++
		return nil, true
	}

	for i := 1; i <= 2; i++ {
		ag.mu.Lock()
		ag.calls = nil
		ag.mu.Unlock()
		r.createDomainOnAgent(context.Background(), dom, true)
		if redirect, serve := vhostHTTPSParams(t, ag); !serve || redirect {
			t.Errorf("render %d on a cold empty answer: (redirect=%v, serve=%v), want (false, true)", i, redirect, serve)
		}
	}
	if lookups != 1 {
		t.Errorf("public DNS was asked %d times in two renders, want 1", lookups)
	}

	rerenderWithApexAnswer(t, r, ag, dom, cfEdgeAddrs, true)
	if redirect, serve := vhostHTTPSParams(t, ag); !serve || redirect {
		t.Errorf("CDN answer after unknown: (redirect=%v, serve=%v), want (false, true)", redirect, serve)
	}
	if n := strings.Count(logs.String(), "CDN-fronted check changed"); n != 0 {
		t.Errorf("unknown -> known is not a change, got %d log line(s):\n%s", n, logs.String())
	}
}
