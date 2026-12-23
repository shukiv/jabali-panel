package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/config"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type automationSSLDomains struct {
	*mockDomainRepo
	writes int
}

func (r *automationSSLDomains) UpdateSSLMode(ctx context.Context, id, mode string) error {
	r.writes++
	if err := r.mockDomainRepo.UpdateSSLMode(ctx, id, mode); err != nil {
		return err
	}
	r.domains[id].SSLMode = mode
	return nil
}

type automationSSLCerts struct {
	repository.SSLCertificateRepository
	cert                     *models.SSLCertificate
	creates, updates, resets int
	retryAt                  time.Time
	readErr, writeErr        error
}

func (r *automationSSLCerts) FindByDomainID(context.Context, string) (*models.SSLCertificate, error) {
	if r.readErr != nil {
		return nil, r.readErr
	}
	if r.cert == nil {
		return nil, repository.ErrNotFound
	}
	// Match real repositories: updating storage does not mutate a loaded snapshot.
	copy := *r.cert
	return &copy, nil
}
func (r *automationSSLCerts) Create(_ context.Context, cert *models.SSLCertificate) error {
	r.creates++
	if r.writeErr != nil {
		return r.writeErr
	}
	copy := *cert
	r.cert = &copy
	return nil
}
func (r *automationSSLCerts) UpdateStatus(_ context.Context, _ string, status string, lastError *string) error {
	r.updates++
	if r.writeErr != nil {
		return r.writeErr
	}
	r.cert.Status, r.cert.LastError = status, lastError
	return nil
}
func (r *automationSSLCerts) ResetForRetry(_ context.Context, _ string, now time.Time) error {
	r.resets++
	r.retryAt = now
	if r.writeErr != nil {
		return r.writeErr
	}
	r.cert.Status, r.cert.LastError, r.cert.RetryCount, r.cert.NextRetryAt = models.SSLStatusPending, nil, 0, nil
	return nil
}

type automationSSLAliases struct {
	repository.WebDomainAliasRepository
	names []string
}

func (r automationSSLAliases) ListHostnamesByDomainID(context.Context, string) ([]string, error) {
	return r.names, nil
}

type automationSSLFixture struct {
	cfg       AutomationConfig
	domains   *automationSSLDomains
	certs     *automationSSLCerts
	scheduler *retryTestScheduler
	audit     *awAudit
}

const automationSSLPath = "/domains/d1/ssl"

func newAutomationSSLFixture() *automationSSLFixture {
	f := &automationSSLFixture{
		domains: &automationSSLDomains{mockDomainRepo: newMockDomainRepo()},
		certs:   &automationSSLCerts{}, scheduler: &retryTestScheduler{}, audit: &awAudit{},
	}
	f.domains.domains["d1"] = &models.Domain{ID: "d1", Name: "example.com", UserID: "owner", SSLMode: models.SSLModeLE, SkipAutoSAN: true, OwnershipState: models.OwnershipState{OwnershipStatus: models.OwnershipVerified}}
	f.cfg = AutomationConfig{SSL: &SSLHandlerConfig{Domains: f.domains, SSLCerts: f.certs,
		ServerSettings: &mockServerSettingsRepo{getResult: &models.ServerSettings{AdminEmail: "admin@example.com"}},
		Reconciler:     f.scheduler, Config: &config.Config{},
	}, Audits: f.audit}
	return f
}
func (f *automationSSLFixture) issued(days int) {
	expiry := time.Now().Add(time.Duration(days) * 24 * time.Hour)
	f.certs.cert = &models.SSLCertificate{ID: "c1", DomainID: "d1", Status: models.SSLStatusIssued, ExpiresAt: &expiry}
}
func (f *automationSSLFixture) request(method, suffix, signedBody string, tok *models.AutomationToken) *httptest.ResponseRecorder {
	r := abRouterWithBody(f.cfg, tok, signedBody)
	w := httptest.NewRecorder()
	// A malformed unsigned stream must never override the signed bytes.
	r.ServeHTTP(w, httptest.NewRequest(method, automationSSLPath+suffix, strings.NewReader(`{unsigned`)))
	return w
}
func (f *automationSSLFixture) noWrites(t *testing.T) {
	t.Helper()
	if f.domains.writes != 0 || f.certs.creates != 0 || f.certs.updates != 0 || f.certs.resets != 0 || len(f.scheduler.scheduled) != 0 {
		t.Fatalf("unexpected writes: mode=%d create=%d update=%d reset=%d schedules=%v", f.domains.writes, f.certs.creates, f.certs.updates, f.certs.resets, f.scheduler.scheduled)
	}
}
func (f *automationSSLFixture) auditResult(t *testing.T, suffix, result string) {
	t.Helper()
	if len(f.audit.rows) != 1 {
		t.Fatalf("want one audit row, got %+v", f.audit.rows)
	}
	row := f.audit.rows[0]
	if row.Action != "POST /automation/domains/:id/ssl"+suffix || row.TargetType != "ssl_certificate" || row.TargetID != "d1" || row.Result != result || row.ActorKind != models.AuditActorAutomation || !strings.Contains(string(row.Meta), "tokB") {
		t.Fatalf("wrong audit row: %+v", row)
	}
}
func sslAutomationResponse(t *testing.T, w *httptest.ResponseRecorder, code int, status string) map[string]any {
	t.Helper()
	body := dnsResponse(t, w, code, status)
	if code < 400 && body["ok"] != true {
		t.Fatalf("wrong envelope: %v", body)
	}
	return body
}

