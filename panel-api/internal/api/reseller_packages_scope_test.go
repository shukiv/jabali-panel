package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

// Reseller packages P1b: the automation API, the default-package setting and
// the reseller routes never hand out, or tell about, a reseller's own package.

const (
	scopeResellerID = "01SCOPERESELLER00000000000"
	scopeOwnedPkg   = "01SCOPEOWNEDPKG00000000000"
	scopeAdminPkg   = "01SCOPEADMINPKG00000000000"
)

func scopeStr(s string) *string { return &s }

func scopePackages() *abPackages {
	return &abPackages{rows: map[string]*models.HostingPackage{
		scopeAdminPkg: {ID: scopeAdminPkg, Name: "Tier 1", DiskQuotaMB: 100, BandwidthQuotaMB: 200},
		scopeOwnedPkg: {ID: scopeOwnedPkg, Name: "Zipora Small", DiskQuotaMB: 50, BandwidthQuotaMB: 70,
			OwnerResellerID: scopeStr(scopeResellerID), BasePackageID: scopeStr(scopeAdminPkg)},
	}}
}

func scopeUsers() *abUsers {
	return newAbUsers(
		&models.User{ID: scopeResellerID, Username: scopeStr("zipora"), IsReseller: true},
		&models.User{ID: "plain", Username: scopeStr("solo"), Email: "solo@example.com"},
		&models.User{ID: "customer", Username: scopeStr("web1"), Email: "web1@example.com",
			ParentUserID: scopeStr(scopeResellerID), PackageID: scopeStr(scopeOwnedPkg)},
	)
}

func TestAutomationPackagesList_OmitsResellerPackages(t *testing.T) {
	cfg := billingCfg(scopeUsers())
	cfg.Packages = scopePackages()
	tok := billingTok("read:packages")
	w := abReq(abRouter(cfg, tok), http.MethodGet, "/packages", "", tok)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	body := decodeBody(t, w)
	require.EqualValues(t, 1, body["total"])
	rows := body["data"].([]any)
	require.Len(t, rows, 1)
	require.Equal(t, scopeAdminPkg, rows[0].(map[string]any)["id"])
}

// The usage report is each account's own quota, not a package list: a
// customer on a reseller's own package still gets that package's limits.
func TestAutomationUsage_StillSeesACustomersResellerPackage(t *testing.T) {
	cfg := billingCfg(scopeUsers())
	cfg.Packages = scopePackages()
	cfg.DiskSnapshots = &abSnapshots{rows: map[string]*models.DiskUsageSnapshot{}}
	tok := billingTok("read:users")
	w := abReq(abRouter(cfg, tok), http.MethodGet, "/usage", "", tok)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body struct {
		Data []struct {
			UserID    string `json:"user_id"`
			DiskQuota uint64 `json:"disk_quota_mb"`
			BWQuota   uint64 `json:"bw_quota_mb"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	for _, row := range body.Data {
		if row.UserID == "customer" {
			require.EqualValues(t, 50, row.DiskQuota)
			require.EqualValues(t, 70, row.BWQuota)
			return
		}
	}
	t.Fatalf("no usage row for the customer: %s", w.Body.String())
}

func TestAutomationUserPackage_AnotherResellersPackageIsRefused(t *testing.T) {
	users := scopeUsers()
	cfg := billingCfg(users)
	cfg.Packages = scopePackages()

	body := `{"package_id":"` + scopeOwnedPkg + `"}`
	w := abReq(abRouterWithBody(cfg, billingTok(), body), http.MethodPut, "/users/plain/package", body, billingTok())
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `\"Zipora Small\"`)
	require.Contains(t, w.Body.String(), `\"zipora\"`)
	require.NotContains(t, w.Body.String(), scopeResellerID)
	require.Nil(t, users.rows["plain"].PackageID, "the account's package is untouched")
}

func TestAutomationUserCreate_AResellersPackageIsRefused(t *testing.T) {
	users := scopeUsers()
	cfg := billingCfg(users)
	cfg.Packages = scopePackages()

	body := `{"email":"new@example.com","username":"newacct","password":"long-enough-password","package_id":"` + scopeOwnedPkg + `"}`
	w := abReq(abRouterWithBody(cfg, billingTok(), body), http.MethodPost, "/users", body, billingTok())
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `\"zipora\"`)
	require.Empty(t, users.created, "no account was created")
}

type scopeSettingsPackages struct{ pkgs *abPackages }

func (f scopeSettingsPackages) FindByID(ctx context.Context, id string) (*models.HostingPackage, error) {
	return f.pkgs.FindByID(ctx, id)
}

func TestServerSettingsPatch_DefaultPackageRefusesAResellerPackage(t *testing.T) {
	old := "01OLDPKG000000000000000000"
	repo := &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1, SSHPort: 22, DefaultPackageID: &old}}
	pkgs := scopeSettingsPackages{pkgs: scopePackages()}

	require.Equal(t, http.StatusUnprocessableEntity, defaultPackagePatch(t, repo, pkgs, scopeOwnedPkg))
	require.Equal(t, old, *repo.getResult.DefaultPackageID, "the setting is unchanged")

	require.Equal(t, http.StatusOK, defaultPackagePatch(t, repo, pkgs, scopeAdminPkg))
	require.Equal(t, scopeAdminPkg, *repo.getResult.DefaultPackageID)
}

// A reseller that names another reseller's package gets the same answer as
// for any package it may not use, with no detail: the full message names the
// other reseller and its package.
func TestResellerRoutes_AnotherResellersPackageTellsNothing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	writeResellerUserError(c, &userops.PackageOwnerMismatchError{Package: "Zipora Small", Reseller: `"zipora"`})

	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, map[string]any{"error": "package_not_allowed"}, body)

	// The users trigger's translated error gets the same answer.
	rec = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(rec)
	writeResellerUserError(c, repository.ErrPackageOwnerMismatch)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.NotContains(t, rec.Body.String(), "detail")
}
