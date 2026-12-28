//go:build integration

// GH #2846: the dns_in_parent_zone migration sets every existing domain to
// "No" (it keeps its own zone), leaves a new row on "Default" (NULL), and goes
// down and up again.
//
//	JABALI_TEST_DATABASE_URL=... go test -tags integration ./panel-api/internal/db/ -run DNSInParentZone

package db

import (
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func dnsInParentZoneVersion(t *testing.T) uint {
	t.Helper()
	names, err := fs.Glob(migrationsFS, "migrations/*_dns_subdomain_in_parent_zone.up.sql")
	require.NoError(t, err)
	require.Len(t, names, 1)
	n, err := strconv.ParseUint(strings.SplitN(strings.TrimPrefix(names[0], "migrations/"), "_", 2)[0], 10, 32)
	require.NoError(t, err)
	return uint(n)
}

func TestDNSInParentZone_ExistingRowsNoNewRowsDefault(t *testing.T) {
	dsn := ft264DSN(t)
	v := dnsInParentZoneVersion(t)
	migrateToExact(t, dsn, v-1)
	sqlDB := resellerRawDB(t, dsn)

	_, err := sqlDB.Exec(`INSERT INTO users (id, email, username, password_hash, created_at, updated_at)
		VALUES ('01HZPARENTUSER00000000001', 'pz@example.com', 'pzuser', 'x', NOW(6), NOW(6))`)
	require.NoError(t, err)
	_, err = sqlDB.Exec(`INSERT INTO domains (id, user_id, name, is_enabled, created_at, updated_at)
		VALUES ('01HZPARENTDOMAIN0000000001', '01HZPARENTUSER00000000001', 'old.example', 1, NOW(6), NOW(6))`)
	require.NoError(t, err)

	m, closeM, err := newMigrator(dsn)
	require.NoError(t, err)
	defer closeM()
	require.NoError(t, m.Migrate(v))

	var old int
	require.NoError(t, sqlDB.QueryRow(`SELECT dns_in_parent_zone FROM domains WHERE id = '01HZPARENTDOMAIN0000000001'`).Scan(&old))
	require.Equal(t, 0, old, "an existing domain keeps its own zone")

	_, err = sqlDB.Exec(`INSERT INTO domains (id, user_id, name, is_enabled, created_at, updated_at)
		VALUES ('01HZPARENTDOMAIN0000000002', '01HZPARENTUSER00000000001', 'new.example', 1, NOW(6), NOW(6))`)
	require.NoError(t, err)
	var isNull int
	require.NoError(t, sqlDB.QueryRow(`SELECT dns_in_parent_zone IS NULL FROM domains WHERE id = '01HZPARENTDOMAIN0000000002'`).Scan(&isNull))
	require.Equal(t, 1, isNull, "a new domain follows the server default")

	// The server default is off. The table may hold no row yet, so read the column definition.
	var def string
	require.NoError(t, sqlDB.QueryRow(`SELECT COLUMN_DEFAULT FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'server_settings' AND COLUMN_NAME = 'dns_subdomain_in_parent_zone'`).Scan(&def))
	require.Equal(t, "0", def)

	require.NoError(t, m.Migrate(v-1))
	var cols int
	require.NoError(t, sqlDB.QueryRow(`SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND COLUMN_NAME IN ('dns_in_parent_zone','published_in_zone_id','dns_subdomain_in_parent_zone')`).Scan(&cols))
	require.Equal(t, 0, cols)
	require.NoError(t, m.Migrate(v))
}
