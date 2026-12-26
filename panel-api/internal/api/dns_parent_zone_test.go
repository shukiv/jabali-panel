package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// GH #2846: GET/PUT /domains/:id/dns/parent-zone.

func pzDomain(id, name, user string) *models.Domain {
	return &models.Domain{
		ID: id, Name: name, UserID: user,
		OwnershipState: models.OwnershipState{OwnershipStatus: models.OwnershipVerified},
	}
}

type pzAPI struct {
	r     *gin.Engine
	doms  *mockDomainRepo
	zones *mockDNSZoneRepo
	recs  *mockDNSRecordRepo
}

// newPZAPI serves the DNS routes and the DNSSEC route as one caller.
func newPZAPI(userID string, isAdmin bool, serverDefault bool) *pzAPI {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1")
	v1.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: userID, IsAdmin: isAdmin})
		c.Next()
	})
	a := &pzAPI{r: r, doms: newMockDomainRepo(), zones: newMockDNSZoneRepo(), recs: newMockDNSRecordRepo()}
	settings := &fakeSettingsRepo{s: &models.ServerSettings{DNSSubdomainInParentZone: serverDefault}}
	RegisterDNSRoutes(v1, DNSHandlerConfig{
		Domains: a.doms, Zones: a.zones, Records: a.recs,
		ServerSettings: settings, Reconciler: &mockDNSReconciler{},
	})
	RegisterDomainDNSSECRoutes(v1, DomainDNSSECHandlerConfig{
		Domains: a.doms, Zones: a.zones, Records: a.recs, ServerSettings: settings,
	})
	return a
}

func (a *pzAPI) host(id, name, user string) *models.Domain {
	d := pzDomain(id, name, user)
	a.doms.domains[id] = d
	a.zones.zones["zone-"+id] = &models.DNSZone{ID: "zone-" + id, DomainID: id, Name: name, IsEnabled: true}
	return d
}

