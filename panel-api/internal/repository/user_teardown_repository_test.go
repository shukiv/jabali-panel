package repository_test

import (
	"context"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func TestUserTeardownDeleteAndEnsureIsOneTransaction(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewUserTeardownRepository(gdb)
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO `user_teardowns`")).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM `users` WHERE id = ?")).WithArgs("u1").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, repo.DeleteUserAndEnsure(context.Background(), "u1", "alice", 1001))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUserTeardownDeleteAndEnsureRollsBackTogether(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewUserTeardownRepository(gdb)
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO `user_teardowns`")).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM `users` WHERE id = ?")).WithArgs("u1").WillReturnError(sqlmock.ErrCancelled)
	mock.ExpectRollback()
	require.Error(t, repo.DeleteUserAndEnsure(context.Background(), "u1", "alice", 1001))
	require.NoError(t, mock.ExpectationsWereMet())
}
