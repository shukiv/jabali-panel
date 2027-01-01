package api

// GH #878: per-app static-asset split — validation + the PUT /static
// attach/replace/clear lifecycle against the domain's nginx rules.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	ginctx "git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func TestValidateStaticSplit(t *testing.T) {
	cases := []struct {
		name, url, root string
		wantErr         bool
	}{
		{"both empty ok", "", "", false},
		{"passenger public", "/static", "public", false},
		{"django style", "/static/", "staticfiles", false},
		{"nested", "/assets", "app/static/dist", false},
		{"url only", "/static", "", true},
		{"root only", "", "public", true},
		{"url no leading slash", "static", "public", true},
		{"url traversal", "/../etc", "public", true},
		{"url dotdot segment", "/a/../b", "public", true},
		{"root traversal", "/static", "../../etc", true},
		{"root absolute", "/static", "/etc", true},
		{"url space", "/sta tic", "public", true},
		{"url semicolon", "/static;", "public", true},
		{"root brace", "/static", "pub{lic}", true},
		{"url bare slash", "/", "public", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateStaticSplit(tc.url, tc.root)
			if (err != nil) != tc.wantErr {
				t.Errorf("validateStaticSplit(%q, %q) err = %v, wantErr %v", tc.url, tc.root, err, tc.wantErr)
			}
		})
	}
}

type staticFakeApps struct {
	repository.PythonAppRepository
	app *models.PythonApp
}

func (f *staticFakeApps) FindByID(_ context.Context, id string) (*models.PythonApp, error) {
	return f.app, nil
}
func (f *staticFakeApps) Update(_ context.Context, app *models.PythonApp) error {
	f.app = app
	return nil
}

type staticFakeDomains struct {
	repository.DomainRepository
	domain *models.Domain
}

func (f *staticFakeDomains) FindByID(_ context.Context, id string) (*models.Domain, error) {
	return f.domain, nil
}
func (f *staticFakeDomains) Update(_ context.Context, d *models.Domain) error {
	f.domain = d
	return nil
}

func putStaticCtx(t *testing.T, appID string, body map[string]any) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	b, _ := json.Marshal(body)
	c.Request = httptest.NewRequest("PUT", "/python-apps/"+appID+"/static", bytes.NewReader(b))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = gin.Params{{Key: "id", Value: appID}}
	ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
	return c, w
}

func staticRulesOf(d *models.Domain) []models.NginxRule {
	var out []models.NginxRule
	for _, r := range d.NginxRules {
		if r.Type == "static_alias" {
			out = append(out, r)
		}
	}
	return out
}

func TestPutStatic_AttachReplaceClear(t *testing.T) {
	port := 21000
	apps := &staticFakeApps{app: &models.PythonApp{
		ID: "app1", UserID: "u1", DomainID: "dom1",
		AppRoot: "/home/u1/myapp", BaseURI: "/", LoopbackPort: &port,
	}}
	ws := true
	domains := &staticFakeDomains{domain: &models.Domain{
		ID: "dom1", UserID: "u1",
		NginxRules: models.NginxRules{
			{Type: "proxy_pass", Path: "/", Target: "http://127.0.0.1:21000", Websocket: &ws},
		},
	}}
	users := chownUsersRepo{byID: map[string]*models.User{"u1": {Username: rsp("u1")}}}
	h := &pythonAppHandler{cfg: PythonAppHandlerConfig{Apps: apps, Domains: domains, Users: users}}

	// Attach: /static -> public/
	c, w := putStaticCtx(t, "app1", map[string]any{"static_url": "/static", "static_root": "public"})
	h.putStatic(c)
	if w.Code != 200 {
		t.Fatalf("attach status = %d, body %s", w.Code, w.Body.String())
	}
	got := staticRulesOf(domains.domain)
	if len(got) != 1 || got[0].Path != "/static" || got[0].Target != "/home/u1/myapp/public/" {
		t.Fatalf("after attach rules = %+v", got)
	}
	if apps.app.StaticURL != "/static" || apps.app.StaticRoot != "public" {
		t.Fatalf("app not persisted: %+v", apps.app)
	}

	// Replace: /assets -> dist/ — the old /static location must go away.
	c, w = putStaticCtx(t, "app1", map[string]any{"static_url": "/assets", "static_root": "dist"})
	h.putStatic(c)
	if w.Code != 200 {
		t.Fatalf("replace status = %d", w.Code)
	}
	got = staticRulesOf(domains.domain)
	if len(got) != 1 || got[0].Path != "/assets" || got[0].Target != "/home/u1/myapp/dist/" {
		t.Fatalf("after replace rules = %+v", got)
	}

	// Clear: both empty — static_alias gone, proxy_pass survives.
	c, w = putStaticCtx(t, "app1", map[string]any{"static_url": "", "static_root": ""})
	h.putStatic(c)
	if w.Code != 200 {
		t.Fatalf("clear status = %d", w.Code)
	}
	if got = staticRulesOf(domains.domain); len(got) != 0 {
		t.Fatalf("after clear static rules = %+v", got)
	}
	proxies := 0
	for _, r := range domains.domain.NginxRules {
		if r.Type == "proxy_pass" {
			proxies++
		}
	}
	if proxies != 1 {
		t.Fatalf("proxy_pass count = %d, want 1", proxies)
	}
}

