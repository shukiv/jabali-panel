package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/appsecops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// GH #2640(a): the admin-only per-domain WAF detection-only switch. It writes
// only waf_detect, applies through the agent, and never a tenant.

type wafModeTestDomains struct {
	repository.DomainRepository
	dom    *models.Domain
	writes []bool
}

func (d *wafModeTestDomains) FindByID(_ context.Context, id string) (*models.Domain, error) {
	if id != d.dom.ID {
		return nil, repository.ErrNotFound
	}
	return d.dom, nil
}

func (d *wafModeTestDomains) SetWafDetect(_ context.Context, id string, on bool) error {
	if id != d.dom.ID {
		return repository.ErrNotFound
	}
	d.writes = append(d.writes, on)
	d.dom.WafDetect = on
	return nil
}

// wafModeTestModes is the effective set the way CRSHostModeRepository.List
// builds it: stored rows plus the domain switch's name and www.name.
type wafModeTestModes struct {
	dom   *models.Domain
	extra []models.CRSHostMode
}

func (m *wafModeTestModes) List(context.Context) ([]models.CRSHostMode, error) {
	out := append([]models.CRSHostMode(nil), m.extra...)
	if m.dom.WafDetect {
		out = append(out,
			models.CRSHostMode{Host: m.dom.Name, Mode: appseccfg.HostModeDetect},
			models.CRSHostMode{Host: "www." + m.dom.Name, Mode: appseccfg.HostModeDetect})
	}
	return out, nil
}

func wafModeRouter(t *testing.T, ag agent.AgentInterface, doms *wafModeTestDomains, modes *wafModeTestModes, claims *auth.AccessClaims) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, claims)
		c.Next()
	})
	RegisterDomainWafModeRoutes(r.Group(""), DomainWafModeConfig{
		Domains: doms,
		AppSec:  appsecops.Deps{Agent: ag, Exclusions: &wafExclStore{}, HostModes: modes},
	})
	return r
}

func wafModeEnv(dom *models.Domain, extra ...models.CRSHostMode) (*wafModeTestDomains, *wafModeTestModes) {
	if dom.Name == "" {
		dom.Name = "shop.example"
	}
	if dom.ID == "" {
		dom.ID = "d1"
	}
	return &wafModeTestDomains{dom: dom}, &wafModeTestModes{dom: dom, extra: extra}
}

func wafModeApplyHosts(t *testing.T, call agent.MockCall) []string {
	t.Helper()
	var p appseccfg.OperatorApplyParams
	require.NoError(t, json.Unmarshal(call.Params, &p))
	out := make([]string, 0, len(p.HostModes))
	for _, m := range p.HostModes {
		out = append(out, m.Host)
	}
	return out
}

func wafModeApplyCalls(m *agent.MockClient) []agent.MockCall {
	var out []agent.MockCall
	for _, c := range m.Calls() {
		if c.Command == appseccfg.OperatorApplyVerb {
			out = append(out, c)
		}
	}
	return out
}

func TestDomainWafMode_AdminOnly(t *testing.T) {
	dom := &models.Domain{ID: "d1", Name: "shop.example", UserID: "u1"}
	doms, modes := wafModeEnv(dom)
	m := okApply(agent.NewMockClient())

	for _, claims := range []*auth.AccessClaims{
		{UserID: "u1"}, // tenant session
		{UserID: "u1", Source: auth.SourceUserAPIToken}, // user API token
	} {
		r := wafModeRouter(t, m, doms, modes, claims)
		for _, tc := range []struct{ method, body string }{
			{http.MethodGet, ""},
			{http.MethodPut, `{"detect":true}`},
		} {
			rec := doReq(t, r, tc.method, "/domains/d1/waf-mode", tc.body)
			require.Equal(t, http.StatusForbidden, rec.Code, "%s as tenant/token", tc.method)
		}
	}
	require.Empty(t, m.Calls(), "a tenant reached the agent")
	require.Empty(t, doms.writes, "a tenant wrote waf_detect")
}

