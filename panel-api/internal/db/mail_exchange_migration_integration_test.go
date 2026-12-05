//go:build integration

// The Exchange switch's migration: the column arrives off (0) for every
// existing server, the down drops it, and up applies again.
//
//	JABALI_TEST_DATABASE_URL=... go test -tags integration ./panel-api/internal/db/ -run MailExchange

package db

import (
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func mailExchangeVersion(t *testing.T) uint {
	t.Helper()
	names, err := fs.Glob(migrationsFS, "migrations/*_mail_exchange_enabled.up.sql")
	require.NoError(t, err)
	require.Len(t, names, 1)
	n, err := strconv.ParseUint(strings.SplitN(strings.TrimPrefix(names[0], "migrations/"), "_", 2)[0], 10, 32)
	require.NoError(t, err)
	return uint(n)
}

// exchangeColumn reports whether server_settings.mail_exchange_enabled exists,
// and its default and nullability.
func exchangeColumn(t *testing.T, dsn string) (present bool, def, nullable string) {
	t.Helper()
	driverDSN, err := ToDriverDSN(dsn)
	require.NoError(t, err)
	sqlDB, err := openRawSQL(driverDSN)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	rows, err := sqlDB.Query(`SELECT COALESCE(COLUMN_DEFAULT, ''), IS_NULLABLE FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'server_settings' AND COLUMN_NAME = 'mail_exchange_enabled'`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return false, "", ""
	}
	require.NoError(t, rows.Scan(&def, &nullable))
	return true, def, nullable
}

func TestMailExchange_UpDownUp(t *testing.T) {
	dsn := ft264DSN(t)
	v := mailExchangeVersion(t)
	migrateToExact(t, dsn, v-1)

	m, closeM, err := newMigrator(dsn)
	require.NoError(t, err)
	defer closeM()
	require.NoError(t, m.Migrate(v))
	present, def, nullable := exchangeColumn(t, dsn)
	require.True(t, present)
	require.Equal(t, "0", def, "every server must start with Exchange off")
	require.Equal(t, "NO", nullable)

	require.NoError(t, m.Migrate(v-1), "down from %d", v)
	present, _, _ = exchangeColumn(t, dsn)
	require.False(t, present)
	require.NoError(t, m.Migrate(v), "up to %d again", v)
}