func TestPutStatic_RejectsInvalid(t *testing.T) {
	apps := &staticFakeApps{app: &models.PythonApp{ID: "app1", UserID: "u1", DomainID: "dom1", AppRoot: "/home/u1/myapp", BaseURI: "/"}}
	h := &pythonAppHandler{cfg: PythonAppHandlerConfig{Apps: apps, Domains: &staticFakeDomains{domain: &models.Domain{ID: "dom1"}}}}
	c, w := putStaticCtx(t, "app1", map[string]any{"static_url": "/static", "static_root": "../../etc"})
	h.putStatic(c)
	if w.Code != 400 {
		t.Fatalf("status = %d, want 400", w.Code)
	}
	var body struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body.Error != "invalid_static" {
		t.Errorf("error = %q, want invalid_static", body.Error)
	}
}

func TestPutStatic_ForbidsOtherUsersApp(t *testing.T) {
	apps := &staticFakeApps{app: &models.PythonApp{ID: "app1", UserID: "someone-else", DomainID: "dom1", AppRoot: "/home/x/app", BaseURI: "/"}}
	h := &pythonAppHandler{cfg: PythonAppHandlerConfig{Apps: apps}}
	c, w := putStaticCtx(t, "app1", map[string]any{"static_url": "/static", "static_root": "public"})
	h.putStatic(c)
	if w.Code != 404 {
		t.Fatalf("status = %d, want 404", w.Code)
	}
}

func TestCreateApp_HidesAnotherAccountsDomain(t *testing.T) {
	h := &pythonAppHandler{cfg: PythonAppHandlerConfig{
		Domains: &staticFakeDomains{domain: &models.Domain{ID: "dom2", UserID: "u2"}},
	}}
	c, w := putStaticCtx(t, "", map[string]any{})
	h.createApp(c, &auth.AccessClaims{UserID: "u1"}, &createPythonAppRequest{DomainID: "dom2"}, nil)
	if w.Code != 404 || w.Body.String() != `{"error":"domain_not_found"}` {
		t.Fatalf("got %d %s, want 404 domain_not_found", w.Code, w.Body.String())
	}
}

func TestPutStatic_AppRootOutsideDomainHome(t *testing.T) {
	apps := &staticFakeApps{app: &models.PythonApp{ID: "app1", UserID: "u1", DomainID: "dom1", AppRoot: "/home/alice/app", BaseURI: "/"}}
	domains := &staticFakeDomains{domain: &models.Domain{ID: "dom1", UserID: "u1"}}
	users := chownUsersRepo{byID: map[string]*models.User{"u1": {Username: rsp("bob")}}}
	h := &pythonAppHandler{cfg: PythonAppHandlerConfig{Apps: apps, Domains: domains, Users: users}}
	c, w := putStaticCtx(t, "app1", map[string]any{"media_url": "/media", "media_root": "uploads"})
	h.putStatic(c)
	if w.Code != 400 || errorOf(t, w) != "app_root_outside_home" || len(domains.domain.NginxRules) != 0 || apps.app.MediaRoot != "" {
		t.Fatalf("status %d body %s, rules %+v", w.Code, w.Body, domains.domain.NginxRules)
	}
}

func TestPutStatic_AliasHome(t *testing.T) {
	for _, tc := range []struct {
		root   string
		status int
		target string
	}{
		{"/home/bob", 200, "/home/bob/public/"},
		{"/home/bob2", 400, ""},
		{"/home/bob/", 200, "/home/bob/public/"},
		{"/home/bob/x", 200, "/home/bob/x/public/"},
	} {
		port := 21000
		apps := &staticFakeApps{app: &models.PythonApp{ID: "app1", UserID: "u1", DomainID: "dom1", AppRoot: tc.root, BaseURI: "/", LoopbackPort: &port}}
		domains := &staticFakeDomains{domain: &models.Domain{ID: "dom1", UserID: "u1"}}
		users := chownUsersRepo{byID: map[string]*models.User{"u1": {Username: rsp("bob")}}}
		h := &pythonAppHandler{cfg: PythonAppHandlerConfig{Apps: apps, Domains: domains, Users: users}}
		c, w := putStaticCtx(t, "app1", map[string]any{"static_url": "/static", "static_root": "public"})
		h.putStatic(c)
		if w.Code != tc.status {
			t.Errorf("%s: status %d, want %d", tc.root, w.Code, tc.status)
		}
		rules := domains.domain.NginxRules
		if tc.status == 400 {
			if len(rules) != 0 || errorOf(t, w) != "app_root_outside_home" {
				t.Errorf("%s: body %s, rules %+v", tc.root, w.Body, rules)
			}
		} else if len(rules) != 2 || rules[1].Target != tc.target {
			t.Errorf("%s: rules %+v, want alias %s", tc.root, rules, tc.target)
		}
	}
}