func TestAutomationSSLScopes(t *testing.T) {
	for _, tc := range []struct{ method, suffix, scope string }{
		{"GET", "", "read:domains"}, {"GET", "", "write:ssl"},
		{"POST", "/issue", "write:domains"}, {"POST", "/renew", "write:domains"},
	} {
		t.Run(tc.method+tc.suffix+tc.scope, func(t *testing.T) {
			f := newAutomationSSLFixture()
			f.issued(10)
			sslAutomationResponse(t, f.request(tc.method, tc.suffix, `{}`, billingTok(tc.scope)), 403, "")
			f.noWrites(t)
			if len(f.audit.rows) != 0 {
				t.Fatalf("denied request audited: %+v", f.audit.rows)
			}
		})
	}
}
func TestAutomationSSLWritesDisabled(t *testing.T) {
	for _, suffix := range []string{"/issue", "/renew"} {
		t.Run(suffix, func(t *testing.T) {
			f := newAutomationSSLFixture()
			f.issued(10)
			tok := billingTok("write:ssl")
			tok.WritesEnabled = false
			sslAutomationResponse(t, f.request("POST", suffix, `{}`, tok), 403, "")
			f.noWrites(t)
			if len(f.audit.rows) != 0 {
				t.Fatalf("denied request audited: %+v", f.audit.rows)
			}
		})
	}
}
func TestAutomationSSLUnknownDomain(t *testing.T) {
	for _, suffix := range []string{"", "/issue", "/renew"} {
		t.Run(suffix, func(t *testing.T) {
			f := newAutomationSSLFixture()
			delete(f.domains.domains, "d1")
			method := "POST"
			if suffix == "" {
				method = "GET"
			}
			body := sslAutomationResponse(t, f.request(method, suffix, `{}`, billingTok()), 404, "")
			if body["error"] != "not_found" || body["message"] != "domain not found" {
				t.Fatalf("wrong error: %v", body)
			}
			f.noWrites(t)
			if suffix != "" {
				f.auditResult(t, suffix, models.AuditResultError)
			}
		})
	}
}
func TestAutomationSSLPanelHostname(t *testing.T) {
	for _, suffix := range []string{"/issue", "/renew"} {
		t.Run(suffix, func(t *testing.T) {
			f := newAutomationSSLFixture()
			f.issued(10)
			f.domains.domains["d1"].IsPanelPrimary = true
			body := sslAutomationResponse(t, f.request("POST", suffix, `{}`, billingTok()), 409, "")
			if body["error"] != "conflict" || !strings.HasPrefix(body["message"].(string), "panel_hostname_certificate: ") {
				t.Fatalf("wrong error: %v", body)
			}
			f.noWrites(t)
			f.auditResult(t, suffix, models.AuditResultError)
		})
	}
}
func TestAutomationSSLOwnershipPending(t *testing.T) {
	for _, suffix := range []string{"/issue", "/renew"} {
		t.Run(suffix, func(t *testing.T) {
			f := newAutomationSSLFixture()
			f.issued(10)
			f.domains.domains["d1"].OwnershipStatus = models.OwnershipPending
			body := sslAutomationResponse(t, f.request("POST", suffix, `{}`, billingTok()), 409, "")
			if body["error"] != "conflict" || body["message"] != "domain ownership not proven yet: no CA certificate until it is verified" {
				t.Fatalf("wrong ownership refusal: %v", body)
			}
			f.noWrites(t)
			f.auditResult(t, suffix, models.AuditResultError)
		})
	}
}
func TestAutomationSSLIssue(t *testing.T) {
	for _, body := range []string{"", `{}`} {
		t.Run("body="+body, func(t *testing.T) {
			f := newAutomationSSLFixture()
			f.domains.domains["d1"].SSLMode = models.SSLModeSelf
			result := sslAutomationResponse(t, f.request("POST", "/issue", body, billingTok("write:ssl")), 202, "pending")
			if f.domains.writes != 1 || f.domains.domains["d1"].SSLMode != models.SSLModeLE || f.certs.creates != 1 || f.certs.cert.Status != models.SSLStatusPending || !reflect.DeepEqual(f.scheduler.scheduled, []string{"d1"}) || result["ssl"].(map[string]any)["status"] != "pending" {
				t.Fatalf("issue did not persist/schedule: cert=%+v response=%v", f.certs.cert, result)
			}
			f.auditResult(t, "/issue", models.AuditResultOK)
		})
	}
}
func TestAutomationSSLIssueAlreadyIssued(t *testing.T) {
	f := newAutomationSSLFixture()
	f.issued(60)
	sslAutomationResponse(t, f.request("POST", "/issue", `{}`, billingTok("write:*")), 200, "issued")
	f.noWrites(t)
	f.auditResult(t, "/issue", models.AuditResultOK)
}
func TestAutomationSSLIssueOperatorCertificate(t *testing.T) {
	for _, mode := range []string{models.SSLModeCustom, models.SSLModeShared} {
		t.Run(mode, func(t *testing.T) {
			f := newAutomationSSLFixture()
			f.domains.domains["d1"].SSLMode = mode
			f.cfg.SSL.ServerSettings = &mockServerSettingsRepo{getResult: &models.ServerSettings{}} // The no-op precedes the ACME admin email check.
			body := sslAutomationResponse(t, f.request("POST", "/issue", `{}`, billingTok()), 200, "operator_certificate")
			if body["ssl_mode"] != mode {
				t.Fatalf("wrong mode: %v", body)
			}
			f.noWrites(t)
			f.auditResult(t, "/issue", models.AuditResultOK)
		})
	}
}
func TestAutomationSSLIssueRetry(t *testing.T) {
	for _, status := range []string{models.SSLStatusFailed, models.SSLStatusPendingACMERetry} {
		for _, gui := range []bool{false, true} {
			t.Run(status+map[bool]string{true: "/GUI", false: "/automation"}[gui], func(t *testing.T) {
				f := newAutomationSSLFixture()
				f.certs.cert = &models.SSLCertificate{ID: "c1", DomainID: "d1", Status: status, RetryCount: 9}
				if gui {
					_, w := callParity(newSSLHandler(*f.cfg.SSL), "POST", "d1", (*sslHandler).enableSSL)
					if w.Code != 202 {
						t.Fatalf("GUI: %d %s", w.Code, w.Body.String())
					}
					if f.certs.updates != 1 || f.certs.resets != 0 {
						t.Fatalf("GUI retry semantics changed: %+v", f.certs)
					}
					if decodeBody(t, w)["ssl"].(map[string]any)["status"] != status {
						t.Fatal("GUI snapshot response changed")
					}
				} else {
					body := sslAutomationResponse(t, f.request("POST", "/issue", `{}`, billingTok()), 202, "pending")
					if f.certs.resets != 1 || f.certs.updates != 0 || f.certs.cert.RetryCount != 0 || body["ssl"].(map[string]any)["status"] != "pending" {
						t.Fatalf("retry did not reset: %+v response=%v", f.certs, body)
					}
					if f.certs.retryAt.Location() != time.UTC {
						t.Fatalf("retry timestamp must use UTC, got %s", f.certs.retryAt.Location())
					}
					f.auditResult(t, "/issue", models.AuditResultOK)
				}
				if !reflect.DeepEqual(f.scheduler.scheduled, []string{"d1"}) {
					t.Fatalf("wrong schedule: %v", f.scheduler.scheduled)
				}
			})
		}
	}
}
func TestAutomationSSLMissingAdminEmail(t *testing.T) {
	f := newAutomationSSLFixture()
	f.cfg.SSL.ServerSettings = &mockServerSettingsRepo{getResult: &models.ServerSettings{}}
	body := sslAutomationResponse(t, f.request("POST", "/issue", `{}`, billingTok()), 400, "")
	if body["error"] != "validation" || body["message"] != "missing_admin_email: server_settings.admin_email must be configured to enable SSL" {
		t.Fatalf("wrong mapping: %v", body)
	}
	f.noWrites(t)
	f.auditResult(t, "/issue", models.AuditResultError)
}
func TestAutomationSSLNoCertificate(t *testing.T) {
	for _, suffix := range []string{"", "/renew"} {
		t.Run(suffix, func(t *testing.T) {
			f := newAutomationSSLFixture()
			method, message := "GET", "no certificate yet"
			if suffix != "" {
				method, message = "POST", "no_certificate"
			}
			body := sslAutomationResponse(t, f.request(method, suffix, `{}`, billingTok()), 404, "")
			if body["error"] != "not_found" || body["message"] != message {
				t.Fatalf("wrong no-cert error: %v", body)
			}
			f.noWrites(t)
			if suffix != "" {
				f.auditResult(t, suffix, models.AuditResultError)
			}
		})
	}
}
func withSSLPublicLookup(t *testing.T, lookup func(context.Context, string) []string) {
	t.Helper()
	previous := sslLookupHostExternal
	sslLookupHostExternal = lookup
	t.Cleanup(func() { sslLookupHostExternal = previous })
}

