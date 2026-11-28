package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

type xmlrpcAgent struct{ calls []map[string]string }

func (a *xmlrpcAgent) Call(_ context.Context, cmd string, params any) (json.RawMessage, error) {
	p := params.(map[string]string)
	p["cmd"] = cmd
	a.calls = append(a.calls, p)
	return json.Marshal(map[string]bool{"blocked": p["action"] == "block"})
}

func newXmlrpcRouter(ag *xmlrpcAgent, isAdmin bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1", IsAdmin: isAdmin})
		c.Next()
	})
	domains := &botExclDomains{byID: map[string]*models.Domain{"d1": {ID: "d1", Name: "shop.example", UserID: "u1"}}}
	RegisterDomainXmlrpcRoutes(r.Group(""), DomainXmlrpcConfig{Domains: domains, Agent: ag})
	return r
}

func TestDomainXmlrpc_AdminOnly(t *testing.T) {
	ag := &xmlrpcAgent{}
	r := newXmlrpcRouter(ag, false) // the domain's owner, not an admin
	for _, m := range []string{http.MethodGet, http.MethodPut} {
		if rec := doReq(t, r, m, "/domains/d1/xmlrpc", `{"blocked":true}`); rec.Code != http.StatusForbidden {
			t.Errorf("%s as owner = %d, want 403", m, rec.Code)
		}
	}
	if len(ag.calls) != 0 {
		t.Fatalf("a non-admin reached the agent: %v", ag.calls)
	}
}

func TestDomainXmlrpc_GetAndSet(t *testing.T) {
	ag := &xmlrpcAgent{}
	r := newXmlrpcRouter(ag, true)

	for _, tc := range []struct {
		method, body, action string
		blocked              bool
	}{
		{http.MethodGet, "", "status", false},
		{http.MethodPut, `{"blocked":true}`, "block", true},
		{http.MethodPut, `{"blocked":false}`, "allow", false},
	} {
		rec := doReq(t, r, tc.method, "/domains/d1/xmlrpc", tc.body)
		var got domainXmlrpcResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &got)
		if rec.Code != http.StatusOK || got.Blocked != tc.blocked || got.DomainName != "shop.example" {
			t.Fatalf("%s %s = %d %s", tc.method, tc.body, rec.Code, rec.Body.String())
		}
		last := ag.calls[len(ag.calls)-1]
		if last["cmd"] != "domain.xmlrpc_block" || last["domain"] != "shop.example" || last["action"] != tc.action {
			t.Fatalf("agent call = %v, want domain.xmlrpc_block shop.example %s", last, tc.action)
		}
	}
}

func TestDomainXmlrpc_BadRequests(t *testing.T) {
	ag := &xmlrpcAgent{}
	r := newXmlrpcRouter(ag, true)
	for _, body := range []string{``, `{}`, `{"blocked":"yes"}`} {
		if rec := doReq(t, r, http.MethodPut, "/domains/d1/xmlrpc", body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("PUT %q = %d, want 422", body, rec.Code)
		}
	}
	if rec := doReq(t, r, http.MethodGet, "/domains/nope/xmlrpc", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown domain = %d, want 404", rec.Code)
	}
	if len(ag.calls) != 0 {
		t.Fatalf("a bad request reached the agent: %v", ag.calls)
	}
}
