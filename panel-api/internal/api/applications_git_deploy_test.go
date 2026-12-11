package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/apps"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

const (
	wantGitDeployDetail = "Apps can't be installed on a domain that deploys from Git: each deploy replaces the site's files. Install the app on another domain or subdomain, or turn Git deployment off for this domain first."
	// The settings are gone, but the site is still served from a release.
	wantGitReleaseDetail = "Apps can't be installed on a domain that deploys from Git: each deploy replaces the site's files. Install the app on another domain or subdomain."
)

// gitAppsRouter is applicationsRouter with the domains' Git settings wired.
func gitAppsRouter(t *testing.T, gitRows map[string]*models.DomainGitRepo, wpRepo *mockWordPressInstallRepo, domainRepo *mockDomainRepo, userRepo *mockUserRepo) (*gin.Engine, *mockAgent) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1")
	v1.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "user1"})
		c.Next()
	})
	registry := apps.New()
	if err := apps.RegisterDefaults(registry); err != nil {
		t.Fatalf("RegisterDefaults: %v", err)
	}
	ag := &mockAgent{}
	RegisterApplicationRoutes(v1, ApplicationHandlerConfig{
		ApplicationInstalls: wpRepo,
		Databases:           &mockDatabaseRepo{},
		DatabaseUsers:       &mockDatabaseUserRepo{},
		DatabaseGrants:      &mockDatabaseGrantRepo{},
		Domains:             domainRepo,
		Users:               userRepo,
		Packages:            &mockPackageRepo{},
		Agent:               ag,
		GitRepos:            &gitTestRepos{rows: gitRows},
		Apps:                registry,
	})
	return r, ag
}

func postWordPressInstall(r *gin.Engine, domainID string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]any{
		"app_type":  "wordpress",
		"domain_id": domainID,
		"params": map[string]any{
			"admin_email":    "admin@example.com",
			"admin_password": "s3cret-pw",
			"site_title":     "Hello",
			"locale":         "en_US",
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/applications", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// wantGitDeployRefusal checks a 422 git_deploy_domain with detail, and that
// nothing reached the agent or the install table (rows before the call: rows).
func wantGitDeployRefusal(t *testing.T, w *httptest.ResponseRecorder, ag *mockAgent, wpRepo *mockWordPressInstallRepo, rows int, detail string) {
	t.Helper()
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("want 422, got %d: %s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["error"] != "git_deploy_domain" || body["detail"] != detail {
		t.Errorf("body = %v", body)
	}
	if ag.callCount != 0 {
		t.Errorf("the agent was called %d times", ag.callCount)
	}
	if len(wpRepo.installs) != rows {
		t.Errorf("an install row was stored (%d rows, want %d)", len(wpRepo.installs), rows)
	}
}

func TestApplications_Create_GitDeployedDomainIsRefused(t *testing.T) {
	wpRepo, domainRepo, userRepo := wpUserAndDomain()
	r, ag := gitAppsRouter(t, map[string]*models.DomainGitRepo{
		"domain1": {DomainID: "domain1", UserID: "user1", RepoURL: "https://git.example.com/a/site.git"},
	}, wpRepo, domainRepo, userRepo)

	wantGitDeployRefusal(t, postWordPressInstall(r, "domain1"), ag, wpRepo, 0, wantGitDeployDetail)
}

// Git settings removed, but the site is still served from the last release.
func TestApplications_Create_DomainServedFromAGitReleaseIsRefused(t *testing.T) {
	wpRepo, domainRepo, userRepo := wpUserAndDomain()
	domainRepo.domains["domain1"].DocRoot = "/home/alice/domains/example.com/current/public"
	r, ag := gitAppsRouter(t, map[string]*models.DomainGitRepo{}, wpRepo, domainRepo, userRepo)

	wantGitDeployRefusal(t, postWordPressInstall(r, "domain1"), ag, wpRepo, 0, wantGitReleaseDetail)
}

// A domain without Git deployment still installs; Git settings a previous
// owner saved don't count (ADR-0178).
func TestApplications_Create_DomainWithoutGitDeployProceeds(t *testing.T) {
	wpRepo, domainRepo, userRepo := wpUserAndDomain()
	domainRepo.domains["domain1"].DocRoot = "/home/alice/domains/example.com/currently/public_html"
	r, _ := gitAppsRouter(t, map[string]*models.DomainGitRepo{
		"domain1": {DomainID: "domain1", UserID: "previous-owner", RepoURL: "https://git.example.com/a/site.git"},
		"domain9": {DomainID: "domain9", UserID: "user1", RepoURL: "https://git.example.com/a/other.git"},
	}, wpRepo, domainRepo, userRepo)

	if w := postWordPressInstall(r, "domain1"); w.Code != http.StatusAccepted {
		t.Fatalf("want 202, got %d: %s", w.Code, w.Body.String())
	}
}

func TestApplications_Clone_OntoAGitDeployedDomainIsRefused(t *testing.T) {
	wpRepo, domainRepo, userRepo := wpUserAndDomain()
	domainRepo.domains["domain2"] = &models.Domain{ID: "domain2", UserID: "user1", Name: "dest.com", DocRoot: "/home/alice/domains/dest.com/public_html"}
	if err := wpRepo.Create(context.Background(), &models.WordPressInstall{ID: "src", UserID: "user1", DomainID: "domain1", AppType: "wordpress", Subdirectory: "blog", DBID: models.DBIDPtr("srcdb")}); err != nil {
		t.Fatal(err)
	}
	r, ag := gitAppsRouter(t, map[string]*models.DomainGitRepo{
		"domain2": {DomainID: "domain2", UserID: "user1", RepoURL: "https://git.example.com/a/dest.git"},
	}, wpRepo, domainRepo, userRepo)

	wantGitDeployRefusal(t, postClone(r, "src", "domain2"), ag, wpRepo, 1, wantGitDeployDetail)
}