func TestAutomationSSLRenew(t *testing.T) {
	for _, tc := range []struct {
		name              string
		days              int
		pending, resolves bool
		code              int
		status            string
	}{
		{"not_due", 60, false, false, 200, "not_due"},
		{"due", 10, false, false, 202, "renewing"},
		{"pending_SAN", 60, true, true, 202, "renewing"},
		{"pending_SAN_unresolved", 60, true, false, 200, "not_due"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAutomationSSLFixture()
			f.issued(tc.days)
			calls := make(chan string, 4)
			withSSLPublicLookup(t, func(ctx context.Context, host string) []string {
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 6*time.Second {
					t.Errorf("public lookup must have a six-second deadline: %v, present=%v", deadline, ok)
				}
				calls <- host
				// Only the alias resolves; the derived mail helpers remain absent
				// from public DNS, as with externally hosted DNS.
				if tc.resolves && host == "alias.example.com" {
					return []string{"203.0.113.10"}
				}
				return nil
			})
			desired := []string{"alias.example.com", "mail.example.com", "autoconfig.example.com", "autodiscover.example.com"}
			if tc.pending {
				f.pendingAlias(t)
				f.domains.domains["d1"].SkipAutoSAN = false
				f.domains.domains["d1"].EmailEnabled = true
			}
			body := sslAutomationResponse(t, f.request("POST", "/renew", `{}`, billingTok("write:ssl")), tc.code, tc.status)
			if tc.code == 200 {
				f.noWrites(t)
			} else if f.domains.writes != 0 || f.certs.updates != 1 || f.certs.resets != 0 || f.certs.cert.Status != models.SSLStatusRenewing || !reflect.DeepEqual(f.scheduler.scheduled, []string{"d1"}) || body["ssl"].(map[string]any)["status"] != "renewing" {
				t.Fatalf("wrong renewal writes: %+v response=%v", f.certs, body)
			}
			wantCalls := 0
			if tc.pending {
				wantCalls = len(desired)
			}
			if len(calls) != wantCalls {
				t.Fatalf("want %d public lookups, got %d", wantCalls, len(calls))
			}
			seen := make(map[string]bool)
			for len(calls) > 0 {
				seen[<-calls] = true
			}
			for _, host := range desired {
				if tc.pending && !seen[host] {
					t.Errorf("missing public lookup for %s", host)
				}
			}
			if tc.pending && !tc.resolves {
				// Status reporting remains policy-based, even when DNS filtering
				// prevents these names from bypassing the renewal rate-limit guard.
				ssl := body["ssl"].(map[string]any)
				wantPending := []any{"alias.example.com", "mail.example.com", "autoconfig.example.com", "autodiscover.example.com"}
				if !reflect.DeepEqual(ssl["pending_sans"], wantPending) {
					t.Fatalf("pending_sans changed: %v", ssl)
				}
				getBody := sslAutomationResponse(t, f.request("GET", "", "", billingTok("read:ssl")), 200, "")
				if !reflect.DeepEqual(getBody["ssl"].(map[string]any)["pending_sans"], wantPending) {
					t.Fatalf("GET pending_sans changed: %v", getBody)
				}
				if len(calls) != 0 {
					t.Fatal("GET status performed public lookups")
				}
			}
			f.auditResult(t, "/renew", models.AuditResultOK)
		})
	}
}

