package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

var errFakeUserLink = errors.New("boom user link")

func TestBackupSchedule_Create_StampsTimestamps(t *testing.T) {
	db, mock, raw := newMockBackupDB(t)
	defer raw.Close()
	repo := NewBackupScheduleRepository(db)

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO `backup_schedules`").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	uid := "01J5USER0000000000000000001"
	s := &models.BackupSchedule{
		ID:       "01J5SCHED0000000000000000A",
		Kind:     models.BackupScheduleKindAccount,
		UserID:   &uid,
		CronExpr: "0 3 * * *",
		Enabled:  true,
	}
	require.NoError(t, repo.Create(context.Background(), s))
	require.False(t, s.CreatedAt.IsZero())
	require.False(t, s.UpdatedAt.IsZero())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestBackupSchedule_ListDue_FiltersOnEnabledAndNextRunAt(t *testing.T) {
	db, mock, raw := newMockBackupDB(t)
	defer raw.Close()
	repo := NewBackupScheduleRepository(db)

	now := time.Now().UTC()
	mock.ExpectQuery("SELECT \\* FROM `backup_schedules` WHERE enabled = \\? AND next_run_at IS NOT NULL AND next_run_at <= \\? ORDER BY next_run_at ASC LIMIT \\?").
		WithArgs(true, now, 50).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "kind", "user_id", "cron_expr", "enabled",
			"keep_daily", "keep_weekly", "keep_monthly",
			"last_run_at", "next_run_at", "created_at", "updated_at",
		}))

	rows, err := repo.ListDue(context.Background(), now, 0)
	require.NoError(t, err)
	require.Empty(t, rows)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestBackupSchedule_ReplaceDestinations_AtomicReplace(t *testing.T) {
	db, mock, raw := newMockBackupDB(t)
	defer raw.Close()
	repo := NewBackupScheduleRepository(db)

	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM `backup_schedule_destinations` WHERE schedule_id = \\?").
		WithArgs("01J5SCHED0000000000000000A").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("INSERT INTO `backup_schedule_destinations`").
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()

	err := repo.ReplaceDestinations(context.Background(),
		"01J5SCHED0000000000000000A",
		[]string{"01J5DEST00000000000000000A", "01J5DEST00000000000000000B"})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

// JAB-307: CreateWithMemberships commits the row and both membership sets in
// ONE transaction — a single Begin, the INSERT + the delete/insert pairs, then
// Commit.
func TestBackupSchedule_CreateWithMemberships_CommitsRowAndLinks(t *testing.T) {
	db, mock, raw := newMockBackupDB(t)
	defer raw.Close()
	repo := NewBackupScheduleRepository(db)

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO `backup_schedules`").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("DELETE FROM `backup_schedule_destinations` WHERE schedule_id = \\?").
		WithArgs("01J5SCHED0000000000000000A").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("INSERT INTO `backup_schedule_destinations`").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("DELETE FROM `backup_schedule_users` WHERE schedule_id = \\?").
		WithArgs("01J5SCHED0000000000000000A").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("INSERT INTO `backup_schedule_users`").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	s := &models.BackupSchedule{
		ID:       "01J5SCHED0000000000000000A",
		Kind:     models.BackupScheduleKindAccount,
		CronExpr: "0 3 * * *",
		Enabled:  true,
	}
	err := repo.CreateWithMemberships(context.Background(), s,
		[]string{"01J5DEST00000000000000000A"},
		[]string{"01J5USER0000000000000000001"})
	require.NoError(t, err)
	require.False(t, s.CreatedAt.IsZero())
	require.NoError(t, mock.ExpectationsWereMet())
}

// The atomicity guarantee: a failure linking users rolls back the whole
// transaction, so the schedule row is NOT left committed with the wrong (here,
// empty → "all non-admins") membership. Falsify: drop the tx wrapper / commit
// the row before the links → this expects a Rollback that never happens.
func TestBackupSchedule_CreateWithMemberships_UserLinkFails_RollsBack(t *testing.T) {
	db, mock, raw := newMockBackupDB(t)
	defer raw.Close()
	repo := NewBackupScheduleRepository(db)

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO `backup_schedules`").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("DELETE FROM `backup_schedule_destinations` WHERE schedule_id = \\?").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DELETE FROM `backup_schedule_users` WHERE schedule_id = \\?").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("INSERT INTO `backup_schedule_users`").
		WillReturnError(errFakeUserLink)
	mock.ExpectRollback()

	s := &models.BackupSchedule{
		ID:       "01J5SCHED0000000000000000A",
		Kind:     models.BackupScheduleKindAccount,
		CronExpr: "0 3 * * *",
		Enabled:  true,
	}
	err := repo.CreateWithMemberships(context.Background(), s,
		nil, // no destinations → no dest INSERT
		[]string{"01J5USER0000000000000000001"})
	require.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

// UpdateWithMemberships commits the field changes and a user-membership
// replacement in one transaction. A nil destination pointer leaves that
// membership untouched (no DELETE/INSERT). The UPDATE matcher requires `content`
// in the SET clause — the same silent-drop allowlist guard as Update (GH #454).
func TestBackupSchedule_UpdateWithMemberships_CommitsRowAndUsers(t *testing.T) {
	db, mock, raw := newMockBackupDB(t)
	defer raw.Close()
	repo := NewBackupScheduleRepository(db)

	mock.ExpectBegin()
	mock.ExpectExec("UPDATE .backup_schedules. SET .*.content.=").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("DELETE FROM `backup_schedule_users` WHERE schedule_id = \\?").
		WithArgs("01J5SCHED0000000000000000A").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("INSERT INTO `backup_schedule_users`").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	s := &models.BackupSchedule{
		ID:       "01J5SCHED0000000000000000A",
		Kind:     models.BackupScheduleKindAccount,
		CronExpr: "0 3 * * *",
		Enabled:  true,
	}
	users := []string{"01J5USER0000000000000000001"}
	err := repo.UpdateWithMemberships(context.Background(), s, nil, &users)
	require.NoError(t, err)
	require.False(t, s.UpdatedAt.IsZero())
	require.NoError(t, mock.ExpectationsWereMet())
}

// The atomicity guarantee for update: a failure replacing users rolls back the
// field UPDATE too, so the row is never left committed with a membership that
// silently differs from what was asked. Falsify: drop the tx wrapper → the
// UPDATE commits and no Rollback is issued.
func TestBackupSchedule_UpdateWithMemberships_UserLinkFails_RollsBack(t *testing.T) {
	db, mock, raw := newMockBackupDB(t)
	defer raw.Close()
	repo := NewBackupScheduleRepository(db)

	mock.ExpectBegin()
	mock.ExpectExec("UPDATE .backup_schedules. SET").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("DELETE FROM `backup_schedule_users` WHERE schedule_id = \\?").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("INSERT INTO `backup_schedule_users`").
		WillReturnError(errFakeUserLink)
	mock.ExpectRollback()

	s := &models.BackupSchedule{
		ID:       "01J5SCHED0000000000000000A",
		Kind:     models.BackupScheduleKindAccount,
		CronExpr: "0 3 * * *",
		Enabled:  true,
	}
	users := []string{"01J5USER0000000000000000001"}
	err := repo.UpdateWithMemberships(context.Background(), s, nil, &users)
	require.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

// GH #454: the Update column allowlist must include `content` — it was added to
// the model (#570) after this method was written, and an omitted column is a
// SILENT drop (the map-based Updates only writes listed columns). Regression
// guard: a tenant changing their scheduled-backup content must persist.
func TestBackupSchedule_Update_PersistsContent(t *testing.T) {
	db, mock, raw := newMockBackupDB(t)
	defer raw.Close()
	repo := NewBackupScheduleRepository(db)

	mock.ExpectBegin()
	// Fails if `content` is missing from the SET clause (the bug). GORM orders
	// the map columns alphabetically, so `content` no longer sits right after
	// SET (`cadence` precedes it since GH #454 7B) — match it anywhere in SET.
	mock.ExpectExec("UPDATE .backup_schedules. SET .*.content.=").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	uid := "01J5USER0000000000000000001"
	s := &models.BackupSchedule{
		ID:       "01J5SCHED0000000000000000A",
		Kind:     models.BackupScheduleKindAccount,
		UserID:   &uid,
		CronExpr: "0 3 * * *",
		Content:  models.BackupContentFiles,
		Enabled:  true,
	}
	require.NoError(t, repo.Update(context.Background(), s))
	require.NoError(t, mock.ExpectationsWereMet())
}

// GH #2300: an account's "Days to keep" is keep_within_days. Both update
// paths write a listed set of columns, so a column missing from either list
// is silently not saved: the account's days would never change.
func TestBackupSchedule_Updates_PersistKeepWithinDays(t *testing.T) {
	days := 7
	uid := "01J5USER0000000000000000001"
	s := &models.BackupSchedule{
		ID:             "01J5SCHED0000000000000000A",
		Kind:           models.BackupScheduleKindAccount,
		UserID:         &uid,
		Cadence:        "every_6h",
		Enabled:        true,
		KeepWithinDays: &days,
	}

	db, mock, raw := newMockBackupDB(t)
	defer raw.Close()
	repo := NewBackupScheduleRepository(db)
	mock.ExpectBegin()
	mock.ExpectExec("UPDATE .backup_schedules. SET .*.keep_within_days.=").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, repo.Update(context.Background(), s))
	require.NoError(t, mock.ExpectationsWereMet())

	db2, mock2, raw2 := newMockBackupDB(t)
	defer raw2.Close()
	repo2 := NewBackupScheduleRepository(db2)
	mock2.ExpectBegin()
	mock2.ExpectExec("UPDATE .backup_schedules. SET .*.keep_within_days.=").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock2.ExpectCommit()
	require.NoError(t, repo2.UpdateWithMemberships(context.Background(), s, nil, nil))
	require.NoError(t, mock2.ExpectationsWereMet())
}

// Deleting the last account of an admin account schedule disables the schedule
// in one transaction: the select keys on "this user is listed and nobody else
// is", then each hit is switched off.
func TestBackupSchedule_DisableAccountSchedulesOfLastUser_DisablesTheSoleMemberSchedule(t *testing.T) {
	db, mock, raw := newMockBackupDB(t)
	defer raw.Close()
	repo := NewBackupScheduleRepository(db)

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT \\* FROM `backup_schedules` WHERE \\(kind = \\? AND user_id IS NULL AND enabled = \\?\\) AND id IN \\(SELECT schedule_id FROM backup_schedule_users WHERE user_id = \\?\\) AND id NOT IN \\(SELECT schedule_id FROM backup_schedule_users WHERE user_id <> \\?\\)").
		WithArgs(models.BackupScheduleKindAccount, true, "01J5USER0000000000000000A", "01J5USER0000000000000000A").
		WillReturnRows(sqlmock.NewRows([]string{"id", "kind", "cron_expr", "enabled"}).
			AddRow("01J5SCHED0000000000000000A", models.BackupScheduleKindAccount, "0 2 * * *", true))
	mock.ExpectExec("UPDATE `backup_schedules` SET `enabled`=\\?,`updated_at`=\\? WHERE id = \\?").
		WithArgs(false, sqlmock.AnyArg(), "01J5SCHED0000000000000000A").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	got, err := repo.DisableAccountSchedulesOfLastUser(context.Background(), "01J5USER0000000000000000A")
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "01J5SCHED0000000000000000A", got[0].ID)
	require.False(t, got[0].Enabled)
	require.NoError(t, mock.ExpectationsWereMet())
}
