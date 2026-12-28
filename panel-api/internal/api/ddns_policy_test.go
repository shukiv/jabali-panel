package api

// /nic/update follows the token owner's account state and the same DNS policy
// as the panel's own record writes: a suspended account, a DNS module that is
// off, a DR standby, a record type the tenant policy forbids, and a zone the
// panel does not serve are all refused, and the record is left unchanged.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

const (
	ddnsPolUserID   = "01HUSER00000000000000000B"
	ddnsPolDomainID = "01HDOMAIN000000000000000B"
	ddnsPolZoneID   = "01HZONE00000000000000000B"
	ddnsPolRecordID = "01HRECORD00000000000000BB"
)

type ddnsPolicyFixture struct {
	owner    models.User
	domain   models.Domain
	settings *models.ServerSettings
	records  *mockDNSRecordRepo
	sched    *mockDNSReconciler
}

func newDDNSPolicyFixture() *ddnsPolicyFixture {
	records := newMockDNSRecordRepo()
	records.records[ddnsPolRecordID] = &models.DNSRecord{
		ID: ddnsPolRecordID, ZoneID: ddnsPolZoneID, Name: "vpn", Type: "A", Content: "1.1.1.1", TTL: 300, IsEnabled: true,
	}
	return &ddnsPolicyFixture{
		owner:    models.User{ID: ddnsPolUserID, Email: "owner@example.com"},
		domain:   models.Domain{ID: ddnsPolDomainID, Name: "example.com", UserID: ddnsPolUserID},
		settings: &models.ServerSettings{DNSEnabled: true, ServerRole: models.ServerRolePrimary},
		records:  records,
		sched:    &mockDNSReconciler{},
	}
}

// update sends one DynDNS update asking for 2.2.2.2 and returns the response.
func (f *ddnsPolicyFixture) update(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	domains := newMockDomainRepo()
	domains.listByUserResult = []models.Domain{f.domain}
	zones := newMockDNSZoneRepo()
	zones.zones[ddnsPolZoneID] = &models.DNSZone{ID: ddnsPolZoneID, DomainID: ddnsPolDomainID, Name: "example.com", IsEnabled: true}
	owner := f.owner

	r := gin.New()
	RegisterDDNSRoutes(r, DDNSConfig{
		Tokens:         &fakeDDNSTokens{tok: &models.UserAPIToken{ID: "tok-1", UserID: ddnsPolUserID}},
		Users:          &mockUserRepo{users: map[string]*models.User{ddnsPolUserID: &owner}},
		Domains:        domains,
		Zones:          zones,
		Records:        f.records,
		ServerSettings: &fakeSettingsRepo{s: f.settings},
		Reconciler:     f.sched,
	})
	req := httptest.NewRequest(http.MethodGet, "/nic/update?hostname=vpn.example.com&myip=2.2.2.2", nil)
	req.SetBasicAuth("ddns", "jat_testsecret_value")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func (f *ddnsPolicyFixture) assertRefused(t *testing.T, w *httptest.ResponseRecorder, status int, reply string) {
	t.Helper()
	if w.Code != status || strings.TrimSpace(w.Body.String()) != reply {
		t.Fatalf("got %d %q; want %d %q", w.Code, w.Body.String(), status, reply)
	}
	if got := f.records.records[ddnsPolRecordID].Content; got != "1.1.1.1" {
		t.Fatalf("record content = %q; a refused update must leave it at 1.1.1.1", got)
	}
	if len(f.sched.scheduled) != 0 {
		t.Fatalf("a refused update scheduled %v", f.sched.scheduled)
	}
}

func TestDDNSUpdate_HappyPath(t *testing.T) {
	f := newDDNSPolicyFixture()
	w := f.update(t)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "good 2.2.2.2" {
		t.Fatalf("got %d %q; want 200 good 2.2.2.2", w.Code, w.Body.String())
	}
	if got := f.records.records[ddnsPolRecordID].Content; got != "2.2.2.2" {
		t.Fatalf("record content = %q; want 2.2.2.2", got)
	}
	if len(f.sched.scheduled) != 1 || f.sched.scheduled[0] != ddnsPolDomainID {
		t.Fatalf("scheduled %v; want exactly the owning domain", f.sched.scheduled)
	}
}

func TestDDNSUpdate_RefusesSuspendedAccount(t *testing.T) {
	f := newDDNSPolicyFixture()
	f.owner.Suspended = true
	f.assertRefused(t, f.update(t), http.StatusForbidden, "abuse")
}

func TestDDNSUpdate_RefusesWhenDNSModuleOff(t *testing.T) {
	f := newDDNSPolicyFixture()
	f.settings.DNSEnabled = false
	f.assertRefused(t, f.update(t), http.StatusServiceUnavailable, "911")
}

func TestDDNSUpdate_RefusesOnStandby(t *testing.T) {
	f := newDDNSPolicyFixture()
	f.settings.ServerRole = models.ServerRoleStandby
	f.assertRefused(t, f.update(t), http.StatusServiceUnavailable, "911")
}

func TestDDNSUpdate_RefusesRecordTypeThePolicyForbids(t *testing.T) {
	f := newDDNSPolicyFixture()
	pol := models.DefaultDNSUserRecordPolicy()
	pol["A"] = models.RecordPerm{Create: false, Edit: false, Delete: false}
	f.settings.DNSUserRecordPolicy = pol
	f.assertRefused(t, f.update(t), http.StatusForbidden, "nohost")
}

// An admin's token follows the admin's own DNS page, where the tenant
// policy does not apply.
func TestDDNSUpdate_AdminOwnerNotBoundByTenantPolicy(t *testing.T) {
	f := newDDNSPolicyFixture()
	f.owner.IsAdmin = true
	pol := models.DefaultDNSUserRecordPolicy()
	pol["A"] = models.RecordPerm{}
	f.settings.DNSUserRecordPolicy = pol
	if w := f.update(t); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "good 2.2.2.2" {
		t.Fatalf("got %d %q; want 200 good 2.2.2.2", w.Code, w.Body.String())
	}
}

func TestDDNSUpdate_RefusesZoneThePanelDoesNotServe(t *testing.T) {
	f := newDDNSPolicyFixture()
	f.domain.DNSDisabled = true
	f.assertRefused(t, f.update(t), http.StatusConflict, "nohost")
}
