package api

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func domainAddConfig() (AutomationConfig, *dcDomains) {
	username := "buyer"
	users := newAbUsers(&models.User{ID: "u1", Email: "buyer@example.com", Username: &username})
	domains := newDCDomains()
	return billingCfgDom(users, domains), domains
}

func assertDomainAddAudit(t *testing.T, cfg AutomationConfig, target, result string) {
	t.Helper()
	rows := auditRows(cfg)
	if len(rows) != 1 {
		t.Fatalf("want exactly one audit row, got %d", len(rows))
	}
	a := rows[0]
	if a.Action != "POST /automation/users/:id/domains" || a.TargetType != "domain" || a.TargetID != target || a.Result != result || a.ActorKind != models.AuditActorAutomation {
		t.Fatalf("unexpected audit row: %+v", a)
	}
}

func TestAutomationDomainAdd_ScopeGate403(t *testing.T) {
	for _, scope := range []string{"read:*", "write:users"} {
		t.Run(scope, func(t *testing.T) {
			cfg, domains := domainAddConfig()
			tok := billingTok(scope)
			body := `{"name":"shop.example.com"}`
			w := abReq(abRouterWithBody(cfg, tok, body), http.MethodPost, "/users/u1/domains", body, tok)
			if w.Code != http.StatusForbidden || decodeBody(t, w)["error"] != "scope_denied" {
				t.Fatalf("want 403 scope_denied, got %d: %s", w.Code, w.Body.String())
			}
			if len(domains.created) != 0 {
				t.Fatalf("scope denied must create nothing: %+v", domains.created)
			}
		})
	}
}

func TestAutomationDomainAdd_WritesDisabled403(t *testing.T) {
	cfg, domains := domainAddConfig()
	tok := billingTok("write:domains")
	tok.WritesEnabled = false
	body := `{"name":"shop.example.com"}`
	w := abReq(abRouterWithBody(cfg, tok, body), http.MethodPost, "/users/u1/domains", body, tok)
	if w.Code != http.StatusForbidden || decodeBody(t, w)["error"] != "scope_denied" {
		t.Fatalf("want 403 scope_denied, got %d: %s", w.Code, w.Body.String())
	}
	if len(domains.created) != 0 {
		t.Fatalf("writes disabled must create nothing: %+v", domains.created)
	}
}

func TestAutomationDomainAdd_UnknownUser404(t *testing.T) {
	cfg, domains := domainAddConfig()
	tok := billingTok("write:domains")
	body := `{"name":"shop.example.com"}`
	w := abReq(abRouterWithBody(cfg, tok, body), http.MethodPost, "/users/missing/domains", body, tok)
	resp := decodeBody(t, w)
	if w.Code != http.StatusNotFound || resp["ok"] != false || resp["error"] != "not_found" || resp["message"] != "user not found" {
		t.Fatalf("want 404 not_found, got %d: %s", w.Code, w.Body.String())
	}
	if len(domains.created) != 0 {
		t.Fatalf("missing user must create nothing: %+v", domains.created)
	}
	assertDomainAddAudit(t, cfg, "shop.example.com", models.AuditResultError)
}

func TestAutomationDomainAdd_Invalid400(t *testing.T) {
	// Also use a missing user to prove validation runs BEFORE the user lookup.
	for _, userID := range []string{"u1", "missing"} {
		t.Run(userID, func(t *testing.T) {
			cfg, domains := domainAddConfig()
			tok := billingTok("write:domains")
			body := `{"name":"not a domain!!"}`
			w := abReq(abRouterWithBody(cfg, tok, body), http.MethodPost, "/users/"+userID+"/domains", body, tok)
			if w.Code != http.StatusBadRequest || decodeBody(t, w)["error"] != "validation" {
				t.Fatalf("want 400 validation, got %d: %s", w.Code, w.Body.String())
			}
			if len(domains.created) != 0 {
				t.Fatalf("invalid name must create nothing: %+v", domains.created)
			}
			assertDomainAddAudit(t, cfg, "not a domain!!", models.AuditResultError)
		})
	}
}

func TestAutomationDomainAdd_LongNameAuditTarget(t *testing.T) {
	cfg, domains := domainAddConfig()
	tok := billingTok("write:domains")
	name := strings.Repeat("a", 300)
	body := `{"name":"` + name + `"}`
	w := abReq(abRouterWithBody(cfg, tok, body), http.MethodPost, "/users/u1/domains", body, tok)
	if w.Code != http.StatusBadRequest || decodeBody(t, w)["error"] != "validation" {
		t.Fatalf("want 400 validation, got %d: %s", w.Code, w.Body.String())
	}
	if len(domains.created) != 0 {
		t.Fatalf("invalid name must create nothing: %+v", domains.created)
	}
	rows := auditRows(cfg)
	if len(rows) != 1 {
		t.Fatalf("want exactly one audit row, got %d", len(rows))
	}
	if len(rows[0].TargetID) > 255 {
		t.Fatalf("audit target exceeds 255 bytes: got %d", len(rows[0].TargetID))
	}
	assertDomainAddAudit(t, cfg, name[:255], models.AuditResultError)
}

