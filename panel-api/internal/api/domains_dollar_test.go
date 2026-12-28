package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// nginx expands $name inside a quoted string, and a variable lives for the
// whole config, so a $ in tenant text can name one another site defines.

func TestValidateRedirectURL_RefusesDollar(t *testing.T) {
	if err := ValidateRedirectURL("https://example.net/$x"); err == nil ||
		!strings.Contains(err.Error(), "must not contain $ (write it as %24; to carry the rest of the path or the query string over, use the redirect's wildcard or keep-query option)") {
		t.Fatalf("got %v", err)
	}
	if err := ValidateRedirectURL("https://example.net/%24x"); err != nil {
		t.Fatalf("%%24 refused: %v", err)
	}
	if err := validatePageRedirectDestination("https://example.net/a$b"); err == nil {
		t.Fatal("page redirect URL with $ accepted")
	}
}

func TestDomainPatch_RedirectAllToRefusesDollar(t *testing.T) {
	dom := &models.Domain{ID: "d1", UserID: "u1", Name: "x.com"}
	r, repo := buildSafeOptionsRouter(&auth.AccessClaims{UserID: "u1"}, false, dom)
	if code := patchNginxRules(t, r, `{"redirect_all_to":"https://e.net/$jabali_rq"}`); code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", code)
	}
	if repo.domains["d1"].RedirectAllTo != nil {
		t.Errorf("stored %q", *repo.domains["d1"].RedirectAllTo)
	}
	if code := patchNginxRules(t, r, `{"redirect_all_to":"https://e.net/%24jabali_rq"}`); code != http.StatusOK {
		t.Fatalf("encoded form: status %d", code)
	}
}

func TestRestoreDomainCheck_DropsRedirectAllToWithDollar(t *testing.T) {
	row := rdcRow("shop.org")
	row.RedirectAllTo = strp("https://e.net/a$b")
	row.RedirectAllType = strp("301")
	w, err := webCheck(RestoreFromUpload, nil)(context.Background(), row, "alice")
	if err != nil || row.RedirectAllTo != nil || len(w) == 0 {
		t.Fatalf("warnings %v err %v to %v", w, err, row.RedirectAllTo)
	}
}

func TestPutEnvVars_RefusesDollar(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := newMockDomainRepo()
	repo.domains["d1"] = &models.Domain{ID: "d1", UserID: "u1", Name: "x.com"}
	r := gin.New()
	v1 := r.Group("/api/v1")
	v1.Use(func(c *gin.Context) { ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"}); c.Next() })
	RegisterDomainEnvVarsRoutes(v1, DomainEnvVarsHandlerConfig{Domains: repo})
	put := func(body string) int {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/domains/d1/env-vars", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		return w.Code
	}
	if code := put(`{"env_vars":[{"key":"APP_X","value":"a$b"}]}`); code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", code)
	}
	if code := put(`{"env_vars":[{"key":"APP_X","value":"ab"}]}`); code != http.StatusOK {
		t.Fatalf("plain value: status %d", code)
	}
}

func TestRestoreWebCheck_DropsEnvVarWithDollar(t *testing.T) {
	row := rdcRow("shop.org")
	row.EnvVars = models.DomainEnvVars{{Key: "APP_A", Value: "a$b"}, {Key: "APP_B", Value: "ok"}}
	w, err := webCheck(RestoreFromUpload, nil)(context.Background(), row, "alice")
	if err != nil || len(row.EnvVars) != 1 || row.EnvVars[0].Key != "APP_B" {
		t.Fatalf("env vars %+v err %v", row.EnvVars, err)
	}
	if !strings.Contains(strings.Join(w, "\n"), "may not contain $") {
		t.Errorf("no warning: %v", w)
	}
}

func TestValidateNginxDirectivesTenant_RefusesDollar(t *testing.T) {
	if msg := ValidateNginxDirectivesTenant(`add_header X-A "$host";`); msg != "advanced directives may not contain $" {
		t.Fatalf("got %q", msg)
	}
	if msg := ValidateNginxDirectivesTenant(`add_header X-A "host";`); msg != "" {
		t.Fatalf("plain refused: %q", msg)
	}
}

func TestValidateTenantNginxRules_Dollar(t *testing.T) {
	hdr := func(v string) models.NginxRules {
		return models.NginxRules{{Type: "custom_header", Name: "X-Robots-Tag", Value: v}}
	}
	rwf := func(pattern, rep, flag string) models.NginxRules {
		return models.NginxRules{{Type: "rewrite", Pattern: pattern, Replacement: rep, Flag: flag}}
	}
	rw := func(pattern, rep string) models.NginxRules { return rwf(pattern, rep, "last") }
	for _, tc := range []struct {
		name  string
		rules models.NginxRules
		ok    bool
	}{
		{"header plain", hdr("noindex"), true},
		{"header with $", hdr("v$x"), false},
		// A tenant's internal rewrite may use $1–$9 only in the query string;
		// a redirect may use them anywhere.
		{"capture in query", rw("^/a/(.*)$", "/x?p=$1"), true},
		{"capture in path, redirect", rwf("^/a/(.*)$", "/x/$1", "redirect"), true},
		{"capture in path, permanent", rwf("^/a/(.*)$", "/x/$1", "permanent"), true},
		{"capture in path, internal", rw("^/a/(.*)$", "/x/$1"), false},
		{"args", rw("^/a$", "/x?$args"), false},
		{"host and scheme", rw("^/a$", "/x/$host/$scheme"), false},
		{"panel variable", rw("^/a$", "/x/$jabali_rq"), false},
		{"longer name wins", rw("^/a$", "/x/$urix"), false},
		{"bare dollar", rw("^/a$", "$"), false},
		{"two digit capture", rw("^/a/(.*)$", "/x/$10"), false},
		{"braced name", rw("^/a$", "/x/${args}"), false},
		{"named group", rw("^/(?<n>.*)$", "/x"), false},
		{"python named group", rw("^/(?P<n>.*)$", "/x"), false},
		{"quoted named group", rw("^/(?'n'.*)$", "/x"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateTenantNginxRules(tc.rules)
			if tc.ok && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("accepted")
			}
		})
	}
	// Admin rules keep both.
	if err := validateNginxRules(hdr("$request_id")); err != nil {
		t.Errorf("admin header with $: %v", err)
	}
	if err := validateNginxRules(rw("^/(?<n>.*)$", "/x/$n")); err != nil {
		t.Errorf("admin named group: %v", err)
	}
}

// A lookbehind opens with (?< too but defines no variable; only a named group
// does. (validateRewritePattern still rejects lookbehind on its own.)
func TestTenantRewriteDollarProblem_LookbehindIsNotANamedGroup(t *testing.T) {
	for _, p := range []string{"^/(?<=a)b", "^/x(?<!y)z"} {
		if err := tenantRewriteDollarProblem(p, "/x"); err != nil {
			t.Errorf("%s refused: %v", p, err)
		}
	}
	for _, p := range []string{"^/(?<n>.*)$", "^/(?P<n>.*)$", "^/(?'n'.*)$", "^/(?<=a)(?<_n>b)"} {
		if err := tenantRewriteDollarProblem(p, "/x"); err == nil {
			t.Errorf("%s accepted", p)
		}
	}
}
