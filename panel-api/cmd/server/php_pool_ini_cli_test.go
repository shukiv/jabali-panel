package main

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

// runPHPPoolIniAdd runs `jabali php pool ini add` against a sqlmock DB. The
// agent client PreRunE builds is put back afterwards.
func runPHPPoolIniAdd(t *testing.T, args ...string) (sqlmock.Sqlmock, func() error) {
	t.Helper()
	_, mock := wafDetectCLIDB(t)
	savedAgent := sharedAgent
	t.Cleanup(func() { sharedAgent = savedAgent })
	return mock, func() error {
		var out bytes.Buffer
		cmd := newPHPPoolIniAddCmd()
		cmd.SetArgs(args)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		return cmd.Execute()
	}
}

// GH #2698 follow-up: a directive the agent does not know is refused before
// anything is read or written, and the error names it.
func TestPHPPoolIniAdd_UnknownDirectiveRefused(t *testing.T) {
	mock, run := runPHPPoolIniAdd(t, "p1", "--directive", "unknown.directive", "--value", "1")
	err := run()
	require.Error(t, err)
	require.Contains(t, err.Error(), "unknown.directive")
	require.False(t, strings.HasPrefix(err.Error(), "pool not found"), "refused after a DB read: %v", err)
	require.NoError(t, mock.ExpectationsWereMet())
}

// opcache.enable given as kind value "On" is stored as the flag "on". The
// apply after the save fails here (no agent), which the command reports.
func TestPHPPoolIniAdd_FlagDirectiveAsValueSavedAsFlag(t *testing.T) {
	mock, run := runPHPPoolIniAdd(t, "p1", "--directive", "opcache.enable", "--value", "On")
	mock.ExpectQuery(regexp.QuoteMeta("SELECT * FROM `php_pools` WHERE id = ?")).
		WithArgs("p1", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id", "user_id", "php_version"}).AddRow("p1", "u1", "8.4"))
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO `php_pool_ini_overrides`")).
		WithArgs(sqlmock.AnyArg(), "p1", "opcache.enable", "on", "flag", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	err := run()
	require.Error(t, err)
	require.Contains(t, err.Error(), "override saved but apply failed")
	require.NoError(t, mock.ExpectationsWereMet())
}
