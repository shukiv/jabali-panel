//go:build integration

package db

import (
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func domainAccountSuspendMarkerVersion(t *testing.T) uint {
	t.Helper()
	names, err := fs.Glob(migrationsFS, "migrations/*_domain_account_suspend_marker.up.sql")
	require.NoError(t, err)
	require.Len(t, names, 1)
	n, err := strconv.ParseUint(strings.SplitN(strings.TrimPrefix(names[0], "migrations/"), "_", 2)[0], 10, 32)
	require.NoError(t, err)
	return uint(n)
}

func TestDomainAccountSuspendMarker_UpDown(t *testing.T) {
	dsn := ft264DSN(t)
	v := domainAccountSuspendMarkerVersion(t)
	migrateToExact(t, dsn, v-1)
	sqlDB := resellerRawDB(t, dsn)

	_, err := sqlDB.Exec(`INSERT INTO users (id, email, username, password_hash, suspended, created_at, updated_at)
		VALUES ('01HZOLDUSER000000000000001', 'old@example.com', 'olduser', 'x', 1, NOW(6), NOW(6))`)
	require.NoError(t, err)
	_, err = sqlDB.Exec(`INSERT INTO domains (id, user_id, name, is_enabled, is_quota_suspended, created_at, updated_at)
		VALUES ('01HZOLDDOMAIN000000000001', '01HZOLDUSER000000000000001', 'old.example', 0, 0, NOW(6), NOW(6))`)
	require.NoError(t, err)

	m, closeM, err := newMigrator(dsn)
	require.NoError(t, err)
	defer closeM()
	require.NoError(t, m.Migrate(v))
	var marker int
	require.NoError(t, sqlDB.QueryRow(`SELECT account_suspended FROM domains WHERE id = '01HZOLDDOMAIN000000000001'`).Scan(&marker))
	require.Equal(t, 1, marker)

	require.NoError(t, m.Migrate(v-1))
	var count int
	err = sqlDB.QueryRow(`SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'domains' AND COLUMN_NAME = 'account_suspended'`).Scan(&count)
	require.NoError(t, err)
	require.Equal(t, 0, count)
}
