package repository

import (
	"context"
	"database/sql/driver"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// GH #2907: tenants' own backup destinations. Every query is scoped to the
// owner, the cap is decided under the owner's row lock, and a cleared secret
// or host key is written as NULL.

const tbdOwner = "01HZUSER00000000000000000A"

func tbdRow() *models.UserBackupDestination {
	return &models.UserBackupDestination{
		ID: "01HZDEST00000000000000000A", UserID: tbdOwner, Name: "offsite", Kind: "s3",
		S3Endpoint: "https://s3.example.com", S3Bucket: "bkt", S3AccessKeyID: "AK",
		SecretEnc: []byte("sealed-secret"), RepoPasswordEnc: []byte("sealed-repo-pw"),
	}
}

func TestUserBackupDestination_ReadsAreScopedToTheOwner(t *testing.T) {
	db, mock, raw := newMockDB(t)
	defer raw.Close()
	r := NewUserBackupDestinationRepository(db)

	mock.ExpectQuery("SELECT \\* FROM `user_backup_destinations` WHERE user_id = \\? ORDER BY created_at, id").
		WithArgs(tbdOwner).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	_, err := r.List(context.Background(), tbdOwner)
	require.NoError(t, err)

	mock.ExpectQuery("SELECT \\* FROM `user_backup_destinations` WHERE id = \\? AND user_id = \\?").
		WithArgs("someone-elses-row", tbdOwner, 1).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	_, err = r.Get(context.Background(), tbdOwner, "someone-elses-row")
	require.ErrorIs(t, err, ErrNotFound)

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUserBackupDestination_DeleteIsScopedAndMissingIsNotFound(t *testing.T) {
	db, mock, raw := newMockDB(t)
	defer raw.Close()
	r := NewUserBackupDestinationRepository(db)

	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM `user_backup_destinations` WHERE id = \\? AND user_id = \\?").
		WithArgs("x", tbdOwner).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()
	require.ErrorIs(t, r.Delete(context.Background(), tbdOwner, "x"), ErrNotFound)

	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM `user_backup_destinations` WHERE id = \\? AND user_id = \\?").
		WithArgs("y", tbdOwner).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, r.Delete(context.Background(), tbdOwner, "y"))
	require.NoError(t, mock.ExpectationsWereMet())
}

// The cap holds only if the owner's users row is locked before the count:
// lock, count, insert, in that order, in one transaction.
func TestUserBackupDestinationCreate_LocksTheOwnerThenCountsThenInserts(t *testing.T) {
	db, mock, raw := newMockDB(t)
	defer raw.Close()

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT `id` FROM `users` WHERE id = \\? .*FOR UPDATE").
		WithArgs(tbdOwner, 1).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(tbdOwner))
	mock.ExpectQuery("SELECT count\\(\\*\\) FROM `user_backup_destinations` WHERE user_id = \\?").
		WithArgs(tbdOwner).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(4))
	mock.ExpectExec("INSERT INTO `user_backup_destinations`").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	require.NoError(t, NewUserBackupDestinationRepository(db).Create(context.Background(), tbdRow(), 5))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUserBackupDestinationCreate_AtTheCapInsertsNothing(t *testing.T) {
	db, mock, raw := newMockDB(t)
	defer raw.Close()

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT `id` FROM `users` WHERE id = \\? .*FOR UPDATE").
		WithArgs(tbdOwner, 1).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(tbdOwner))
	mock.ExpectQuery("SELECT count\\(\\*\\) FROM `user_backup_destinations` WHERE user_id = \\?").
		WithArgs(tbdOwner).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(5))
	mock.ExpectRollback()

	err := NewUserBackupDestinationRepository(db).Create(context.Background(), tbdRow(), 5)
	require.ErrorIs(t, err, ErrUserBackupDestinationLimit)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUserBackupDestinationCreate_DuplicateNameIsConflict(t *testing.T) {
	db, mock, raw := newMockDB(t)
	defer raw.Close()

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT `id` FROM `users` WHERE id = \\? .*FOR UPDATE").
		WithArgs(tbdOwner, 1).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(tbdOwner))
	mock.ExpectQuery("SELECT count\\(\\*\\) FROM `user_backup_destinations`").
		WithArgs(tbdOwner).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectExec("INSERT INTO `user_backup_destinations`").
		WillReturnError(&mysql.MySQLError{Number: 1062, Message: "Duplicate entry"})
	mock.ExpectRollback()

	err := NewUserBackupDestinationRepository(db).Create(context.Background(), tbdRow(), 5)
	require.ErrorIs(t, err, ErrConflict)
}

// recordArg accepts any argument and remembers it.
type recordArg struct{ got *[]driver.Value }

func (r recordArg) Match(v driver.Value) bool { *r.got = append(*r.got, v); return true }

func tbdExpectUpdate(mock sqlmock.Sqlmock, got *[]driver.Value, affected int64) {
	args := make([]driver.Value, 17) // 15 columns, then id and user_id
	for i := range args {
		args[i] = recordArg{got}
	}
	mock.ExpectBegin()
	mock.ExpectExec("UPDATE `user_backup_destinations` SET .*`secret_enc`=.*`sftp_host_key`=.* WHERE id = \\? AND user_id = \\?").
		WithArgs(args...).WillReturnResult(sqlmock.NewResult(0, affected))
	mock.ExpectCommit()
}

func countNil(vs []driver.Value) int {
	n := 0
	for _, v := range vs {
		if v == nil {
			n++
		}
	}
	return n
}

// A struct update would skip zero values and leave a cleared secret or host
// key in place; the map update writes them as NULL, scoped to id AND user.
func TestUserBackupDestinationUpdate_WritesNullForClearedColumnsAndIsScoped(t *testing.T) {
	db, mock, raw := newMockDB(t)
	defer raw.Close()

	var got []driver.Value
	tbdExpectUpdate(mock, &got, 1)
	row := tbdRow()
	row.SecretEnc = nil
	row.SFTPHostKey = nil
	require.NoError(t, NewUserBackupDestinationRepository(db).Update(context.Background(), row))
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, got, 17)
	require.Equal(t, 2, countNil(got), "secret_enc and sftp_host_key must be bound as NULL: %v", got)
	require.Equal(t, row.ID, got[15])
	require.Equal(t, tbdOwner, got[16])
}

func TestUserBackupDestinationUpdate_KeptColumnsAreNotNull(t *testing.T) {
	db, mock, raw := newMockDB(t)
	defer raw.Close()

	var got []driver.Value
	tbdExpectUpdate(mock, &got, 1)
	row := tbdRow()
	key := "ssh-ed25519 AAAA"
	row.SFTPHostKey = &key
	require.NoError(t, NewUserBackupDestinationRepository(db).Update(context.Background(), row))
	require.Equal(t, 0, countNil(got), "a kept secret and host key must be written, not NULLed: %v", got)
}

func TestUserBackupDestinationUpdate_OtherAccountsRowIsNotFound(t *testing.T) {
	db, mock, raw := newMockDB(t)
	defer raw.Close()

	var got []driver.Value
	tbdExpectUpdate(mock, &got, 0)
	require.ErrorIs(t, NewUserBackupDestinationRepository(db).Update(context.Background(), tbdRow()), ErrNotFound)
}
