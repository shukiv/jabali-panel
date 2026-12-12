package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// Reuse the GUI DNS fakes, but count every persistence attempt (including a
// same-value update) so guard tests cannot pass just because the row looks equal.
type automationDNSRecords struct {
	*mockDNSRecordRepo
	creates, updates, deletes int
	writeErr, listErr         error
}

func (r *automationDNSRecords) Create(ctx context.Context, record *models.DNSRecord) error {
	r.creates++
	if r.writeErr != nil {
		return r.writeErr
	}
	return r.mockDNSRecordRepo.Create(ctx, record)
}

func (r *automationDNSRecords) Update(ctx context.Context, record *models.DNSRecord) error {
	r.updates++
	if r.writeErr != nil {
		return r.writeErr
	}
	return r.mockDNSRecordRepo.Update(ctx, record)
}

func (r *automationDNSRecords) Delete(ctx context.Context, id string) error {
	r.deletes++
	if r.writeErr != nil {
		return r.writeErr
	}
	return r.mockDNSRecordRepo.Delete(ctx, id)
}

func (r *automationDNSRecords) ListByZoneID(ctx context.Context, id string) ([]models.DNSRecord, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}
	return r.mockDNSRecordRepo.ListByZoneID(ctx, id)
}

type automationDNSFixture struct {
	cfg       AutomationConfig
	domains   *mockDomainRepo
	zones     *mockDNSZoneRepo
	records   *automationDNSRecords
	scheduler *mockDNSReconciler
	audit     *awAudit
}

const automationDNSPath = "/domains/d1/dns/records"
const automationDNSTXT = `{"name":"new","type":"TXT","content":"value"}`

func newAutomationDNSFixture() *automationDNSFixture {
	f := &automationDNSFixture{
		domains: newMockDomainRepo(), zones: newMockDNSZoneRepo(),
		records:   &automationDNSRecords{mockDNSRecordRepo: newMockDNSRecordRepo()},
		scheduler: &mockDNSReconciler{}, audit: &awAudit{},
	}
	f.domains.domains["d1"] = &models.Domain{ID: "d1", Name: "example.com", UserID: "owner"}
	f.domains.domains["d2"] = &models.Domain{ID: "d2", Name: "other.example.net", UserID: "other"}
	f.zones.zones["z1"] = &models.DNSZone{ID: "z1", DomainID: "d1", Name: "example.com", IsEnabled: true}
	f.zones.zones["z2"] = &models.DNSZone{ID: "z2", DomainID: "d2", Name: "other.example.net", IsEnabled: true}
	f.records.records["r1"] = &models.DNSRecord{ID: "r1", ZoneID: "z1", Name: "entry", Type: "TXT", Content: "old", TTL: 300, IsEnabled: true}
	f.records.records["r2"] = &models.DNSRecord{ID: "r2", ZoneID: "z2", Name: "other.example.net", Type: "TXT", Content: "private", TTL: 300, IsEnabled: true}
	f.cfg = AutomationConfig{DNS: &DNSHandlerConfig{
		Domains: f.domains, Zones: f.zones, Records: f.records, Reconciler: f.scheduler,
	}, Audits: f.audit}
	return f
}

