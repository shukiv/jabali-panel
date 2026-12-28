//go:build integration

// GH #2878: the background_workers migration must apply, take a worker row,
// cascade on user delete, and go down and up again.
//
//	JABALI_TEST_DATABASE_URL=... go test -tags integration ./panel-api/internal/db/ -run BackgroundWorkers

package db

import (
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func backgroundWorkersVersion(t *testing.T) uint {
	t.Helper()
	// Six digits, then the name: "*_background_workers" also matches *_package_max_background_workers.
	names, err := fs.Glob(migrationsFS, "migrations/[0-9][0-9][0-9][0-9][0-9][0-9]_background_workers.up.sql")
	require.NoError(t, err)
	require.Len(t, names, 1)
	n, err := strconv.ParseUint(strings.SplitN(strings.TrimPrefix(names[0], "migrations/"), "_", 2)[0], 10, 32)
	require.NoError(t, err)
	return uint(n)
}

func TestBackgroundWorkers_UpDownUp(t *testing.T) {
	dsn := ft264DSN(t)
	v := backgroundWorkersVersion(t)
	migrateToExact(t, dsn, v)

	rawExec(t, dsn, "INSERT INTO users (id,email,username,password_hash,created_at,updated_at) VALUES ('01HZZZZZZZZZZZZZZZZZZZZZZ1','bw@example.test','bwuser','x',NOW(6),NOW(6))")
	rawExec(t, dsn, "INSERT INTO background_workers (id, user_id, name, argv, workdir, enabled) VALUES ('01HZZZZZZZZZZZZZZZZZZZZZZ2', '01HZZZZZZZZZZZZZZZZZZZZZZ1', 'q', '[\"php\"]', '/home/bwuser', 0)")
	// A second worker with the same name for the same user is refused.
	driverDSN, err := ToDriverDSN(dsn)
	require.NoError(t, err)
	sqlDB, err := openRawSQL(driverDSN)
	require.NoError(t, err)
	_, dupErr := sqlDB.Exec("INSERT INTO background_workers (id, user_id, name, argv, workdir, enabled) VALUES ('01HZZZZZZZZZZZZZZZZZZZZZZ3', '01HZZZZZZZZZZZZZZZZZZZZZZ1', 'q', '[\"php\"]', '/home/bwuser', 0)")
	_ = sqlDB.Close()
	require.Error(t, dupErr)
	rawExec(t, dsn, "DELETE FROM users WHERE id = '01HZZZZZZZZZZZZZZZZZZZZZZ1'")

	m, closeM, err := newMigrator(dsn)
	require.NoError(t, err)
	defer closeM()
	require.NoError(t, m.Migrate(v-1), "down from %d", v)
	got, dirty, err := m.Version()
	require.NoError(t, err)
	require.False(t, dirty)
	require.EqualValues(t, v-1, got)
	require.NoError(t, m.Migrate(v), "up to %d again", v)
}
