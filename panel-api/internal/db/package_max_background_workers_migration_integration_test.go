//go:build integration

// GH #2878: migration 000384 gives every existing hosting package 10 as its
// background-worker cap, keeps an explicit 0, and goes down and up again.
//
//	JABALI_TEST_DATABASE_URL=... go test -tags integration ./panel-api/internal/db/ -run PackageMaxBackgroundWorkers
package db

import (
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func packageMaxBackgroundWorkersVersion(t *testing.T) uint {
	t.Helper()
	names, err := fs.Glob(migrationsFS, "migrations/*_package_max_background_workers.up.sql")
	require.NoError(t, err)
	require.Len(t, names, 1)
	n, err := strconv.ParseUint(strings.SplitN(strings.TrimPrefix(names[0], "migrations/"), "_", 2)[0], 10, 32)
	require.NoError(t, err)
	return uint(n)
}

func TestPackageMaxBackgroundWorkers_ExistingRowsGetTen(t *testing.T) {
	dsn := ft264DSN(t)
	v := packageMaxBackgroundWorkersVersion(t)
	migrateToExact(t, dsn, v-1)
	rawExec(t, dsn, "INSERT INTO hosting_packages (id,name,created_at,updated_at) VALUES ('01HZMBWPKG000000000000001','before',NOW(6),NOW(6))")

	// migrateToExact wipes the schema, so step with one migrator: the row must survive the up.
	m, closeM, err := newMigrator(dsn)
	require.NoError(t, err)
	defer closeM()
	require.NoError(t, m.Migrate(v))
	sqlDB := resellerRawDB(t, dsn)
	var got uint32
	require.NoError(t, sqlDB.QueryRow(`SELECT max_background_workers FROM hosting_packages WHERE id='01HZMBWPKG000000000000001'`).Scan(&got))
	require.EqualValues(t, 10, got, "a package that existed before the column gets 10")

	rawExec(t, dsn, "INSERT INTO hosting_packages (id,name,max_background_workers,created_at,updated_at) VALUES ('01HZMBWPKG000000000000002','none',0,NOW(6),NOW(6))")
	require.NoError(t, sqlDB.QueryRow(`SELECT max_background_workers FROM hosting_packages WHERE id='01HZMBWPKG000000000000002'`).Scan(&got))
	require.EqualValues(t, 0, got)

	require.NoError(t, m.Migrate(v-1))
	var n int
	require.NoError(t, sqlDB.QueryRow(`SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='hosting_packages' AND COLUMN_NAME='max_background_workers'`).Scan(&n))
	require.Equal(t, 0, n, "down drops the column")
	require.NoError(t, m.Migrate(v))
}