func (f *automationDNSFixture) request(method, path, signedBody string, tok *models.AutomationToken) *httptest.ResponseRecorder {
	// The input stream deliberately differs: only HMAC-verified bytes may act.
	r := abRouterWithBody(f.cfg, tok, signedBody)
	req := httptest.NewRequest(method, path, strings.NewReader(`{"name":"unsigned","type":"TXT","content":"wrong","confirm":true}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func dnsResponse(t *testing.T, w *httptest.ResponseRecorder, code int, status string) map[string]any {
	t.Helper()
	if w.Code != code {
		t.Fatalf("want %d, got %d: %s", code, w.Code, w.Body.String())
	}
	body := decodeBody(t, w)
	if status != "" && body["status"] != status {
		t.Fatalf("want status %q, got %v", status, body)
	}
	return body
}

func (f *automationDNSFixture) assertNoWrites(t *testing.T) {
	t.Helper()
	if f.records.creates != 0 || f.records.updates != 0 || f.records.deletes != 0 || len(f.scheduler.scheduled) != 0 {
		t.Fatalf("unexpected writes: create=%d update=%d delete=%d scheduled=%v", f.records.creates, f.records.updates, f.records.deletes, f.scheduler.scheduled)
	}
}

func (f *automationDNSFixture) assertAudit(t *testing.T, method, target, result string) {
	t.Helper()
	if len(f.audit.rows) != 1 {
		t.Fatalf("want one audit row, got %+v", f.audit.rows)
	}
	e := f.audit.rows[0]
	action := method + " /automation/domains/:id/dns/records"
	if method == http.MethodPatch || method == http.MethodDelete {
		action += "/:recordId"
	}
	if e.Action != action || e.TargetType != "dns_record" || e.TargetID != target || e.Result != result || e.ActorKind != models.AuditActorAutomation || !strings.Contains(string(e.Meta), "tokB") {
		t.Fatalf("wrong audit: %+v", e)
	}
}

func TestAutomationDNSScopes(t *testing.T) {
	for _, tc := range []struct{ name, method, suffix, body, scope string }{
		{"read", "GET", "", "", "read:domains"},
		{"create", "POST", "", automationDNSTXT, "write:domains"},
		{"update", "PATCH", "/r1", `{"content":"new"}`, "write:domains"},
		{"delete_write_dns", "DELETE", "/r1", `{"confirm":true}`, "write:dns"},
		{"delete_write_wildcard", "DELETE", "/r1", `{"confirm":true}`, "write:*"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAutomationDNSFixture()
			before := *f.records.records["r1"]
			w := f.request(tc.method, automationDNSPath+tc.suffix, tc.body, billingTok(tc.scope))
			dnsResponse(t, w, http.StatusForbidden, "")
			f.assertNoWrites(t)
			if !reflect.DeepEqual(*f.records.records["r1"], before) {
				t.Fatal("denied request changed record")
			}
			if len(f.audit.rows) != 0 {
				t.Fatalf("scope-denied request must have zero audit rows, got %d", len(f.audit.rows))
			}
		})
	}
}

func TestAutomationDNSWritesDisabled(t *testing.T) {
	for _, method := range []string{"POST", "PATCH", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			f := newAutomationDNSFixture()
			tok := billingTok()
			tok.WritesEnabled = false
			path, body := automationDNSPath, automationDNSTXT
			if method != "POST" {
				path += "/r1"
				body = `{"content":"new","confirm":true}`
			}
			w := f.request(method, path, body, tok)
			resp := dnsResponse(t, w, http.StatusForbidden, "")
			if resp["error"] != "scope_denied" {
				t.Fatalf("wrong error: %v", resp)
			}
			f.assertNoWrites(t)
			if len(f.audit.rows) != 0 {
				t.Fatalf("writes-disabled request must have zero audit rows, got %d", len(f.audit.rows))
			}
		})
	}
}

func TestAutomationDNSOtherZone(t *testing.T) {
	for _, method := range []string{"PATCH", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			f := newAutomationDNSFixture()
			before := *f.records.records["r2"]
			w := f.request(method, automationDNSPath+"/r2", `{"content":"new","confirm":true}`, billingTok())
			resp := dnsResponse(t, w, http.StatusNotFound, "")
			if resp["error"] != "not_found" || resp["message"] != "record not found" || strings.Contains(w.Body.String(), "other.example.net") {
				t.Fatalf("leaked record: %s", w.Body.String())
			}
			if !reflect.DeepEqual(*f.records.records["r2"], before) {
				t.Fatal("other domain's record changed")
			}
			f.assertNoWrites(t)
			f.assertAudit(t, method, "d1", models.AuditResultError)
		})
	}
}

func TestAutomationDNSLookups(t *testing.T) {
	for _, method := range []string{"GET", "POST", "PATCH", "DELETE"} {
		for _, missing := range []string{"domain", "zone", "record"} {
			if missing == "record" && (method == "GET" || method == "POST") {
				continue
			}
			t.Run(method+"/"+missing, func(t *testing.T) {
				f := newAutomationDNSFixture()
				code, msg := http.StatusNotFound, missing+" not found"
				switch missing {
				case "domain":
					delete(f.domains.domains, "d1")
				case "zone":
					delete(f.zones.zones, "z1")
					code = http.StatusConflict
					msg = "DNS zone not yet provisioned. The reconciler will create it on next sync."
				case "record":
					delete(f.records.records, "r1")
				}
				path := automationDNSPath
				if method == "PATCH" || method == "DELETE" {
					path += "/r1"
				}
				w := f.request(method, path, automationDNSTXT, billingTok())
				resp := dnsResponse(t, w, code, "")
				if resp["message"] != msg {
					t.Fatalf("wrong lookup error: %v", resp)
				}
				f.assertNoWrites(t)
				if method != "GET" {
					f.assertAudit(t, method, "d1", models.AuditResultError)
				}
			})
		}
	}
}

func TestAutomationDNSCreateDuplicate(t *testing.T) {
	f := newAutomationDNSFixture()
	w := f.request("POST", automationDNSPath, `{"name":"entry","type":"TXT","content":"old","ttl":600,"is_enabled":false}`, billingTok())
	body := dnsResponse(t, w, http.StatusOK, "exists")
	if body["record"].(map[string]any)["id"] != "r1" || len(f.records.records) != 2 {
		t.Fatalf("duplicate created a row: %v", body)
	}
	f.assertNoWrites(t)
	f.assertAudit(t, "POST", "r1", models.AuditResultOK)
}

func TestAutomationDNSValidationAndConflict(t *testing.T) {
	for _, tc := range []struct {
		name, method, body string
		code               int
		errorCode          string
	}{
		{"invalid", "POST", `{"name":"bad","type":"A","content":"invalid"}`, 400, "validation"},
		{"missing_content", "POST", `{"name":"bad","type":"TXT"}`, 400, "validation"},
		{"cname", "POST", `{"name":"entry","type":"CNAME","content":"target.example.com"}`, 409, "conflict"},
		{"invalid_patch", "PATCH", `{"ttl":-1}`, 400, "validation"},
		{"cname_patch", "PATCH", `{"name":"alias"}`, 409, "conflict"},
		{"malformed", "POST", `{`, 422, "unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAutomationDNSFixture()
			f.records.records["alias"] = &models.DNSRecord{ID: "alias", ZoneID: "z1", Name: "alias", Type: "CNAME", Content: "target.example.com", TTL: 300}
			path := automationDNSPath
			if tc.method == "PATCH" {
				path += "/r1"
			}
			w := f.request(tc.method, path, tc.body, billingTok())
			resp := dnsResponse(t, w, tc.code, "")
			if resp["error"] != tc.errorCode {
				t.Fatalf("wrong error: %v", resp)
			}
			f.assertNoWrites(t)
			target := "d1"
			if tc.method == "PATCH" {
				target = "r1"
			}
			f.assertAudit(t, tc.method, target, models.AuditResultError)
		})
	}
}

func TestAutomationDNSNotServed(t *testing.T) {
	for _, method := range []string{"POST", "PATCH"} {
		for _, disabled := range []string{"domain", "zone"} {
			t.Run(method+"/"+disabled, func(t *testing.T) {
				f := newAutomationDNSFixture()
				if disabled == "domain" {
					f.domains.domains["d1"].DNSDisabled = true
				} else {
					f.zones.zones["z1"].IsEnabled = false
				}
				path := automationDNSPath
				if method == "PATCH" {
					path += "/r1"
				}
				w := f.request(method, path, automationDNSTXT, billingTok())
				resp := dnsResponse(t, w, http.StatusConflict, "")
				if resp["error"] != "conflict" || !strings.HasPrefix(resp["message"].(string), "dns_not_served: ") {
					t.Fatalf("wrong error: %v", resp)
				}
				f.assertNoWrites(t)
			})
		}
	}
}

func TestAutomationDNSManaged(t *testing.T) {
	for _, tc := range []struct{ method, typ, body string }{
		{"PATCH", "SOA", `{"type":"TXT","content":"new"}`},
		{"DELETE", "NS", `{"confirm":true}`},
		{"DELETE", "NS", `{"dry_run":true}`},
	} {
		t.Run(tc.method+"/"+tc.body, func(t *testing.T) {
			f := newAutomationDNSFixture()
			f.records.records["r1"].Type = tc.typ
			f.records.records["r1"].Managed = true
			before := *f.records.records["r1"]
			w := f.request(tc.method, automationDNSPath+"/r1", tc.body, billingTok())
			resp := dnsResponse(t, w, http.StatusBadRequest, "")
			if resp["error"] != "validation" || !strings.HasPrefix(resp["message"].(string), "record_managed: ") {
				t.Fatalf("wrong error: %v", resp)
			}
			if !reflect.DeepEqual(*f.records.records["r1"], before) {
				t.Fatal("managed record changed")
			}
			f.assertNoWrites(t)
			f.assertAudit(t, tc.method, "r1", models.AuditResultError)
		})
	}
}

func TestAutomationDNSDelete(t *testing.T) {
	for _, tc := range []struct {
		name, body, status string
		code               int
		deleted            bool
	}{
		{"dry_run", `{"dry_run":true}`, "dry_run", 200, false},
		{"dry_run_confirm", `{"dry_run":true,"confirm":true}`, "dry_run", 200, false},
		{"confirm_required", `{}`, "", 422, false},
		{"confirmed", `{"confirm":true}`, "deleted", 200, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAutomationDNSFixture()
			w := f.request("DELETE", automationDNSPath+"/r1", tc.body, billingTok("delete:*"))
			resp := dnsResponse(t, w, tc.code, tc.status)
			_, exists := f.records.records["r1"]
			if exists == tc.deleted {
				t.Fatalf("deleted=%v, row exists=%v", tc.deleted, exists)
			}
			result := models.AuditResultOK
			if tc.deleted {
				if f.records.deletes != 1 || !reflect.DeepEqual(f.scheduler.scheduled, []string{"d1"}) || resp["message"] != "record r1 deleted" {
					t.Fatalf("delete did not persist/schedule: %v", resp)
				}
			} else {
				f.assertNoWrites(t)
				if tc.status == "dry_run" && resp["record"].(map[string]any)["id"] != "r1" {
					t.Fatalf("wrong preview: %v", resp)
				}
				if tc.code == 422 {
					result = models.AuditResultError
					if resp["error"] != "unsupported" || resp["message"] != "confirm:true required for delete" {
						t.Fatalf("wrong confirm error: %v", resp)
					}
				}
			}
			f.assertAudit(t, "DELETE", "r1", result)
		})
	}
}

func TestAutomationDNSHappyPaths(t *testing.T) {
	t.Run("GET", func(t *testing.T) {
		f := newAutomationDNSFixture()
		w := f.request("GET", automationDNSPath, "", billingTok("read:*"))
		resp := dnsResponse(t, w, 200, "")
		records := resp["records"].([]any)
		if resp["ok"] != true || len(records) != 1 || records[0].(map[string]any)["id"] != "r1" {
			t.Fatalf("wrong records: %v", resp)
		}
		f.assertNoWrites(t)
		delete(f.records.records, "r1")
		resp = dnsResponse(t, f.request("GET", automationDNSPath, "", billingTok("read:dns")), 200, "")
		if len(resp["records"].([]any)) != 0 {
			t.Fatalf("empty records must be []: %v", resp)
		}
	})
	t.Run("POST", func(t *testing.T) {
		f := newAutomationDNSFixture()
		f.cfg.DNS.ServerSettings = &mockServerSettingsRepo{getResult: &models.ServerSettings{DefaultDNSTTL: 900}}
		w := f.request("POST", automationDNSPath, automationDNSTXT, billingTok("write:*"))
		resp := dnsResponse(t, w, 201, "created")
		record := resp["record"].(map[string]any)
		id := record["id"].(string)
		if record["name"] != "new" || record["ttl"] != float64(900) || record["managed"] != false || record["is_enabled"] != true || f.records.records[id] == nil || f.records.creates != 1 || !reflect.DeepEqual(f.scheduler.scheduled, []string{"d1"}) {
			t.Fatalf("create did not persist defaults and schedule: %v", resp)
		}
		f.assertAudit(t, "POST", id, models.AuditResultOK)
	})
	t.Run("POST disabled", func(t *testing.T) {
		f := newAutomationDNSFixture()
		body := `{"name":"new-off","type":"TXT","content":"value","is_enabled":false}`
		w := f.request("POST", automationDNSPath, body, billingTok("write:*"))
		resp := dnsResponse(t, w, 201, "created")
		record := resp["record"].(map[string]any)
		id := record["id"].(string)
		if record["is_enabled"] != false || f.records.records[id] == nil || f.records.records[id].IsEnabled || f.records.creates != 1 || f.records.updates != 1 {
			t.Fatalf("disabled create did not persist and return false: %v", resp)
		}
	})
	t.Run("PATCH", func(t *testing.T) {
		f := newAutomationDNSFixture()
		managedBy := "bootstrap"
		f.records.records["r1"].Managed, f.records.records["r1"].ManagedBy = true, &managedBy
		w := f.request("PATCH", automationDNSPath+"/r1", `{"name":"_service._tcp","type":"SRV","content":"10 5 443 target.example.com","ttl":600,"is_enabled":false}`, billingTok("write:dns"))
		resp := dnsResponse(t, w, 200, "updated")
		record := f.records.records["r1"]
		if record.Managed || record.ManagedBy != nil || record.Content != "5 443 target.example.com" || record.Priority != 10 || record.TTL != 600 || record.IsEnabled || record.Type != "SRV" || record.Name != "_service._tcp" || f.records.updates != 1 || !reflect.DeepEqual(f.scheduler.scheduled, []string{"d1"}) {
			t.Fatalf("update did not demote/normalize/persist/schedule: %+v; %v", record, resp)
		}
		f.assertAudit(t, "PATCH", "r1", models.AuditResultOK)
	})
}

func TestAutomationDNSPriorityIdempotency(t *testing.T) {
	f := newAutomationDNSFixture()
	f.records.records["r1"].Type, f.records.records["r1"].Content, f.records.records["r1"].Priority = "MX", "mail.example.com", 10
	w := f.request("POST", automationDNSPath, `{"name":"entry","type":"MX","content":"mail.example.com","priority":20}`, billingTok())
	// The GUI conflict checker rejects duplicate name/type/content even when
	// priority differs. It must not be treated as an idempotent success.
	dnsResponse(t, w, http.StatusConflict, "")
	f.assertNoWrites(t)
}

func TestAutomationDNSFailuresAudited(t *testing.T) {
	for _, method := range []string{"POST", "PATCH", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			f := newAutomationDNSFixture()
			f.records.writeErr = errors.New("storage unavailable")
			path, body, target := automationDNSPath, automationDNSTXT, "d1"
			if method != "POST" {
				path += "/r1"
				body = `{"content":"new","confirm":true}`
				target = "r1"
			}
			resp := dnsResponse(t, f.request(method, path, body, billingTok()), 500, "")
			if resp["error"] != "internal" || resp["message"] != "internal" || len(f.scheduler.scheduled) != 0 {
				t.Fatalf("wrong internal failure: %v", resp)
			}
			f.assertAudit(t, method, target, models.AuditResultError)
		})
	}
}

func TestAutomationDNSMountAndCapabilities(t *testing.T) {
	for _, wired := range []bool{false, true} {
		t.Run(map[bool]string{false: "nil", true: "wired"}[wired], func(t *testing.T) {
			f := newAutomationDNSFixture()
			if !wired {
				f.cfg.DNS = nil
			}
			r := abRouterWithBody(f.cfg, billingTok(), "")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("GET", "/capabilities", nil))
			var resp struct {
				Actions []capability `json:"actions"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if (len(resp.Actions) == 4) != wired {
				t.Fatalf("unexpected DNS capabilities: %s", w.Body.String())
			}
			for _, method := range []string{"GET", "POST", "PATCH", "DELETE"} {
				found := false
				for _, cap := range resp.Actions {
					if cap.Method == method && strings.Contains(cap.Path, "/dns/records") {
						found = true
					}
				}
				if found != wired {
					t.Fatalf("%s capability wired=%v: %v", method, wired, resp.Actions)
				}
				if !wired {
					path := automationDNSPath
					if method == "PATCH" || method == "DELETE" {
						path += "/r1"
					}
					w = httptest.NewRecorder()
					r.ServeHTTP(w, httptest.NewRequest(method, path, nil))
					if w.Code != 404 {
						t.Fatalf("unwired %s mounted: %d", method, w.Code)
					}
				}
			}
		})
	}
}

