package repository

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func connLimitAccountRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"username", "has_package", "package_cap", "pool_sum"}).
		AddRow("alice", true, 20, 20).AddRow("bob", false, 0, 120)
}

func TestDBConnLimit_SnapshotReadsEverything(t *testing.T) {
	db, mock, raw := newMockBackupDB(t)
	defer raw.Close()
	mock.ExpectQuery("(?s)FROM users u LEFT JOIN hosting_packages hp").WillReturnRows(connLimitAccountRows())
	mock.ExpectQuery("(?s)FROM database_users du LEFT JOIN users u").WillReturnRows(
		sqlmock.NewRows([]string{"name", "engine", "owner"}).
			AddRow("alice_wp", "mariadb", "alice").AddRow("alice_pg", "postgres", "alice").AddRow("adm", "mariadb", nil))
	mock.ExpectQuery("(?s)FROM `databases` WHERE engine = 'mariadb'").WillReturnRows(
		sqlmock.NewRows([]string{"name"}).AddRow("alice_wp"))

	snap, err := NewDBConnLimitRepository(db).Snapshot(context.Background())
	require.NoError(t, err)
	require.Equal(t, []DBConnLimitAccount{{"alice", true, 20, 20}, {"bob", false, 0, 120}}, snap.Accounts)
	require.Equal(t, []DBConnLimitUser{{"alice_wp", "alice"}, {"adm", ""}}, snap.MariaDBUsers)
	require.Equal(t, []string{"alice_pg"}, snap.PostgresUsers)
	require.Equal(t, []string{"alice_wp"}, snap.MariaDBDBNames)
	require.NoError(t, mock.ExpectationsWereMet())
}

// Any failed read fails the whole snapshot, so no limit is worked out from part
// of the rows.
func TestDBConnLimit_SnapshotFailsWhole(t *testing.T) {
	db, mock, raw := newMockBackupDB(t)
	defer raw.Close()
	mock.ExpectQuery("(?s)FROM users u LEFT JOIN hosting_packages hp").WillReturnRows(connLimitAccountRows())
	mock.ExpectQuery("(?s)FROM database_users du").WillReturnError(errors.New("db down"))

	snap, err := NewDBConnLimitRepository(db).Snapshot(context.Background())
	require.Error(t, err)
	require.Nil(t, snap)
}

func TestDBConnLimit_AccountFor(t *testing.T) {
	db, mock, raw := newMockBackupDB(t)
	defer raw.Close()
	repo := NewDBConnLimitRepository(db)
	mock.ExpectQuery("(?s)u.id = \\?").WithArgs("u1").WillReturnRows(connLimitAccountRows())
	a, err := repo.AccountFor(context.Background(), "u1")
	require.NoError(t, err)
	require.Equal(t, &DBConnLimitAccount{"alice", true, 20, 20}, a)

	mock.ExpectQuery("(?s)u.id = \\?").WithArgs("admin").WillReturnRows(sqlmock.NewRows([]string{"username", "has_package", "package_cap", "pool_sum"}))
	a, err = repo.AccountFor(context.Background(), "admin")
	require.NoError(t, err)
	require.Nil(t, a)
}
