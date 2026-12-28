package repository_test

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func TestDomainTeardownGet(t *testing.T) {
	t.Run("found", func(t *testing.T) {
		gdb, mock, raw := newMockDB(t)
		defer raw.Close()
		mock.ExpectQuery(regexp.QuoteMeta("SELECT * FROM `domain_teardowns` WHERE domain_name = ? LIMIT ?")).
			WithArgs("site.org", 1).WillReturnRows(sqlmock.NewRows([]string{"domain_name", "attempts", "last_error", "created_at"}).AddRow("site.org", 2, "agent unavailable", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))
		row, err := repository.NewDomainTeardownRepository(gdb).Get(context.Background(), "site.org")
		require.NoError(t, err)
		require.NotNil(t, row)
		require.Equal(t, 2, row.Attempts)
		require.Equal(t, "agent unavailable", row.LastError)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("not found", func(t *testing.T) {
		gdb, mock, raw := newMockDB(t)
		defer raw.Close()
		mock.ExpectQuery(regexp.QuoteMeta("SELECT * FROM `domain_teardowns` WHERE domain_name = ? LIMIT ?")).
			WithArgs("site.org", 1).WillReturnRows(sqlmock.NewRows([]string{"domain_name", "attempts", "last_error", "created_at"}))
		row, err := repository.NewDomainTeardownRepository(gdb).Get(context.Background(), "site.org")
		require.NoError(t, err)
		require.Nil(t, row)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