func TestAutomationDNSWriteLimiterAudits(t *testing.T) {
	for _, method := range []string{"POST", "PATCH", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			f := newAutomationDNSFixture()
			r := abRouterWithBody(f.cfg, billingTok(), automationDNSTXT)
			// Ten admitted creates/exists each emit one audit row. The shared
			// bucket must then refuse any write method without another audit.
			for i := 0; i < 10; i++ {
				w := httptest.NewRecorder()
				r.ServeHTTP(w, httptest.NewRequest("POST", automationDNSPath, nil))
				code, status := http.StatusOK, "exists"
				if i == 0 {
					code, status = http.StatusCreated, "created"
				}
				dnsResponse(t, w, code, status)
				if len(f.audit.rows) != i+1 {
					t.Fatalf("admitted request must add one audit row, got %d after %d requests", len(f.audit.rows), i+1)
				}
			}
			path := automationDNSPath
			if method != "POST" {
				path += "/r1"
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(method, path, nil))
			resp := dnsResponse(t, w, http.StatusTooManyRequests, "")
			if resp["error"] != "rate_limited" {
				t.Fatalf("wrong limiter error: %v", resp)
			}
			if len(f.audit.rows) != 10 || f.records.creates != 1 || f.records.updates != 0 || f.records.deletes != 0 {
				t.Fatalf("rate-limited request must add zero audit rows or writes: audits=%d creates=%d updates=%d deletes=%d", len(f.audit.rows), f.records.creates, f.records.updates, f.records.deletes)
			}
		})
	}
}

