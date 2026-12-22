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

// The MergeEffects and ClearEffects SQL is pinned here: a containment effect
// must only ever be OR-ed in by a merge, and a row is deleted only when every
// effect is off.
func TestAccountContainmentRepository_MergeEffectsSQL(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewAccountContainmentRepository(gdb)

	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	mock.ExpectBegin()
	// GORM renders the assignments sorted by column name.
	mock.ExpectExec("INSERT INTO `account_containments` .* ON DUPLICATE KEY UPDATE .*" +
		regexp.QuoteMeta("`cron`=cron OR VALUES(cron)") + ",.*" +
		regexp.QuoteMeta("`docker`=docker OR VALUES(docker)") + ",.*" +
		regexp.QuoteMeta("`egress`=egress OR VALUES(egress)") + ",.*" +
		regexp.QuoteMeta("`mail`=mail OR VALUES(mail)") + ",.*" +
		regexp.QuoteMeta("`site_offline`=site_offline OR VALUES(site_offline)") + ",").
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()
	mock.ExpectQuery(`SELECT \* FROM .account_containments. WHERE user_id = \?`).
		WithArgs("u1", 1).
		WillReturnRows(sqlmock.NewRows([]string{"user_id", "reason", "source", "egress", "mail", "contained_at", "updated_at"}).
			AddRow("u1", "r", "manual", true, true, now, now))

	got, err := repo.MergeEffects(context.Background(), &models.AccountContainment{
		UserID: "u1", Reason: "r", Source: "manual", Mail: true, ContainedAt: now, UpdatedAt: now,
	})
	require.NoError(t, err)
	require.True(t, got.Egress && got.Mail)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountContainmentRepository_ClearEffectsSQL(t *testing.T) {
	t.Run("one effect clears then deletes only an all-off row", func(t *testing.T) {
		gdb, mock, raw := newMockDB(t)
		defer raw.Close()
		repo := repository.NewAccountContainmentRepository(gdb)

		mock.ExpectBegin()
		mock.ExpectExec("UPDATE `account_containments` SET `egress`=\\?.* WHERE user_id = \\?").
			WithArgs(0, sqlmock.AnyArg(), "u1").
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()
		mock.ExpectBegin()
		mock.ExpectExec(regexp.QuoteMeta("DELETE FROM `account_containments` WHERE user_id = ? AND egress = 0 AND cron = 0 AND mail = 0 AND site_offline = 0 AND docker = 0")).
			WithArgs("u1").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectCommit()

		released, err := repo.ClearEffects(context.Background(), "u1", &repository.ClearableEffects{Egress: true})
		require.NoError(t, err)
		require.False(t, released, "another effect is still on: the row stays")
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("last effect off releases the row", func(t *testing.T) {
		gdb, mock, raw := newMockDB(t)
		defer raw.Close()
		repo := repository.NewAccountContainmentRepository(gdb)

		mock.ExpectBegin()
		mock.ExpectExec("UPDATE `account_containments` SET").WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()
		mock.ExpectBegin()
		mock.ExpectExec(regexp.QuoteMeta("DELETE FROM `account_containments` WHERE user_id = ? AND egress = 0 AND cron = 0 AND mail = 0 AND site_offline = 0 AND docker = 0")).
			WithArgs("u1").
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()

		released, err := repo.ClearEffects(context.Background(), "u1", &repository.ClearableEffects{Mail: true})
		require.NoError(t, err)
		require.True(t, released)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("nil effects deletes the row outright", func(t *testing.T) {
		gdb, mock, raw := newMockDB(t)
		defer raw.Close()
		repo := repository.NewAccountContainmentRepository(gdb)

		mock.ExpectBegin()
		mock.ExpectExec(regexp.QuoteMeta("DELETE FROM `account_containments` WHERE user_id = ?")).
			WithArgs("u1").
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()

		released, err := repo.ClearEffects(context.Background(), "u1", nil)
		require.NoError(t, err)
		require.True(t, released)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
