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
	require.NoError(t, repo.DeleteUserAndEnsure(context.Background(), "u1", "alice", 1001, nil))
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
	require.Error(t, repo.DeleteUserAndEnsure(context.Background(), "u1", "alice", 1001, nil))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUserTeardownDeleteAndEnsureCarriesContainment(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewUserTeardownRepository(gdb)
	mock.ExpectBegin()
	// Insert args in column order (username, linux_uid, attempts, last_error,
	// last_attempt_at, created_at, contain_egress, contain_mail_domains), then
	// the five plain ON DUPLICATE assignments (attempts, created_at,
	// last_attempt_at, last_error, linux_uid). The containment columns update
	// through VALUES(col), which takes no argument.
	mock.ExpectExec("INSERT INTO `user_teardowns` .*ON DUPLICATE KEY UPDATE .*`contain_egress`=VALUES\\(`contain_egress`\\),`contain_mail_domains`=VALUES\\(`contain_mail_domains`\\)").
		WithArgs("alice", int64(1001), int64(0), "", nil, sqlmock.AnyArg(), true, `["a.example","b.example"]`,
			int64(0), sqlmock.AnyArg(), nil, "", int64(1001)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM `users` WHERE id = ?")).WithArgs("u1").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, repo.DeleteUserAndEnsure(context.Background(), "u1", "alice", 1001,
		&repository.TeardownContainment{Egress: true, MailDomains: []string{"a.example", "b.example"}}))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUserTeardownDeleteAndEnsureNilContainmentIsNullColumns(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewUserTeardownRepository(gdb)
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO `user_teardowns`").
		WithArgs("alice", int64(1001), int64(0), "", nil, sqlmock.AnyArg(), false, nil,
			int64(0), sqlmock.AnyArg(), nil, "", int64(1001)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM `users` WHERE id = ?")).WithArgs("u1").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, repo.DeleteUserAndEnsure(context.Background(), "u1", "alice", 1001, nil))
	require.NoError(t, mock.ExpectationsWereMet())
}