func TestAutomationDomainAdd_TakenByOther409(t *testing.T) {
	cfg, domains := domainAddConfig()
	username := "other"
	other := &models.User{ID: "other-owner-id", Email: "other@example.com", Username: &username}
	cfg.Users.(*abUsers).rows[other.ID] = other
	domains.byName["shop.example.com"] = &models.Domain{ID: "d-other", UserID: other.ID, Name: "shop.example.com"}
	tok := billingTok("write:domains")
	body := `{"name":"shop.example.com"}`
	w := abReq(abRouterWithBody(cfg, tok, body), http.MethodPost, "/users/u1/domains", body, tok)
	resp := decodeBody(t, w)
	if w.Code != http.StatusConflict || resp["error"] != "conflict" || resp["message"] != "domain already exists" {
		t.Fatalf("want 409 conflict, got %d: %s", w.Code, w.Body.String())
	}
	for _, secret := range []string{other.ID, other.Email, "d-other"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("response leaked another owner's details: %s", w.Body.String())
		}
	}
	if len(domains.created) != 0 || domains.byName["shop.example.com"].UserID != other.ID {
		t.Fatal("taken domain must not be created or reassigned")
	}
	assertDomainAddAudit(t, cfg, "shop.example.com", models.AuditResultDenied)
}

func TestAutomationDomainAdd_Exists200(t *testing.T) {
	cfg, domains := domainAddConfig()
	domains.byName["shop.example.com"] = &models.Domain{ID: "d-existing", UserID: "u1", Name: "shop.example.com"}
	tok := billingTok("write:domains")
	body := `{"name":"shop.example.com"}`
	w := abReq(abRouterWithBody(cfg, tok, body), http.MethodPost, "/users/u1/domains", body, tok)
	resp := decodeBody(t, w)
	if w.Code != http.StatusOK || resp["ok"] != true || resp["status"] != "exists" || resp["domain_id"] != "d-existing" || resp["message"] != "domain shop.example.com already on this account" {
		t.Fatalf("want 200 exists with the same domain ID, got %d: %s", w.Code, w.Body.String())
	}
	if len(domains.created) != 0 {
		t.Fatalf("existing domain must not be created again: %+v", domains.created)
	}
	assertDomainAddAudit(t, cfg, "d-existing", models.AuditResultOK)
}

func TestAutomationDomainAdd_HappyPath(t *testing.T) {
	for _, name := range []string{"Example.com", "Shop.Example.com"} {
		t.Run(name, func(t *testing.T) {
			cfg, domains := domainAddConfig()
			tok := billingTok("write:domains")
			body := `{"name":"  ` + name + `  "}`
			// The stream differs deliberately: only the HMAC-covered bytes count.
			w := abReq(abRouterWithBody(cfg, tok, body), http.MethodPost, "/users/u1/domains", `{"name":"unsigned.example.org"}`, tok)
			resp := decodeBody(t, w)
			if w.Code != http.StatusCreated || resp["ok"] != true || resp["status"] != "created" || resp["message"] != "domain "+strings.ToLower(name)+" added" {
				t.Fatalf("want 201 created, got %d: %s", w.Code, w.Body.String())
			}
			if len(domains.created) != 1 {
				t.Fatalf("want exactly one domain created, got %+v", domains.created)
			}
			d := domains.created[0]
			if d.ID == "" || resp["domain_id"] != d.ID || d.UserID != "u1" || d.Name != strings.ToLower(name) {
				t.Fatalf("wrong created domain: %+v, response: %v", d, resp)
			}
			assertDomainAddAudit(t, cfg, d.ID, models.AuditResultOK)
		})
	}
}

func TestAutomationDomainAdd_SharedCreateErrors(t *testing.T) {
	for _, tc := range []struct {
		name, code, message string
		status              int
		setup               func(AutomationConfig, *dcDomains)
	}{
		{"suspended", "conflict", "user_suspended: user is suspended — unsuspend before adding domains", 409, func(cfg AutomationConfig, _ *dcDomains) {
			cfg.Users.(*abUsers).rows["u1"].Suspended = true
		}},
		{"admin", "validation", "admin_cannot_host: admin users are panel-only — create a regular user to host domains", 400, func(cfg AutomationConfig, _ *dcDomains) {
			cfg.Users.(*abUsers).rows["u1"].IsAdmin = true
		}},
		{"store", "internal", "internal", 500, func(_ AutomationConfig, domains *dcDomains) {
			domains.createErr = errors.New("store unavailable")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, domains := domainAddConfig()
			tc.setup(cfg, domains)
			tok := billingTok("write:domains")
			body := `{"name":"shop.example.com"}`
			w := abReq(abRouterWithBody(cfg, tok, body), http.MethodPost, "/users/u1/domains", body, tok)
			resp := decodeBody(t, w)
			if w.Code != tc.status || resp["ok"] != false || resp["error"] != tc.code || resp["message"] != tc.message || len(domains.created) != 0 {
				t.Fatalf("want %d %s %q without create, got %d: %s", tc.status, tc.code, tc.message, w.Code, w.Body.String())
			}
			assertDomainAddAudit(t, cfg, "shop.example.com", models.AuditResultError)
		})
	}
}

func TestAutomationDomainAdd_OwnershipAssertion(t *testing.T) {
	for _, asserted := range []bool{false, true} {
		cfg, domains := domainAddConfig()
		tok := billingTok("write:*")
		if asserted {
			tok.Scopes = append(tok.Scopes, models.AutomationScopeAssertDomainOwnership)
		}
		body := `{"name":"shop.example.com"}`
		w := abReq(abRouterWithBody(cfg, tok, body), http.MethodPost, "/users/u1/domains", body, tok)
		if w.Code != http.StatusCreated || len(domains.created) != 1 {
			t.Fatalf("want created, got %d: %s", w.Code, w.Body.String())
		}
		d := domains.created[0]
		if d.OwnershipState.Verified() != asserted {
			t.Fatalf("asserted=%v: unexpected ownership status: %s", asserted, d.OwnershipStatus)
		}
		if asserted && d.OwnershipMethod != models.OwnershipMethodAutomation {
			t.Fatalf("unexpected assertion method: %s", d.OwnershipMethod)
		}
	}
}
