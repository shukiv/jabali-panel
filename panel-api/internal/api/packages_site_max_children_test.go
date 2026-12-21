package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// createPackageRaw posts a package create and returns the recorder (no 201 check).
func createPackageRaw(t *testing.T, h *packageHandler, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/packages", bytes.NewReader([]byte(body)))
	c.Request.Header.Set("Content-Type", "application/json")
	h.create(c)
	return rec
}

// copyingPkgRepo returns a copy from FindByID, as the real repository does, so a
// refused edit cannot leak into the stored row through a shared pointer.
type copyingPkgRepo struct{ *mockPackageRepo }

func (r copyingPkgRepo) FindByID(ctx context.Context, id string) (*models.HostingPackage, error) {
	p, err := r.mockPackageRepo.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	c := *p
	return &c, nil
}

// Update stores the row, as the real repository does (the shared mock drops it).
func (r copyingPkgRepo) Update(_ context.Context, p *models.HostingPackage) error {
	c := *p
	r.packages[p.ID] = &c
	return nil
}

func (r copyingPkgRepo) UpdateWithResync(ctx context.Context, p *models.HostingPackage, _ repository.PackageResyncFunc, _ []string) ([]repository.DerivedChange, error) {
	return nil, r.Update(ctx, p)
}

// GH #2680: fpm_site_max_children is 0 (the default rule) or 1..the account cap,
// checked on create (after the cap default) and on update against the merged row.
func TestPackageSiteMaxChildrenBounds(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("create refuses a site cap above the account cap with a code", func(t *testing.T) {
		h := &packageHandler{cfg: PackageHandlerConfig{Repo: &mockPackageRepo{}}}
		rec := createPackageRaw(t, h, `{"name":"p","fpm_max_children_cap":20,"fpm_site_max_children":21}`)
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "fpm_site_max_children_out_of_range")
	})

	t.Run("create with the default cap (20) refuses 21", func(t *testing.T) {
		h := &packageHandler{cfg: PackageHandlerConfig{Repo: &mockPackageRepo{}}}
		rec := createPackageRaw(t, h, `{"name":"p","fpm_site_max_children":21}`)
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	})

	t.Run("create accepts 0 and an in-range value", func(t *testing.T) {
		h := &packageHandler{cfg: PackageHandlerConfig{Repo: &mockPackageRepo{}}}
		got := createPackageForTest(t, h, `{"name":"p","fpm_max_children_cap":50,"fpm_site_max_children":50}`)
		require.EqualValues(t, 50, got["fpm_site_max_children"])
		got = createPackageForTest(t, h, `{"name":"q"}`)
		require.EqualValues(t, 0, got["fpm_site_max_children"])
	})

	t.Run("update checks the merged row: lowering the account cap below a site value is refused", func(t *testing.T) {
		repo := &mockPackageRepo{packages: map[string]*models.HostingPackage{
			"p1": {ID: "p1", Name: "p", FpmMaxChildrenCap: 20, FpmSiteMaxChildren: 15, RedisKeysPerCall: models.RedisKeysPerCallDefault},
		}}
		h := &packageHandler{cfg: PackageHandlerConfig{Repo: copyingPkgRepo{repo}}}
		rec := updatePackageForTest(t, h, "p1", `{"fpm_max_children_cap":10}`)
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "fpm_site_max_children_out_of_range")
		require.Equal(t, uint32(20), repo.packages["p1"].FpmMaxChildrenCap, "a refused edit must not be stored")
	})

	t.Run("update refuses a value above the cap and stores an in-range one", func(t *testing.T) {
		repo := &mockPackageRepo{packages: map[string]*models.HostingPackage{
			"p1": {ID: "p1", Name: "p", FpmMaxChildrenCap: 20, RedisKeysPerCall: models.RedisKeysPerCallDefault},
		}}
		h := &packageHandler{cfg: PackageHandlerConfig{Repo: copyingPkgRepo{repo}}}
		rec := updatePackageForTest(t, h, "p1", `{"fpm_site_max_children":25}`)
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Zero(t, repo.packages["p1"].FpmSiteMaxChildren)

		rec = updatePackageForTest(t, h, "p1", `{"fpm_site_max_children":5}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, uint32(5), repo.packages["p1"].FpmSiteMaxChildren)

		var body map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.EqualValues(t, 5, body["fpm_site_max_children"])
	})
}
