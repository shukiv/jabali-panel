package repository

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestBackgroundWorkerCreate_DisabledPersists(t *testing.T) {
	db, mock, raw := newMockCronDB(t)
	defer raw.Close()
	repo := NewBackgroundWorkerRepository(db)
	now := time.Now()
	w := &models.BackgroundWorker{
		ID: "w1", UserID: "u1", Name: "queue", Argv: []string{"php", "artisan"},
		Workdir: "/home/alice", Restart: "on-failure", RestartSec: 5,
		Enabled: false, CreatedAt: now, UpdatedAt: now,
	}
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta("INSERT INTO `background_workers` (`id`,`user_id`,`name`,`argv`,`workdir`,`env_enc`,`restart`,`restart_sec`,`memory_max_mb`,`cpu_quota_pct`,`enabled`,`last_error`,`created_at`,`updated_at`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?) RETURNING `created_at`,`updated_at`")).
		WithArgs("w1", "u1", "queue", `["php","artisan"]`, "/home/alice", []byte(nil), "on-failure", 5, nil, nil, false, nil, sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"created_at", "updated_at"}).AddRow(now, now))
	mock.ExpectCommit()
	require.NoError(t, repo.Create(context.Background(), w))
	require.NoError(t, mock.ExpectationsWereMet())
}

// Update writes a fixed column list; this pins it so a new column that is
// left out of Update fails here instead of being dropped silently.
func TestBackgroundWorkerUpdate_WritesEveryColumn(t *testing.T) {
	db, mock, raw := newMockCronDB(t)
	defer raw.Close()
	repo := NewBackgroundWorkerRepository(db)
	mem := 256
	w := &models.BackgroundWorker{
		ID: "w1", Name: "queue", Argv: []string{"node", "a.js"}, Workdir: "/home/alice/app",
		EnvEnc: []byte{1, 2}, Restart: "always", RestartSec: 9, MemoryMaxMB: &mem, Enabled: true,
	}
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("UPDATE `background_workers` SET `argv`=?,`cpu_quota_pct`=?,`enabled`=?,`env_enc`=?,`last_error`=?,`memory_max_mb`=?,`name`=?,`restart`=?,`restart_sec`=?,`updated_at`=?,`workdir`=? WHERE id = ?")).
		WithArgs(`["node","a.js"]`, nil, true, []byte{1, 2}, nil, 256, "queue", "always", 9, sqlmock.AnyArg(), "/home/alice/app", "w1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, repo.Update(context.Background(), w))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestBackgroundWorkerUpdate_MissingRow(t *testing.T) {
	db, mock, raw := newMockCronDB(t)
	defer raw.Close()
	repo := NewBackgroundWorkerRepository(db)
	mock.ExpectBegin()
	mock.ExpectExec("UPDATE `background_workers`").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()
	mock.ExpectQuery("SELECT count").WillReturnRows(sqlmock.NewRows([]string{"count(*)"}).AddRow(0))
	require.ErrorIs(t, repo.Update(context.Background(), &models.BackgroundWorker{ID: "gone"}), ErrNotFound)
}

func TestBackgroundWorkerFindByID_NotFound(t *testing.T) {
	db, mock, raw := newMockCronDB(t)
	defer raw.Close()
	repo := NewBackgroundWorkerRepository(db)
	mock.ExpectQuery("SELECT \\* FROM `background_workers`").WillReturnRows(sqlmock.NewRows([]string{"id"}))
	_, err := repo.FindByID(context.Background(), "x")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestBackgroundWorkerLockOwner(t *testing.T) {
	db, mock, raw := newMockCronDB(t)
	defer raw.Close()
	repo := NewBackgroundWorkerRepository(db)
	q := regexp.QuoteMeta("SELECT id FROM users WHERE id = ? FOR UPDATE")
	mock.ExpectQuery(q).WithArgs("u1").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("u1"))
	require.NoError(t, repo.LockOwner(context.Background(), "u1"))
	mock.ExpectQuery(q).WithArgs("gone").WillReturnRows(sqlmock.NewRows([]string{"id"}))
	require.ErrorIs(t, repo.LockOwner(context.Background(), "gone"), ErrNotFound)
	require.NoError(t, mock.ExpectationsWereMet())
}

// SetLastError touches last_error alone: the apply outcome must not rewrite
// the other columns from a stale copy of the row.
func TestBackgroundWorkerSetLastError_OnlyThatColumn(t *testing.T) {
	db, mock, raw := newMockCronDB(t)
	defer raw.Close()
	repo := NewBackgroundWorkerRepository(db)
	msg := "unit failed"
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("UPDATE `background_workers` SET `last_error`=?,`updated_at`=? WHERE id = ?")).
		WithArgs(&msg, sqlmock.AnyArg(), "w1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, repo.SetLastError(context.Background(), "w1", &msg))
	require.NoError(t, mock.ExpectationsWereMet())
}
