package repository_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	_ "modernc.org/sqlite"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// The backup limit forgets only a backup that is not the account's newest
// succeeded one, and never one that is queued or running. These tests run the
// real statement against rows in an in-memory SQLite database behind the MySQL
// dialector, so the exclusion is checked on data, not on the SQL text.
func newForgettableDB(t *testing.T) (repository.BackupJobRepository, *sql.DB) {
	t.Helper()
	raw, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	_, err = raw.Exec("CREATE TABLE backup_jobs (id TEXT PRIMARY KEY, user_id TEXT, kind TEXT, status TEXT, schedule_id TEXT, created_at DATETIME, destination_id TEXT, delete_requested_at DATETIME, delete_requested_by TEXT, delete_attempts INTEGER NOT NULL DEFAULT 0, delete_last_error TEXT, delete_next_attempt_at DATETIME)")
	require.NoError(t, err)
	gdb, err := gorm.Open(mysql.New(mysql.Config{Conn: raw, SkipInitializeWithVersion: true}),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	return repository.NewBackupJobRepository(gdb), raw
}

type fRow struct {
	id, user, kind, status, schedule string
	at                               string
}

func seedForgettable(t *testing.T, raw *sql.DB, rows ...fRow) {
	t.Helper()
	for _, r := range rows {
		if r.user == "" {
			r.user = "u1"
		}
		if r.kind == "" {
			r.kind = models.BackupJobKindAccountBackup
		}
		var sched any
		if r.schedule != "" {
			sched = r.schedule
		}
		_, err := raw.Exec("INSERT INTO backup_jobs (id, user_id, kind, status, schedule_id, created_at) VALUES (?,?,?,?,?,?)",
			r.id, r.user, r.kind, r.status, sched, "2026-12-"+r.at)
		require.NoError(t, err)
	}
}

const (
	stOK      = models.BackupJobStatusSucceeded
	stPartial = models.BackupJobStatusPartial
	stQueued  = models.BackupJobStatusQueued
	stRunning = models.BackupJobStatusRunning
	stFailed  = models.BackupJobStatusFailed
)

func TestBackupJob_OldestForgettable(t *testing.T) {
	cases := []struct {
		name     string
		rows     []fRow
		schedule string
		want     string // "" = repository.ErrNotFound
	}{
		{"the only succeeded backup is never forgotten",
			[]fRow{{id: "A", status: stOK, at: "01 10:00:00"}}, "", ""},
		{"the oldest of two succeeded backups",
			[]fRow{{id: "A", status: stOK, at: "01 10:00:00"}, {id: "B", status: stOK, at: "02 10:00:00"}}, "", "A"},
		{"a partial backup goes before the succeeded one",
			[]fRow{{id: "A", status: stOK, at: "01 10:00:00"}, {id: "B", status: stPartial, at: "02 10:00:00"}}, "", "B"},
		{"an older partial backup is forgotten while a newer succeeded one stays",
			[]fRow{{id: "P", status: stPartial, at: "01 10:00:00"}, {id: "A", status: stOK, at: "02 10:00:00"}}, "", "P"},
		{"a partial backup is forgettable when nothing succeeded",
			[]fRow{{id: "P", status: stPartial, at: "01 10:00:00"}}, "", "P"},
		{"queued and running backups are never forgotten",
			[]fRow{{id: "A", status: stOK, at: "01 10:00:00"}, {id: "Q", status: stQueued, at: "02 10:00:00"}, {id: "R", status: stRunning, at: "03 10:00:00"}}, "", ""},
		{"failed attempts and restores are not backups to forget",
			[]fRow{{id: "A", status: stOK, at: "02 10:00:00"}, {id: "F", status: stFailed, at: "01 10:00:00"},
				{id: "X", kind: models.BackupJobKindAccountRestore, status: stOK, at: "01 11:00:00"}}, "", ""},
		{"another account's backups are never returned",
			[]fRow{{id: "A", status: stOK, at: "02 10:00:00"}, {id: "O1", user: "u2", status: stOK, at: "01 10:00:00"}}, "", ""},
		{"equal creation times are ordered by id",
			[]fRow{{id: "A", status: stOK, at: "01 10:00:00"}, {id: "B", status: stOK, at: "01 10:00:00"}}, "", "A"},
		{"scoped to a schedule: its oldest, not another schedule's",
			[]fRow{{id: "O", status: stOK, schedule: "other", at: "01 10:00:00"}, {id: "D1", status: stOK, schedule: "s1", at: "02 10:00:00"},
				{id: "D2", status: stOK, schedule: "s1", at: "03 10:00:00"}}, "s1", "D1"},
		{"scoped to a schedule: the account's newest succeeded stays even if it is the schedule's",
			[]fRow{{id: "O", status: stOK, schedule: "other", at: "01 10:00:00"}, {id: "D1", status: stOK, schedule: "s1", at: "02 10:00:00"}}, "s1", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, raw := newForgettableDB(t)
			seedForgettable(t, raw, tc.rows...)
			got, err := repo.OldestForgettable(context.Background(), "u1", tc.schedule)
			if tc.want == "" {
				require.ErrorIs(t, err, repository.ErrNotFound)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got.ID)
		})
	}
}

const stCancelled = models.BackupJobStatusCancelled

// The finished count is what the limit measures: succeeded and partial
// account backups of the user, nothing in flight, failed, cancelled, another
// user's, or a restore.
func TestBackupJob_CountFinishedForUser(t *testing.T) {
	repo, raw := newForgettableDB(t)
	seedForgettable(t, raw,
		fRow{id: "S", status: stOK, at: "01 10:00:00"},
		fRow{id: "P", status: stPartial, at: "02 10:00:00"},
		fRow{id: "Q", status: stQueued, at: "03 10:00:00"},
		fRow{id: "R", status: stRunning, at: "04 10:00:00"},
		fRow{id: "F", status: stFailed, at: "05 10:00:00"},
		fRow{id: "C", status: stCancelled, at: "06 10:00:00"},
		fRow{id: "O", user: "u2", status: stOK, at: "07 10:00:00"},
		fRow{id: "X", kind: models.BackupJobKindAccountRestore, status: stOK, at: "08 10:00:00"},
	)
	n, err := repo.CountFinishedForUser(context.Background(), "u1")
	require.NoError(t, err)
	require.EqualValues(t, 2, n)
}
