package api

import (
	"context"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func TestValidateNginxRules_AliasTargetSyntaxRefused(t *testing.T) {
	for _, typ := range []string{"static_alias", "media_alias"} {
		for _, bad := range []string{"/home/u/a'b/", "/home/u/a\"b/", "/home/u/a$b/", "/home/u/a\\b/", "/home/u/a#b/"} {
			err := validateNginxRules(models.NginxRules{{Type: typ, Path: "/s", Target: bad}})
			if err == nil {
				t.Errorf("%s %q accepted", typ, bad)
			}
		}
		if err := validateNginxRules(models.NginxRules{{Type: typ, Path: "/s", Target: "/home/u/app/static/"}}); err != nil {
			t.Errorf("%s valid target refused: %v", typ, err)
		}
	}
}

type appRootUsers struct{ repository.UserRepository }

func (appRootUsers) FindByID(context.Context, string) (*models.User, error) {
	name := "u"
	return &models.User{Username: &name}, nil
}

func TestCreate_AppRootWithNginxSyntaxIsRefused(t *testing.T) {
	for _, runtime := range []string{"python", "node"} {
		for _, root := range []string{"my app", "a;b", "a'b", "a$b", "a{b"} {
			apps := &createFakeApps{}
			domains := &staticFakeDomains{domain: &models.Domain{ID: "dom1", UserID: "u1"}}
			h := &pythonAppHandler{cfg: PythonAppHandlerConfig{Settings: appsOn(), Apps: apps, Domains: domains, Users: appRootUsers{}}}
			body := nodeCreateBody(func(b map[string]any) { b["app_root"] = root })
			if runtime == "python" {
				body = map[string]any{"domain_id": "dom1", "name": "api", "app_root": root, "python_version": "3.12", "entrypoint": "app:app"}
			}
			c, w := createCtx(t, body)
			h.create(c)
			if w.Code != 400 || errorOf(t, w) != "invalid_app_root" {
				t.Errorf("%s %q: status %d error %q, want 400 invalid_app_root", runtime, root, w.Code, errorOf(t, w))
			}
			if apps.created != nil || len(domains.domain.NginxRules) != 0 {
				t.Errorf("%s %q: state changed by a refused create", runtime, root)
			}
		}
	}
}

func TestCreate_PlainAppRootStillCreated(t *testing.T) {
	apps := &createFakeApps{}
	domains := &staticFakeDomains{domain: &models.Domain{ID: "dom1", UserID: "u1"}}
	h := &pythonAppHandler{cfg: PythonAppHandlerConfig{Settings: appsOn(), Apps: apps, Domains: domains, Users: appRootUsers{}}}
	c, w := createCtx(t, nodeCreateBody(func(b map[string]any) { b["app_root"] = "myapp" }))
	h.create(c)
	if w.Code != 201 || apps.created == nil || apps.created.AppRoot != "/home/u/myapp" {
		t.Fatalf("status %d body %s created %+v", w.Code, w.Body, apps.created)
	}
}

func TestPutStatic_UnsafeStoredAppRootIsRefused(t *testing.T) {
	apps := &staticFakeApps{app: &models.PythonApp{ID: "app1", UserID: "u1", DomainID: "dom1", AppRoot: "/home/u/a;b", BaseURI: "/"}}
	domains := &staticFakeDomains{domain: &models.Domain{ID: "dom1"}}
	h := &pythonAppHandler{cfg: PythonAppHandlerConfig{Apps: apps, Domains: domains}}

	c, w := putStaticCtx(t, "app1", map[string]any{"static_url": "/static", "static_root": "public"})
	h.putStatic(c)
	if w.Code != 400 || errorOf(t, w) != "invalid_app_root" {
		t.Fatalf("status %d error %q, want 400 invalid_app_root", w.Code, errorOf(t, w))
	}
	if apps.app.StaticURL != "" || apps.app.StaticRoot != "" || len(domains.domain.NginxRules) != 0 {
		t.Fatalf("state changed: app %+v rules %+v", apps.app, domains.domain.NginxRules)
	}

	c, w = putStaticCtx(t, "app1", map[string]any{"static_url": "", "static_root": ""})
	h.putStatic(c)
	if w.Code != 200 {
		t.Fatalf("clearing the split: status %d body %s", w.Code, w.Body)
	}
}