func TestAutomationDNSAuditLongIDs(t *testing.T) {
	longID := strings.Repeat("r", 300)
	t.Run("missing_record_uses_domain", func(t *testing.T) {
		f := newAutomationDNSFixture()
		resp := dnsResponse(t, f.request("PATCH", automationDNSPath+"/"+longID, `{"content":"new"}`, billingTok()), http.StatusNotFound, "")
		if resp["message"] != "record not found" {
			t.Fatalf("wrong lookup error: %v", resp)
		}
		f.assertNoWrites(t)
		f.assertAudit(t, "PATCH", "d1", models.AuditResultError)
	})
	// A long record ID that isn't found exercises the domain fallback, not
	// truncation. A long fallback domain ID must exercise the 255-byte cap.
	t.Run("missing_domain_capped", func(t *testing.T) {
		f := newAutomationDNSFixture()
		dnsResponse(t, f.request("PATCH", "/domains/"+longID+"/dns/records/missing", `{"content":"new"}`, billingTok()), http.StatusNotFound, "")
		f.assertNoWrites(t)
		f.assertAudit(t, "PATCH", strings.Repeat("r", 255), models.AuditResultError)
	})
	t.Run("known_record_capped_utf8", func(t *testing.T) {
		f := newAutomationDNSFixture()
		// Byte 255 splits a multibyte character; the audit target must stay
		// valid UTF-8 after truncation to the database column's byte limit.
		id := strings.Repeat("r", 254) + strings.Repeat("é", 30)
		record := *f.records.records["r1"]
		record.ID = id
		delete(f.records.records, "r1")
		f.records.records[id] = &record
		dnsResponse(t, f.request("PATCH", automationDNSPath+"/"+id, `{"content":"new"}`, billingTok()), http.StatusOK, "updated")
		f.assertAudit(t, "PATCH", strings.Repeat("r", 254), models.AuditResultOK)
		if !utf8.ValidString(f.audit.rows[0].TargetID) {
			t.Fatal("audit target is invalid UTF-8")
		}
	})
}
