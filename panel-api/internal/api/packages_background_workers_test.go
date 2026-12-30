package api

import (
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// GH #2878: max_background_workers is 10 when omitted, kept when sent as 0,
// and at most 100.
func TestPackageCreate_MaxBackgroundWorkers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := newDryRunPackageHandler(t)

	got := createPackageForTest(t, h, `{"name":"omit"}`)
	require.EqualValues(t, 10, got["max_background_workers"], "an omitted field gets 10")

	got = createPackageForTest(t, h, `{"name":"none","max_background_workers":0}`)
	require.EqualValues(t, 0, got["max_background_workers"], "an explicit 0 must not become 10")

	got = createPackageForTest(t, h, `{"name":"top","max_background_workers":1000}`)
	require.EqualValues(t, 1000, got["max_background_workers"])

	rec := createPackageRecorder(t, h, `{"name":"over","max_background_workers":1001}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "invalid_max_background_workers")
}

func TestPackageUpdate_MaxBackgroundWorkers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &mockPackageRepo{packages: map[string]*models.HostingPackage{
		"p1": {ID: "p1", Name: "p1", FpmMaxChildrenCap: 20, RedisKeysPerCall: 500, MaxBackgroundWorkers: 10},
	}}
	h := &packageHandler{cfg: PackageHandlerConfig{Repo: repo}}

	rec := updatePackageForTest(t, h, "p1", `{"max_background_workers":1001}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "invalid_max_background_workers")
	require.EqualValues(t, 10, repo.packages["p1"].MaxBackgroundWorkers, "a refused update must not change the package")

	rec = updatePackageForTest(t, h, "p1", `{"max_background_workers":0}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.EqualValues(t, 0, repo.packages["p1"].MaxBackgroundWorkers)
	require.Contains(t, rec.Body.String(), `"max_background_workers":0`, "the response carries the field")

	rec = updatePackageForTest(t, h, "p1", `{"name":"renamed"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.EqualValues(t, 0, repo.packages["p1"].MaxBackgroundWorkers, "an omitted field keeps the stored value")
}
