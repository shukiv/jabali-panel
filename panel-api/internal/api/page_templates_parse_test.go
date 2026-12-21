package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// fakePageTemplateRepo records the last upserted content so tests can assert a
// rejected save never reached the store.
type fakePageTemplateRepo struct {
	lastContent  string
	upsertCalled bool
}

func (f *fakePageTemplateRepo) List(context.Context) ([]models.PageTemplate, error) {
	return nil, nil
}
func (f *fakePageTemplateRepo) Get(context.Context, string) (*models.PageTemplate, error) {
	return &models.PageTemplate{}, nil
}
func (f *fakePageTemplateRepo) Upsert(_ context.Context, _, content string) error {
	f.upsertCalled = true
	f.lastContent = content
	return nil
}
func (f *fakePageTemplateRepo) EnsureDefaults(context.Context) (int, error) { return 0, nil }

func newPageTemplatesRouter(repo *fakePageTemplateRepo) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1")
	v1.Use(injectAdminClaims(true))
	api.RegisterPageTemplatesRoutes(v1, api.PageTemplatesHandlerConfig{Repo: repo})
	return r
}

// GH #860: a domain_default_index body that won't parse as a Go template must
// be rejected at save time — not silently accepted and then dropped by the
// agent (which falls back to its built-in default on every new domain).
func TestPageTemplates_RejectsUnparsableDefaultIndex(t *testing.T) {
	repo := &fakePageTemplateRepo{}
	r := newPageTemplatesRouter(repo)

	body := `{"content":"<h1>{{.Domain}}</h1><script>var x={{ oops }}</script>"}`
	req := httptest.NewRequest(http.MethodPatch,
		"/api/v1/admin/settings/page-templates/"+models.PageTemplateDomainDefaultIndex,
		strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	assert.Contains(t, rec.Body.String(), "template_parse_error")
	assert.False(t, repo.upsertCalled, "a broken template must not be persisted")
}

// A valid template with the supported placeholders saves normally.
func TestPageTemplates_AcceptsValidDefaultIndex(t *testing.T) {
	repo := &fakePageTemplateRepo{}
	r := newPageTemplatesRouter(repo)

	body := `{"content":"<h1>{{.Domain}}</h1><p>{{.DocRoot}} {{.Username}}</p>"}`
	req := httptest.NewRequest(http.MethodPatch,
		"/api/v1/admin/settings/page-templates/"+models.PageTemplateDomainDefaultIndex,
		strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusNoContent, rec.Code)
	assert.True(t, repo.upsertCalled)
}

// Error pages are static HTML, not Go templates — a literal {{ }} in one is
// content, not a parse target, and must save without objection.
func TestPageTemplates_ErrorPageAllowsBraces(t *testing.T) {
	repo := &fakePageTemplateRepo{}
	r := newPageTemplatesRouter(repo)

	body := `{"content":"<html><body>404 {{ not a template }}</body></html>"}`
	req := httptest.NewRequest(http.MethodPatch,
		"/api/v1/admin/settings/page-templates/"+models.PageTemplateError404,
		strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusNoContent, rec.Code)
	assert.True(t, repo.upsertCalled)
}

func patchPageTemplate(t *testing.T, r *gin.Engine, key, content string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]string{"content": content})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/admin/settings/page-templates/"+key, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// The bot challenge page is what CrowdSec shows a challenged visitor. A page
// whose {{.CrowdsecChallenge}} is missing, or sits where it cannot run, can
// never be solved, so it is refused at save time.
func TestPageTemplates_RejectsUnusableBotChallenge(t *testing.T) {
	const wantDetail = "Template not saved: the page must contain {{.CrowdsecChallenge}} exactly once, " +
		"outside {{if}}, {{with}} and {{range}}. Details: "
	for name, content := range map[string]string{
		"no token":         "<html><body><h1>Wait</h1></body></html>",
		"token in an if":   "<html><body>{{if .Title}}{{.CrowdsecChallenge}}{{end}}</body></html>",
		"token twice":      "<html><body>{{.CrowdsecChallenge}}{{.CrowdsecChallenge}}</body></html>",
		"token in comment": "<html><body><!-- {{.CrowdsecChallenge}} --></body></html>",
		"syntax error":     "<html><body>{{.CrowdsecChallenge}}{{ oops }}</body></html>",
		"empty":            "",
	} {
		t.Run(name, func(t *testing.T) {
			repo := &fakePageTemplateRepo{}
			rec := patchPageTemplate(t, newPageTemplatesRouter(repo), models.PageTemplateBotChallenge, content)

			assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
			var resp struct {
				Error  string `json:"error"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("response is not JSON: %v: %s", err, rec.Body.String())
			}
			assert.Equal(t, "template_parse_error", resp.Error)
			assert.True(t, strings.HasPrefix(resp.Detail, wantDetail), "detail = %q", resp.Detail)
			assert.Greater(t, len(resp.Detail), len(wantDetail), "the detail must name the reason")
			assert.False(t, repo.upsertCalled, "an unusable challenge page must not be persisted")
		})
	}
}

// A page that keeps the token once in <body> saves, with the other supported
// values anywhere.
func TestPageTemplates_AcceptsValidBotChallenge(t *testing.T) {
	repo := &fakePageTemplateRepo{}
	content := `<html><head><title>{{.Title}}</title>{{.Meta}}</head><body><p lang="{{.Vars.lang}}">Wait</p>{{.CrowdsecChallenge}}</body></html>`
	rec := patchPageTemplate(t, newPageTemplatesRouter(repo), models.PageTemplateBotChallenge, content)

	assert.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.True(t, repo.upsertCalled)
	assert.Equal(t, content, repo.lastContent)
}

// The key is listed with its label, and the built-in page when there is no row.
func TestPageTemplates_ListsBotChallenge(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings/page-templates", nil)
	rec := httptest.NewRecorder()
	newPageTemplatesRouter(&fakePageTemplateRepo{}).ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		Data []struct {
			Key         string `json:"key"`
			Label       string `json:"label"`
			Description string `json:"description"`
			Content     string `json:"content"`
			IsDefault   bool   `json:"is_default"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	for _, row := range resp.Data {
		if row.Key != models.PageTemplateBotChallenge {
			continue
		}
		assert.Equal(t, "Bot challenge page", row.Label)
		assert.Contains(t, row.Description, "{{.CrowdsecChallenge}}")
		assert.Contains(t, row.Description, "CrowdSec 1.8.3")
		assert.True(t, row.IsDefault)
		assert.Equal(t, 1, strings.Count(row.Content, "{{.CrowdsecChallenge}}"))
		return
	}
	t.Fatalf("%s is not in the list", models.PageTemplateBotChallenge)
}
