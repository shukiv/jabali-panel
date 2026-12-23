package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	ginctx "git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// containFake is an AccountContainmentRepository holding one user's row, or
// failing every read.
type containFake struct {
	repository.AccountContainmentRepository
	row *models.AccountContainment
	err error
}

func (f containFake) Get(_ context.Context, _ string) (*models.AccountContainment, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.row == nil {
		return nil, repository.ErrNotFound
	}
	return f.row, nil
}

func TestPythonAppControl_RefusedWhileContained(t *testing.T) {
	for name, repo := range map[string]containFake{
		"record": {row: &models.AccountContainment{UserID: "u1", SiteOffline: true}},
	} {
		for _, action := range []string{"start", "restart"} {
			ag := &pyControlFakeAgent{}
			w := controlPythonAppWith(t, ag, action, repo)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"account_contained"`) {
				t.Errorf("%s/%s: want 409 account_contained, got %d %s", name, action, w.Code, w.Body)
			}
			if len(ag.calls) != 0 {
				t.Errorf("%s/%s: a refused app control must not reach the agent", name, action)
			}
		}
	}
	// A read error refuses too, but as an internal error: the account is not
	// known to be contained.
	for _, action := range []string{"start", "restart"} {
		ag := &pyControlFakeAgent{}
		w := controlPythonAppWith(t, ag, action, containFake{err: errors.New("db down")})
		if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "account_contained") || !strings.Contains(w.Body.String(), `"internal"`) {
			t.Errorf("read error/%s: want 500 internal, got %d %s", action, w.Code, w.Body)
		}
		if len(ag.calls) != 0 {
			t.Errorf("read error/%s: a refused app control must not reach the agent", action)
		}
	}
	// stop is never refused, and a free account's start passes.
	if w := controlPythonAppWith(t, &pyControlFakeAgent{}, "stop", containFake{row: &models.AccountContainment{SiteOffline: true}}); w.Code != http.StatusOK {
		t.Errorf("stop while contained: %d %s", w.Code, w.Body)
	}
	if w := controlPythonAppWith(t, &pyControlFakeAgent{}, "start", containFake{}); w.Code != http.StatusOK {
		t.Errorf("start on a free account: %d %s", w.Code, w.Body)
	}
}

func TestDomainPatch_EnableRefusedWhileContained(t *testing.T) {
	cases := map[string]struct {
		repo   containFake
		marker bool
	}{
		"record":     {repo: containFake{row: &models.AccountContainment{UserID: "u1", SiteOffline: true}}},
		"read error": {repo: containFake{err: errors.New("db down")}},
		"marker":     {repo: containFake{}, marker: true},
	}
	for name, tc := range cases {
		wantStatus, wantCode := http.StatusConflict, `"account_contained"`
		if name == "read error" { // refused, but never called "contained"
			wantStatus, wantCode = http.StatusInternalServerError, `"internal"`
		}
		gin.SetMode(gin.TestMode)
		r := gin.New()
		v1 := r.Group("/api/v1")
		v1.Use(func(c *gin.Context) { ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"}); c.Next() })
		drepo := newMockDomainRepo()
		drepo.domains["d1"] = &models.Domain{ID: "d1", UserID: "u1", Name: "x.com", ContainDisabled: tc.marker}
		RegisterDomainRoutes(v1, DomainHandlerConfig{Domains: drepo, ManagedIPs: &fakeManagedIPsForDomain{}, Containments: tc.repo})

		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/domains/d1", bytes.NewBufferString(`{"is_enabled": true}`))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		if w.Code != wantStatus || !strings.Contains(w.Body.String(), wantCode) ||
			(wantStatus != http.StatusConflict && strings.Contains(w.Body.String(), "account_contained")) {
			t.Errorf("%s: want %d %s, got %d %s", name, wantStatus, wantCode, w.Code, w.Body)
		}
		if drepo.domains["d1"].IsEnabled {
			t.Errorf("%s: the domain must stay disabled", name)
		}
	}
}

func TestCreateDomainOp_RefusedWhileContained(t *testing.T) {
	uname := "alice"
	owner := &models.User{ID: "u1", Username: &uname}
	for name, repo := range map[string]containFake{
		"record":     {row: &models.AccountContainment{UserID: "u1", SiteOffline: true}},
		"read error": {err: errors.New("db down")},
	} {
		wantStatus, wantCode := http.StatusConflict, "account_contained"
		if name == "read error" { // refused, but never called "contained"
			wantStatus, wantCode = http.StatusInternalServerError, "internal"
		}
		dom := newDCDomains()
		h := &domainHandler{cfg: DomainHandlerConfig{Users: newAbUsers(owner), Domains: dom, Containments: repo}}
		_, oerr := createDomainOp(context.Background(), h, createDomainInput{
			OwnerID: owner.ID, Name: "shop.example.com",
			MailProvider: models.MailProviderNone, SSLMode: models.SSLModeNone, SkipInlineSSL: true,
		})
		if oerr == nil || oerr.Status != wantStatus || oerr.Code != wantCode {
			t.Fatalf("%s: want %d %s, got %+v", name, wantStatus, wantCode, oerr)
		}
		if len(dom.created) != 0 {
			t.Fatalf("%s: no domain may be stored", name)
		}
	}
}

// controlPythonAppWith is controlPythonApp with a containment reader wired.
func controlPythonAppWith(t *testing.T, ag *pyControlFakeAgent, action string, repo containFake) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	port := 20017
	h := &pythonAppHandler{cfg: PythonAppHandlerConfig{
		Apps:         &pyDeleteFakeApps{app: &models.PythonApp{ID: "app1", UserID: "u1", DomainID: "dom1", LoopbackPort: &port}, order: &pyDeleteOrder{}},
		Agent:        ag,
		Containments: repo,
	}}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/python-apps/app1/control", bytes.NewBufferString(`{"action":"`+action+`"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = gin.Params{{Key: "id", Value: "app1"}}
	ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
	h.control(c)
	return w
}
