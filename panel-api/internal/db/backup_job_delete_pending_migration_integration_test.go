//go:build integration

// GH #2998: the delete_pending migration must apply, keep a pending row when
// its account is deleted (no foreign key from backup_jobs to users: the delete
// worker needs no user row), and go down and up again.
//
//	JABALI_TEST_DATABASE_URL=... go test -tags integration ./panel-api/internal/db/ -run BackupJobDeletePending

package db

import (
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func backupJobDeletePendingVersion(t *testing.T) uint {
	t.Helper()
	names, err := fs.Glob(migrationsFS, "migrations/*_backup_job_delete_pending.up.sql")
	require.NoError(t, err)
	require.Len(t, names, 1)
	n, err := strconv.ParseUint(strings.SplitN(strings.TrimPrefix(names[0], "migrations/"), "_", 2)[0], 10, 32)
	require.NoError(t, err)
	return uint(n)
}

func TestBackupJobDeletePending_UpDownUp_AndAccountDeleteKeepsPendingRows(t *testing.T) {
	dsn := ft264DSN(t)
	v := backupJobDeletePendingVersion(t)
	migrateToExact(t, dsn, v)

	rawExec(t, dsn, "INSERT INTO users (id,email,username,password_hash,created_at,updated_at) VALUES ('01HZZZZZZZZZZZZZZZZZZZZZZ1','bd@example.test','bduser','x',NOW(6),NOW(6))")
	rawExec(t, dsn, "INSERT INTO backup_jobs (id,user_id,kind,status,systemd_unit,created_at,delete_requested_at,delete_attempts,delete_last_error) VALUES ('01HZZZZZZZZZZZZZZZZZZZZZZ2','01HZZZZZZZZZZZZZZZZZZZZZZ1','account_backup','succeeded','u',NOW(6),NOW(),2,'boom')")
	rawExec(t, dsn, "DELETE FROM users WHERE id = '01HZZZZZZZZZZZZZZZZZZZZZZ1'")

	driverDSN, err := ToDriverDSN(dsn)
	require.NoError(t, err)
	sqlDB, err := openRawSQL(driverDSN)
	require.NoError(t, err)
	var n int
	require.NoError(t, sqlDB.QueryRow("SELECT COUNT(*) FROM backup_jobs WHERE id = '01HZZZZZZZZZZZZZZZZZZZZZZ2' AND delete_requested_at IS NOT NULL").Scan(&n))
	_ = sqlDB.Close()
	require.Equal(t, 1, n, "deleting the account must not drop its pending backup row")
	rawExec(t, dsn, "DELETE FROM backup_jobs WHERE id = '01HZZZZZZZZZZZZZZZZZZZZZZ2'")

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
