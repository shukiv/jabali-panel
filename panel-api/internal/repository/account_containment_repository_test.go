package repository_test

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func TestAccountContainmentRepository_UpsertNew(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewAccountContainmentRepository(gdb)

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO `account_containments`")).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	err := repo.Upsert(context.Background(), &models.AccountContainment{
		UserID: "u1", Reason: "test", Source: "manual",
		Egress: true, ContainedAt: now, UpdatedAt: now,
	})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountContainmentRepository_UpsertExisting(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewAccountContainmentRepository(gdb)

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO `account_containments`")).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	err := repo.Upsert(context.Background(), &models.AccountContainment{
		UserID: "u1", Reason: "new", Source: "manual",
		Egress: true, ContainedAt: now, UpdatedAt: now,
	})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountContainmentRepository_Get(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewAccountContainmentRepository(gdb)

	columns := []string{"user_id", "reason", "source", "egress", "mail", "contained_at", "updated_at"}
	t.Run("found", func(t *testing.T) {
		now := time.Now()
		mock.ExpectQuery(`SELECT \* FROM .account_containments. WHERE user_id = \? ORDER BY .account_containments.\..user_id. LIMIT \?`).
			WithArgs("u1", 1).
			WillReturnRows(sqlmock.NewRows(columns).AddRow("u1", "reason", "source", true, false, now, now))
		row, err := repo.Get(context.Background(), "u1")
		require.NoError(t, err)
		require.NotNil(t, row)
		require.Equal(t, "u1", row.UserID)
		require.Equal(t, "reason", row.Reason)
		require.True(t, row.Egress)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestAccountContainmentRepository_Delete(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewAccountContainmentRepository(gdb)

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM `account_containments` WHERE user_id = ?")).
		WithArgs("u1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	err := repo.Delete(context.Background(), "u1")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountContainmentRepository_ListAll(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewAccountContainmentRepository(gdb)

	columns := []string{"user_id", "reason", "source", "egress", "mail", "contained_at", "updated_at"}
	now := time.Now()
	mock.ExpectQuery(`SELECT \* FROM .account_containments.`).
		WillReturnRows(sqlmock.NewRows(columns).
			AddRow("u1", "r1", "s1", true, false, now, now).
			AddRow("u2", "r2", "s2", false, true, now, now))
	rows, err := repo.ListAll(context.Background())
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountContainmentRepository_ListAllEmpty(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewAccountContainmentRepository(gdb)

	mock.ExpectQuery(`SELECT \* FROM .account_containments.`).
		WillReturnRows(sqlmock.NewRows([]string{"user_id", "reason", "source", "egress", "mail", "contained_at", "updated_at"}))
	rows, err := repo.ListAll(context.Background())
	require.NoError(t, err)
	require.Len(t, rows, 0)
	require.NoError(t, mock.ExpectationsWereMet())
}