func (f *automationSSLFixture) pendingAlias(t *testing.T) {
	t.Helper()
	f.cfg.SSL.WebDomainAliases = automationSSLAliases{names: []string{"alias.example.com"}}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"example.com"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: *f.certs.cert.ExpiresAt}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "cert.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	f.certs.cert.CertPath = &path
}
func TestAutomationSSLGet(t *testing.T) {
	f := newAutomationSSLFixture()
	f.issued(60)
	f.pendingAlias(t)
	body := sslAutomationResponse(t, f.request("GET", "", "", billingTok("read:ssl")), 200, "")
	cert := body["ssl"].(map[string]any)
	if cert["status"] != "issued" || !reflect.DeepEqual(cert["pending_sans"], []any{"alias.example.com"}) {
		t.Fatalf("wrong SSL status: %v", body)
	}
	f.noWrites(t)
	if len(f.audit.rows) != 0 {
		t.Fatal("GET audited")
	}
}
func TestAutomationSSLFailures(t *testing.T) {
	for _, suffix := range []string{"/issue", "/renew"} {
		for _, failure := range []string{"read", "write", "body"} {
			t.Run(suffix+"/"+failure, func(t *testing.T) {
				f := newAutomationSSLFixture()
				f.issued(10)
				body, code := `{}`, 500
				switch failure {
				case "read":
					// Renew propagates lookup errors; issue preserves the GUI behavior and
					// creates a row after a failed read, so fail that persistence too.
					f.certs.readErr = errors.New("storage unavailable")
					f.certs.writeErr = errors.New("storage unavailable")
				case "write":
					f.certs.writeErr = errors.New("storage unavailable")
				case "body":
					body, code = `{`, 422
				}
				sslAutomationResponse(t, f.request("POST", suffix, body, billingTok()), code, "")
				if len(f.scheduler.scheduled) != 0 {
					t.Fatal("failed request scheduled")
				}
				f.auditResult(t, suffix, models.AuditResultError)
			})
		}
	}
}
func TestAutomationSSLAuditTargetCap(t *testing.T) {
	f := newAutomationSSLFixture()
	r := abRouterWithBody(f.cfg, billingTok(), `{}`)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/domains/"+strings.Repeat("é", 200)+"/ssl/issue", nil))
	if w.Code != 404 || len(f.audit.rows) != 1 {
		t.Fatalf("wrong refusal: %d %+v", w.Code, f.audit.rows)
	}
	id := f.audit.rows[0].TargetID
	if len(id) > 255 || !utf8.ValidString(id) || id != strings.Repeat("é", 127) {
		t.Fatalf("wrong audit target: %q", id)
	}
}
func TestAutomationSSLMountAndCapabilities(t *testing.T) {
	for _, wired := range []bool{false, true} {
		t.Run(map[bool]string{false: "nil", true: "wired"}[wired], func(t *testing.T) {
			f := newAutomationSSLFixture()
			if !wired {
				f.cfg.SSL = nil
			}
			r := abRouterWithBody(f.cfg, billingTok(), "")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("GET", "/capabilities", nil))
			var body struct {
				Actions []capability `json:"actions"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			want := 0
			if wired {
				want = 3
			}
			if len(body.Actions) != want {
				t.Fatalf("wrong capabilities: %+v", body.Actions)
			}
			for _, cap := range body.Actions {
				if cap.Async != (cap.Method == "POST") || !strings.Contains(cap.Path, "/ssl") || (cap.Method == "POST" && cap.Scope != "write:ssl") || (cap.Method == "GET" && cap.Scope != "read:ssl") {
					t.Fatalf("wrong capability: %+v", cap)
				}
			}
			if !wired {
				for _, suffix := range []string{"", "/issue", "/renew"} {
					method := "POST"
					if suffix == "" {
						method = "GET"
					}
					w := httptest.NewRecorder()
					r.ServeHTTP(w, httptest.NewRequest(method, automationSSLPath+suffix, nil))
					if w.Code != 404 {
						t.Fatalf("nil SSL mounted: %s %d", suffix, w.Code)
					}
				}
			}
		})
	}
}

// Exercise the actual limiter middleware before auditing, rather than a new
// router per request (which would reset the limiter on every call).
func TestAutomationSSLRateLimit(t *testing.T) {
	f := newAutomationSSLFixture()
	f.issued(60)
	r := abRouterWithBody(f.cfg, billingTok(), `{}`)
	limited := false
	for i := 0; i < 20; i++ {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", automationSSLPath+"/issue", nil))
		if w.Code == http.StatusTooManyRequests {
			limited = true
			if len(f.audit.rows) != i {
				t.Fatalf("limited request audited: %d rows after %d admitted", len(f.audit.rows), i)
			}
			break
		}
		if w.Code != 200 {
			t.Fatalf("unexpected status: %d %s", w.Code, w.Body.String())
		}
	}
	if !limited {
		t.Fatal("write limiter did not reject requests")
	}
	f.noWrites(t)
}

func TestAutomationSSLGUIRenewWithoutAutomationGuard(t *testing.T) {
	f := newAutomationSSLFixture()
	f.issued(60)
	f.pendingAlias(t)
	calls := make(chan string, 1)
	withSSLPublicLookup(t, func(_ context.Context, host string) []string { calls <- host; return nil })
	c, w := callParity(newSSLHandler(*f.cfg.SSL), "POST", "d1", (*sslHandler).renewSSL)
	if c.Writer.Status() != http.StatusAccepted || w.Body.Len() != 0 {
		t.Fatalf("GUI renew response changed: %d %s", c.Writer.Status(), w.Body.String())
	}
	if f.domains.writes != 0 || f.certs.updates != 1 || !reflect.DeepEqual(f.scheduler.scheduled, []string{"d1"}) {
		t.Fatalf("GUI renew must still schedule even when not due: writes=%d updates=%d schedules=%v", f.domains.writes, f.certs.updates, f.scheduler.scheduled)
	}
	if len(calls) != 0 {
		t.Fatal("GUI renew must not perform public DNS lookups")
	}
}

func TestAutomationSSLRenewUnissued(t *testing.T) {
	for _, status := range []string{models.SSLStatusPending, models.SSLStatusFailed} {
		t.Run(status, func(t *testing.T) {
			f := newAutomationSSLFixture()
			f.issued(60)
			f.certs.cert.Status = status
			sslAutomationResponse(t, f.request("POST", "/renew", "", billingTok("write:ssl")), http.StatusAccepted, "renewing")
			if f.certs.updates != 1 || !reflect.DeepEqual(f.scheduler.scheduled, []string{"d1"}) {
				t.Fatalf("unissued cert must not qualify for not_due: updates=%d schedules=%v", f.certs.updates, f.scheduler.scheduled)
			}
			f.auditResult(t, "/renew", models.AuditResultOK)
		})
	}
}

func TestAutomationSSLRenewPublicLookupsParallel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	started := make(chan string, 2)
	release := make(chan struct{})
	withSSLPublicLookup(t, func(ctx context.Context, host string) []string {
		started <- host
		select {
		case <-release:
			if host == "alias.example.com" {
				return []string{"203.0.113.10"}
			}
		case <-ctx.Done():
		}
		return nil
	})
	done := make(chan bool, 1)
	go func() { done <- hasPubliclyResolvableSAN(ctx, []string{"mail.example.com", "alias.example.com"}) }()
	for range 2 {
		select {
		case <-started:
		case <-ctx.Done():
			cancel()
			<-done
			t.Fatal("SAN lookups did not start concurrently")
		}
	}
	close(release)
	if !<-done {
		t.Fatal("one public SAN must allow early renewal")
	}
}

func TestAutomationSSLUnqualifiedAdminEmail(t *testing.T) {
	f := newAutomationSSLFixture()
	f.cfg.SSL.ServerSettings = &mockServerSettingsRepo{getResult: &models.ServerSettings{AdminEmail: "admin@host"}}
	body := sslAutomationResponse(t, f.request("POST", "/issue", `{}`, billingTok()), 400, "")
	msg, _ := body["message"].(string)
	if body["error"] != "validation" || !strings.HasPrefix(msg, "invalid_admin_email: ") || !strings.Contains(msg, "not a fully qualified address") {
		t.Fatalf("wrong mapping: %v", body)
	}
	f.noWrites(t)
}
