package repository_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// GH #2998: a delete marks the row pending; the retention counts then ignore it
// and the worker reads the due rows per destination.

var dpNow = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

func TestBackupJob_MarkDeletePending_SkipsRunningQueuedAndAlreadyPending(t *testing.T) {
	repo, raw := newForgettableDB(t)
	seedForgettable(t, raw,
		fRow{id: "ok", status: stOK, at: "01 10:00:00"},
		fRow{id: "run", status: stRunning, at: "02 10:00:00"},
		fRow{id: "que", status: stQueued, at: "03 10:00:00"},
		fRow{id: "fail", status: stFailed, at: "04 10:00:00"},
	)
	ctx := context.Background()
	n, err := repo.MarkDeletePending(ctx, []string{"ok", "run", "que", "fail"}, "admin1", dpNow)
	require.NoError(t, err)
	require.EqualValues(t, 2, n, "a succeeded and a failed backup are marked; running and queued are not")
	again, err := repo.MarkDeletePending(ctx, []string{"ok"}, "admin1", dpNow)
	require.NoError(t, err)
	require.EqualValues(t, 0, again, "an already pending row is not marked twice")
	var by string
	require.NoError(t, raw.QueryRow("SELECT delete_requested_by FROM backup_jobs WHERE id='ok'").Scan(&by))
	require.Equal(t, "admin1", by)
	n, err = repo.MarkDeletePending(ctx, nil, "", dpNow)
	require.NoError(t, err)
	require.EqualValues(t, 0, n)
}

func TestBackupJob_PendingRowsAreNotCountedNorForgotten(t *testing.T) {
	repo, raw := newForgettableDB(t)
	seedForgettable(t, raw,
		fRow{id: "a", status: stOK, at: "01 10:00:00"},
		fRow{id: "b", status: stOK, at: "02 10:00:00"},
		fRow{id: "c", status: stOK, at: "03 10:00:00"},
	)
	ctx := context.Background()
	fin, err := repo.CountFinishedForUser(ctx, "u1")
	require.NoError(t, err)
	require.EqualValues(t, 3, fin)

	_, err = repo.MarkDeletePending(ctx, []string{"a"}, "", dpNow)
	require.NoError(t, err)
	fin, _ = repo.CountFinishedForUser(ctx, "u1")
	ret, _ := repo.CountRetainedForUser(ctx, "u1")
	require.EqualValues(t, 2, fin, "a pending backup is not a finished one")
	require.EqualValues(t, 2, ret)
	oldest, err := repo.OldestForgettable(ctx, "u1", "")
	require.NoError(t, err)
	require.Equal(t, "b", oldest.ID, "retention never picks a pending row, so it never marks it twice")

	// The account's newest succeeded backup is never forgotten, and a pending
	// "newer" one is no replacement for it.
	_, err = repo.MarkDeletePending(ctx, []string{"c"}, "", dpNow)
	require.NoError(t, err)
	_, err = repo.OldestForgettable(ctx, "u1", "")
	require.ErrorIs(t, err, repository.ErrNotFound, "b is now the newest live succeeded backup and stays")
}

