//go:build integration

// A package created with 0 for a field that has a new-package default is
// stored with 0 on a real MariaDB. With a non-zero GORM `default:` tag on the
// model the INSERT carried the default instead (0 backup schedules became 1).
//
//	JABALI_TEST_DATABASE_URL=... go test -tags integration ./panel-api/internal/db/ -run PackageCreate

package db_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func TestPackageCreate_ExplicitZeroLimitsStoredAsZero(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	repo := repository.NewPackageRepository(gdb)

	// The caller set MaxBackupSchedules and FpmWorkerMemMb to 0; the other
	// four fields were not set and get the defaults.
	p := &models.HostingPackage{ID: ids.NewULID(), Name: "zero-limits"}
	models.ApplyNewPackageDefaults(p, models.PackageFieldsSet{MaxBackupSchedules: true, FpmWorkerMemMb: true})
	require.NoError(t, repo.Create(ctx, p))
	require.Zero(t, p.MaxBackupSchedules, "create must not write a default back onto the struct")
	require.Zero(t, p.FpmWorkerMemMb, "create must not write a default back onto the struct")

	got, err := repo.FindByID(ctx, p.ID)
	require.NoError(t, err)
	require.Zero(t, got.MaxBackupSchedules)
	require.Zero(t, got.FpmWorkerMemMb)
	require.EqualValues(t, 20, got.FpmMaxChildrenCap)
	require.Equal(t, 500, got.RedisKeysPerCall)
	require.Equal(t, "reject", got.BackupRetentionPolicy)
	require.Equal(t, "{}", got.FpmVersionDefaults)

	// A row written outside GORM still gets the column DEFAULTs.
	rawID := ids.NewULID()
	require.NoError(t, gdb.Exec(`INSERT INTO hosting_packages (id, name, created_at, updated_at) VALUES (?, ?, NOW(6), NOW(6))`, rawID, "raw-defaults").Error)
	raw, err := repo.FindByID(ctx, rawID)
	require.NoError(t, err)
	require.EqualValues(t, 1, raw.MaxBackupSchedules)
	require.EqualValues(t, 20, raw.FpmMaxChildrenCap)
	require.EqualValues(t, 64, raw.FpmWorkerMemMb)
	require.Equal(t, 500, raw.RedisKeysPerCall)
	require.Equal(t, "reject", raw.BackupRetentionPolicy)
	require.Equal(t, "{}", raw.FpmVersionDefaults)
}
