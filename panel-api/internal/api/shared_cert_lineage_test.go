package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// A shared certificate's lineage is wildcard.<d> for *.<d>; no domain, alias
// or app host may take that name, and no such certificate may be added while
// one does.

type lineageCerts struct {
	repository.SharedCertificateRepository
	rows []models.SharedCertificate
	err  error
}

func (f lineageCerts) ListAll(context.Context) ([]models.SharedCertificate, error) {
	return f.rows, f.err
}

var previewCerts = lineageCerts{rows: []models.SharedCertificate{{Name: "*.preview.host.test"}}}

const reservedName = "wildcard.preview.host.test"

func TestSharedCertLineage_Rename(t *testing.T) {
	run := func(certs repository.SharedCertificateRepository) *httptest.ResponseRecorder {
		gin.SetMode(gin.TestMode)
		h := &domainHandler{cfg: DomainHandlerConfig{
			Domains:          renameTestDomains{d: &models.Domain{ID: "d1", Name: "old.example.org", UserID: "u1"}},
			WebDomainAliases: aliasTestAliases{},
			SharedCerts:      certs,
		}}
		r := gin.New()
		r.Use(func(c *gin.Context) {
			ginctx.SetClaims(c, &auth.AccessClaims{UserID: "admin", IsAdmin: true})
			c.Next()
		})
		r.POST("/domains/:id/rename", h.rename)
		req := httptest.NewRequest(http.MethodPost, "/domains/d1/rename", strings.NewReader(`{"name":"`+reservedName+`"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	if rec := run(previewCerts); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "domain_conflicts_server_certificate") {
		t.Fatalf("want 409 domain_conflicts_server_certificate, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := run(lineageCerts{err: errors.New("db down")}); rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "db_shared_cert_lookup") {
		t.Fatalf("want 500 db_shared_cert_lookup, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestSharedCertLineage_AliasAdd(t *testing.T) {
	dom := &models.Domain{ID: "d1", Name: "example.com", UserID: "u1"}
	mk := func(certs repository.SharedCertificateRepository) *domainAliasHandler {
		return &domainAliasHandler{cfg: DomainAliasHandlerConfig{
			Domains:     aliasTestDomains{names: map[string]*models.Domain{"example.com": dom}},
			Aliases:     aliasTestAliases{},
			SharedCerts: certs,
		}}
	}
	_, status, code, _ := mk(previewCerts).validateAliasHostname(context.Background(), dom, reservedName, false)
	if status != http.StatusConflict || code != "alias_reserved_certificate" {
		t.Fatalf("got %d %q, want 409 alias_reserved_certificate", status, code)
	}
	_, status, code, _ = mk(lineageCerts{err: errors.New("db down")}).validateAliasHostname(context.Background(), dom, reservedName, false)
	if status != http.StatusInternalServerError || code != "db_shared_cert_lookup" {
		t.Fatalf("got %d %q, want 500 db_shared_cert_lookup", status, code)
	}
}

func TestSharedCertLineage_DockerHostname(t *testing.T) {
	h, _, _ := tenantEditHandler(t)
	settings := &fakeSettingsRepo{s: &models.ServerSettings{Hostname: "panel.example.com"}}
	ctx := context.Background()
	wantEditRefused(t, DockerDomainClaimCheck(ctx, aliasHit{host: "x.example.com"}, settings, previewCerts, h.cfg.Domains, reservedName, "u1", true), "domain_conflicts_server_certificate")
	wantEditRefused(t, DockerDomainClaimCheck(ctx, aliasHit{host: "x.example.com"}, settings, lineageCerts{err: errors.New("db down")}, h.cfg.Domains, reservedName, "u1", true), "db_shared_cert_lookup")
}

func TestSharedCertLineage_TenantDockerInstall(t *testing.T) {
	cfg := UserDockerAppHandlerConfig{
		Repo:             &fakeDockerRepo{},
		Catalog:          tenantCatalog(t),
		Users:            &fakeUserRepo{user: &models.User{ID: "u1", Username: uname("alice"), PackageID: uname("p1")}},
		Packages:         &fakePkgRepo{pkg: &models.HostingPackage{ID: "p1", MaxDockerApps: 5}},
		Domains:          &fakeDomainRepo{},
		WebDomainAliases: aliasTestAliases{},
		ServerSettings:   aliasTestSettings{hostname: "panel.host.com"},
		SharedCerts:      previewCerts,
	}
	rec := post(tenantRouter(t, cfg, true), `{"slug":"tdemo","name":"x","domain":"`+reservedName+`"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "domain_conflicts_server_certificate") {
		t.Fatalf("want 409 domain_conflicts_server_certificate, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestSharedCertLineage_RestoreDomainAndAlias(t *testing.T) {
	check := RestoreDomainCheck(rdcDomains{}, rdcAliases{}, rdcSettings{}, rdcShared{rows: previewCerts.rows}, nil, containFake{}, RestoreFromOwnBackup)
	if _, err := check(context.Background(), rdcRow(reservedName), "alice"); err == nil {
		t.Fatal("a restored domain with a reserved name must be refused")
	}
	down := RestoreDomainCheck(rdcDomains{}, rdcAliases{}, rdcSettings{}, rdcShared{err: errors.New("db down")}, nil, containFake{}, RestoreFromOwnBackup)
	if _, err := down(context.Background(), rdcRow("shop.example.com"), "alice"); err == nil {
		t.Fatal("a shared certificate read error must refuse the restored domain")
	}
	alias := RestoreAliasCheck(rdcDomains{}, rdcAliases{}, rdcSettings{}, rdcShared{rows: previewCerts.rows})
	if _, err := alias(context.Background(), &models.Domain{ID: "d1", Name: "example.com", UserID: "u1"}, reservedName); err == nil {
		t.Fatal("a restored alias with a reserved name must be refused")
	}
}

func TestSharedCertLineage_NewSharedCertRefusedWhenDomainHoldsName(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &sslHandler{cfg: SSLHandlerConfig{
		Domains:          aliasTestDomains{names: map[string]*models.Domain{reservedName: {ID: "d9", Name: reservedName}}},
		WebDomainAliases: aliasTestAliases{},
	}}
	c, rec := gin.CreateTestContext(httptest.NewRecorder())
	_ = rec
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	if !h.sharedCertNameClash(c, &models.SharedCertificate{Name: "*.preview.host.test"}) {
		t.Fatal("the certificate must be refused while a domain holds its lineage name")
	}
	if c.Writer.Status() != http.StatusConflict {
		t.Fatalf("status = %d, want 409", c.Writer.Status())
	}
}