func TestBackupJob_PendingDeleteQueriesPerDestination(t *testing.T) {
	repo, raw := newForgettableDB(t)
	seedForgettable(t, raw,
		fRow{id: "l1", status: stOK, at: "01 10:00:00"},
		fRow{id: "d1", status: stOK, at: "02 10:00:00"},
		fRow{id: "d2", status: stOK, at: "03 10:00:00"},
		fRow{id: "keep", status: stOK, at: "04 10:00:00"},
	)
	_, err := raw.Exec("UPDATE backup_jobs SET destination_id = 'dest1' WHERE id IN ('d1','d2')")
	require.NoError(t, err)
	ctx := context.Background()
	_, err = repo.MarkDeletePending(ctx, []string{"l1", "d1", "d2"}, "", dpNow)
	require.NoError(t, err)

	dests, err := repo.ListPendingDeleteDestinations(ctx, dpNow.Add(time.Minute))
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"", "dest1"}, dests, "NULL is the default local repo, key \"\"")

	local, err := repo.ListPendingDelete(ctx, "", dpNow.Add(time.Minute), 200)
	require.NoError(t, err)
	require.Len(t, local, 1)
	require.Equal(t, "l1", local[0].ID)
	require.True(t, local[0].DeletePending())
	d1, err := repo.ListPendingDelete(ctx, "dest1", dpNow.Add(time.Minute), 1)
	require.NoError(t, err)
	require.Len(t, d1, 1, "the per-pass limit applies")

	n, err := repo.CountPendingDelete(ctx, "dest1")
	require.NoError(t, err)
	require.EqualValues(t, 2, n)
	n, err = repo.CountPendingDelete(ctx, "")
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	n, err = repo.CountPendingDeleteForUser(ctx, "u1")
	require.NoError(t, err)
	require.EqualValues(t, 3, n)
}

func TestBackupJob_RecordDeleteFailureAndBackoffWindow(t *testing.T) {
	repo, raw := newForgettableDB(t)
	seedForgettable(t, raw, fRow{id: "a", status: stOK, at: "01 10:00:00"})
	ctx := context.Background()
	_, err := repo.MarkDeletePending(ctx, []string{"a"}, "", dpNow)
	require.NoError(t, err)

	next := dpNow.Add(time.Minute)
	attempts, err := repo.RecordDeleteFailure(ctx, "a", strings.Repeat("x", 3000), next)
	require.NoError(t, err)
	require.EqualValues(t, 1, attempts)
	attempts, err = repo.RecordDeleteFailure(ctx, "a", "again", next)
	require.NoError(t, err)
	require.EqualValues(t, 2, attempts)

	due, err := repo.ListPendingDelete(ctx, "", dpNow, 10)
	require.NoError(t, err)
	require.Empty(t, due, "a row inside its backoff is not due")
	due, err = repo.ListPendingDelete(ctx, "", next, 10)
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.EqualValues(t, 2, due[0].DeleteAttempts)
	require.NotNil(t, due[0].DeleteLastError)

	_, err = repo.RecordDeleteFailure(ctx, "missing", "x", next)
	require.Error(t, err)

	require.NoError(t, repo.DeleteForgotten(ctx, []string{"a"}))
	n, _ := repo.CountPendingDelete(ctx, "")
	require.EqualValues(t, 0, n)
}

func TestBackupJob_RecordDeleteFailureCutsTheErrorTo1024(t *testing.T) {
	repo, raw := newForgettableDB(t)
	seedForgettable(t, raw, fRow{id: "a", status: stOK, at: "01 10:00:00"})
	ctx := context.Background()
	_, _ = repo.MarkDeletePending(ctx, []string{"a"}, "", dpNow)
	_, err := repo.RecordDeleteFailure(ctx, "a", strings.Repeat("é", 2000), dpNow)
	require.NoError(t, err)
	var got string
	require.NoError(t, raw.QueryRow("SELECT delete_last_error FROM backup_jobs WHERE id='a'").Scan(&got))
	require.LessOrEqual(t, len(got), 1024)
}

func TestBackupJob_DeleteForgottenOnlyDropsPendingRows(t *testing.T) {
	repo, raw := newForgettableDB(t)
	seedForgettable(t, raw, fRow{id: "live", status: stOK, at: "01 10:00:00"}, fRow{id: "gone", status: stOK, at: "02 10:00:00"})
	ctx := context.Background()
	_, _ = repo.MarkDeletePending(ctx, []string{"gone"}, "", dpNow)
	require.NoError(t, repo.DeleteForgotten(ctx, []string{"live", "gone"}))
	got, err := repo.ListByIDs(ctx, []string{"live", "gone"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "live", got[0].ID)
}
