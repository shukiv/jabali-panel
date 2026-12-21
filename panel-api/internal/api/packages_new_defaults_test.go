package api

import (
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// newDryRunPackageHandler runs the create handler on the real package
// repository over a GORM session that builds the INSERT without sending it, so
// GORM's create callbacks (which once put a `default:` tag over a zero value)
// run as they do in production.
func newDryRunPackageHandler(t *testing.T) *packageHandler {
	t.Helper()
	db, _ := newDNSRecordSQLMock(t)
	dry := db.Session(&gorm.Session{DryRun: true, SkipDefaultTransaction: true})
	return &packageHandler{cfg: PackageHandlerConfig{Repo: repository.NewPackageRepository(dry)}}
}

// A create request that omits a field with a new-package default gets the
// default; one that sends 0 gets 0.
func TestPackageCreate_OmittedFieldsGetNewPackageDefaults(t *testing.T) {
	gin.SetMode(gin.TestMode)
	got := createPackageForTest(t, newDryRunPackageHandler(t), `{"name":"omit"}`)
	require.EqualValues(t, 1, got["max_backup_schedules"])
	require.EqualValues(t, 20, got["fpm_max_children_cap"])
	require.EqualValues(t, 64, got["fpm_worker_mem_mb"])
	require.EqualValues(t, 500, got["redis_keys_per_call"])
	require.Equal(t, "reject", got["backup_retention_policy"])
	require.Equal(t, "{}", got["fpm_version_defaults"])
}

func TestPackageCreate_ExplicitZeroIsKept(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := newDryRunPackageHandler(t)

	got := createPackageForTest(t, h, `{"name":"no-schedules","max_backup_schedules":0}`)
	require.EqualValues(t, 0, got["max_backup_schedules"], "an explicit 0 must not become the default 1")
	require.EqualValues(t, 64, got["fpm_worker_mem_mb"], "the omitted field still gets its default")

	got = createPackageForTest(t, h, `{"name":"no-mem","fpm_worker_mem_mb":0}`)
	require.EqualValues(t, 0, got["fpm_worker_mem_mb"], "an explicit 0 must not become the default 64")
	require.EqualValues(t, 1, got["max_backup_schedules"], "the omitted field still gets its default")

	got = createPackageForTest(t, h, `{"name":"no-cap","fpm_max_children_cap":0}`)
	require.EqualValues(t, 0, got["fpm_max_children_cap"], "an explicit 0 must not become the default 20")

	got = createPackageForTest(t, h, `{"name":"empty","backup_retention_policy":"","fpm_version_defaults":""}`)
	require.Equal(t, "", got["backup_retention_policy"])
	require.Equal(t, "", got["fpm_version_defaults"])
}