func TestDomainWafMode_GetPutAndValidation(t *testing.T) {
	dom := &models.Domain{ID: "d1", Name: "shop.example", UserID: "u1"}
	doms, modes := wafModeEnv(dom)
	m := okApply(agent.NewMockClient())
	r := wafModeRouter(t, m, doms, modes, &auth.AccessClaims{UserID: "admin", IsAdmin: true})

	rec := doReq(t, r, http.MethodGet, "/domains/d1/waf-mode", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var body domainWafModeResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "d1", body.DomainID)
	require.Equal(t, "shop.example", body.DomainName)
	require.False(t, body.Detect)
	require.Equal(t, []string{"shop.example", "www.shop.example"}, body.Hosts,
		"hosts are listed whether or not detect is on")

	rec = doReq(t, r, http.MethodPut, "/domains/d1/waf-mode", `{}`)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "validation_failed")

	rec = doReq(t, r, http.MethodGet, "/domains/nope/waf-mode", "")
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	rec = doReq(t, r, http.MethodPut, "/domains/nope/waf-mode", `{"detect":true}`)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	require.Empty(t, doms.writes)
	require.Empty(t, wafModeApplyCalls(m))
}

func TestDomainWafMode_PutOnAndOffRendersBothHosts(t *testing.T) {
	dom := &models.Domain{ID: "d1", Name: "shop.example", UserID: "u1"}
	doms, modes := wafModeEnv(dom)
	m := okApply(agent.NewMockClient())
	r := wafModeRouter(t, m, doms, modes, &auth.AccessClaims{UserID: "admin", IsAdmin: true})

	rec := doReq(t, r, http.MethodPut, "/domains/d1/waf-mode", `{"detect":true}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var body domainWafModeResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.True(t, body.Detect)
	require.NotNil(t, body.Applied)

	calls := wafModeApplyCalls(m)
	require.Len(t, calls, 1)
	require.ElementsMatch(t, []string{"shop.example", "www.shop.example"}, wafModeApplyHosts(t, calls[0]))

	rec = doReq(t, r, http.MethodPut, "/domains/d1/waf-mode", `{"detect":false}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	calls = wafModeApplyCalls(m)
	require.Len(t, calls, 2)
	require.Empty(t, wafModeApplyHosts(t, calls[1]), "turning detection-only off must drop both hosts")
}

func TestDomainWafMode_ApplyFailureRevertsAndReapplies(t *testing.T) {
	dom := &models.Domain{ID: "d1", Name: "shop.example", UserID: "u1"}
	doms, modes := wafModeEnv(dom)
	m := agent.NewMockClient().OnError(appseccfg.OperatorApplyVerb, errors.New("crowdsec reload failed"))
	r := wafModeRouter(t, m, doms, modes, &auth.AccessClaims{UserID: "admin", IsAdmin: true})

	rec := doReq(t, r, http.MethodPut, "/domains/d1/waf-mode", `{"detect":true}`)
	require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "appsec_apply_failed")
	require.Equal(t, []bool{true, false}, doms.writes, "the write must be reverted")
	require.False(t, dom.WafDetect, "waf_detect must be back to its old value")
	require.Len(t, wafModeApplyCalls(m), 2, "a second apply must rewrite the file from the reverted rows")
}

func TestDomainWafMode_HostModeLimitIs409(t *testing.T) {
	extra := make([]models.CRSHostMode, 0, appseccfg.MaxHostModes-1)
	for i := 0; i < appseccfg.MaxHostModes-1; i++ {
		extra = append(extra, models.CRSHostMode{Host: "host" + fmt.Sprintf("%d", i) + ".example", Mode: appseccfg.HostModeDetect})
	}
	dom := &models.Domain{ID: "d1", Name: "shop.example", UserID: "u1"}
	doms, modes := wafModeEnv(dom, extra...)
	m := okApply(agent.NewMockClient())
	r := wafModeRouter(t, m, doms, modes, &auth.AccessClaims{UserID: "admin", IsAdmin: true})

	rec := doReq(t, r, http.MethodPut, "/domains/d1/waf-mode", `{"detect":true}`)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "host_mode_limit")
	require.Empty(t, doms.writes, "the row must be unchanged")
	require.False(t, dom.WafDetect)
	require.Empty(t, wafModeApplyCalls(m))
}