func (a *pzAPI) do(method, path, body string) (int, map[string]any) {
	var rd *bytes.Reader
	if body != "" {
		rd = bytes.NewReader([]byte(body))
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rd)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	a.r.ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestParentZoneAPI_GetDefaultFollowsServer(t *testing.T) {
	a := newPZAPI("u1", false, false)
	a.host("p", "example.com", "u1")
	a.host("c", "blog.example.com", "u1")

	code, body := a.do("GET", "/api/v1/domains/c/dns/parent-zone", "")
	require.Equal(t, 200, code)
	require.Equal(t, "default", body["setting"])
	require.Equal(t, false, body["server_default"])
	require.Equal(t, "own_zone", body["status"])
	require.Equal(t, "off", body["reason"])
	require.Nil(t, body["parent"])
}

func TestParentZoneAPI_PutThenStatuses(t *testing.T) {
	a := newPZAPI("u1", false, false)
	a.host("p", "example.com", "u1")
	a.host("c", "blog.example.com", "u1")

	code, body := a.do("PUT", "/api/v1/domains/c/dns/parent-zone", `{"setting":"yes"}`)
	require.Equal(t, 200, code)
	require.Equal(t, "yes", body["setting"])
	// Wanted and eligible, but the reconciler has not moved it yet.
	require.Equal(t, "moving", body["status"])
	require.Equal(t, "example.com", body["parent"])
	require.Nil(t, body["reason"])
	require.NotNil(t, a.doms.domains["c"].DNSInParentZone)
	require.True(t, *a.doms.domains["c"].DNSInParentZone)

	// The reconciler records the move.
	pz := "zone-p"
	a.zones.zones["zone-c"].PublishedInZoneID = &pz
	_, body = a.do("GET", "/api/v1/domains/c/dns/parent-zone", "")
	require.Equal(t, "merged", body["status"])
	require.Equal(t, "example.com", body["parent"])

	// Back to No: the zone row still says published, so a move is in progress.
	code, body = a.do("PUT", "/api/v1/domains/c/dns/parent-zone", `{"setting":"no"}`)
	require.Equal(t, 200, code)
	require.Equal(t, "no", body["setting"])
	require.Equal(t, "moving", body["status"])
	require.Equal(t, "off", body["reason"])

	code, body = a.do("PUT", "/api/v1/domains/c/dns/parent-zone", `{"setting":"default"}`)
	require.Equal(t, 200, code)
	require.Equal(t, "default", body["setting"])
	require.Nil(t, a.doms.domains["c"].DNSInParentZone)
}

func TestParentZoneAPI_InvalidSetting(t *testing.T) {
	a := newPZAPI("u1", false, false)
	a.host("c", "blog.example.com", "u1")
	for _, b := range []string{`{"setting":"maybe"}`, `{}`, `{"setting":5}`, `not json`} {
		code, body := a.do("PUT", "/api/v1/domains/c/dns/parent-zone", b)
		require.Equal(t, 400, code, b)
		require.Equal(t, "invalid_setting", body["error"], b)
	}
	require.Nil(t, a.doms.domains["c"].DNSInParentZone)
}

func TestParentZoneAPI_AdminMayReadAndWrite(t *testing.T) {
	a := newPZAPI("admin", true, true)
	a.host("p", "example.com", "u1")
	a.host("c", "blog.example.com", "u1")
	code, body := a.do("GET", "/api/v1/domains/c/dns/parent-zone", "")
	require.Equal(t, 200, code)
	require.Equal(t, true, body["server_default"])
	require.Equal(t, "moving", body["status"])
	code, _ = a.do("PUT", "/api/v1/domains/c/dns/parent-zone", `{"setting":"no"}`)
	require.Equal(t, 200, code)
}

func TestParentZoneAPI_OtherTenantGetsTheSameAnswerAsOtherDNSRoutes(t *testing.T) {
	a := newPZAPI("u2", false, false)
	a.host("c", "blog.example.com", "u1")
	code, _ := a.do("GET", "/api/v1/domains/c/dns/zone", "")
	same, _ := a.do("GET", "/api/v1/domains/c/dns/parent-zone", "")
	require.Equal(t, code, same)
	require.Equal(t, 404, same)
	putCode, _ := a.do("PUT", "/api/v1/domains/c/dns/parent-zone", `{"setting":"yes"}`)
	require.Equal(t, 404, putCode)
	require.Nil(t, a.doms.domains["c"].DNSInParentZone)
}

func TestParentZoneAPI_ParentOfAnotherAccountIsHidden(t *testing.T) {
	a := newPZAPI("u1", false, false)
	p := a.host("p", "example.com", "u2")
	p.AllowSubdomainDelegation = true
	a.host("c", "blog.example.com", "u1")
	_, body := a.do("PUT", "/api/v1/domains/c/dns/parent-zone", `{"setting":"yes"}`)
	require.Equal(t, "own_zone", body["status"])
	require.Equal(t, "parent_not_eligible", body["reason"])
	require.Nil(t, body["parent"])

	// A stale zone row that still points at a zone of another account names nothing.
	pz := "zone-p"
	a.zones.zones["zone-c"].PublishedInZoneID = &pz
	_, body = a.do("GET", "/api/v1/domains/c/dns/parent-zone", "")
	require.Equal(t, "moving", body["status"])
	require.Nil(t, body["parent"])
}

func TestParentZoneAPI_DNSSECEnableRefusedOnMergedChild(t *testing.T) {
	a := newPZAPI("u1", false, false)
	a.host("p", "example.com", "u1")
	c := a.host("c", "blog.example.com", "u1")
	yes := true
	c.DNSInParentZone = &yes

	// Wanted and eligible: it would be merged on the next reconcile.
	code, body := a.do("PUT", "/api/v1/domains/c/dnssec", `{"enabled":true}`)
	require.Equal(t, http.StatusConflict, code)
	require.Equal(t, "dns_in_parent_zone", body["error"])
	require.False(t, c.DNSSECEnabled)

	// Already published in the parent: refused even once the setting says No.
	no := false
	c.DNSInParentZone = &no
	pz := "zone-p"
	a.zones.zones["zone-c"].PublishedInZoneID = &pz
	code, body = a.do("PUT", "/api/v1/domains/c/dnssec", `{"enabled":true}`)
	require.Equal(t, http.StatusConflict, code)
	require.Equal(t, "dns_in_parent_zone", body["error"])

	// Its own zone: enable goes through.
	a.zones.zones["zone-c"].PublishedInZoneID = nil
	code, _ = a.do("PUT", "/api/v1/domains/c/dnssec", `{"enabled":true}`)
	require.Equal(t, 200, code)
}
