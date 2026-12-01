package repository_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func hostModeRows(stored ...[]driver.Value) *sqlmock.Rows {
	r := sqlmock.NewRows([]string{"id", "host", "mode", "note", "created_at", "updated_at"})
	for _, row := range stored {
		r = r.AddRow(row...)
	}
	return r
}

// List is the effective set: stored rows plus one row per waf_detect domain
// for the name and www.name. A stored row wins for its host, and the result is
// sorted by host with the domain-derived rows carrying no id.
func TestCRSHostMode_ListIsEffectiveUnion(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewCRSHostModeRepository(gdb)

	mock.ExpectQuery("SELECT \\* FROM `crs_host_modes` ORDER BY host asc").
		WillReturnRows(hostModeRows([]driver.Value{"s1", "Stored.Example", "detect", "operator", nil, nil}))
	mock.ExpectQuery("SELECT .*name.* FROM `domains` WHERE waf_detect = \\? ORDER BY name asc").
		WithArgs(true).
		WillReturnRows(sqlmock.NewRows([]string{"name"}).
			AddRow("Shop.Example").
			AddRow("Stored.Example"))

	rows, err := repo.List(context.Background())
	require.NoError(t, err)
	require.Len(t, rows, 4)

	require.Equal(t, "shop.example", rows[0].Host)
	require.Equal(t, "detect", rows[0].Mode)
	require.Empty(t, rows[0].ID)

	require.Equal(t, "stored.example", rows[1].Host)
	require.Equal(t, "operator", rows[1].Note, "the stored row must win over the domain switch")
	require.Equal(t, "s1", rows[1].ID)

	require.Equal(t, "www.shop.example", rows[2].Host)
	require.Equal(t, "www.stored.example", rows[3].Host)
	require.Equal(t, "Edit Domain → Security: detection-only", rows[3].Note)
	require.Empty(t, rows[3].ID)

	require.NoError(t, mock.ExpectationsWereMet())
}

// ListStored is the table only, for callers that mutate stored rows.
func TestCRSHostMode_ListStoredExcludesDomainHosts(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewCRSHostModeRepository(gdb)

	mock.ExpectQuery("SELECT \\* FROM `crs_host_modes` ORDER BY host asc").
		WillReturnRows(hostModeRows([]driver.Value{"s1", "stored.example", "detect", "operator", nil, nil}))

	rows, err := repo.ListStored(context.Background())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "s1", rows[0].ID)
	require.NoError(t, mock.ExpectationsWereMet())
}

// A failed domains read never returns a partial set: callers leave the live
// file as-is on error.
func TestCRSHostMode_ListDomainReadFailureIsAnError(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewCRSHostModeRepository(gdb)

	mock.ExpectQuery("SELECT \\* FROM `crs_host_modes` ORDER BY host asc").
		WillReturnRows(hostModeRows([]driver.Value{"s1", "stored.example", "detect", "operator", nil, nil}))
	mock.ExpectQuery("SELECT .*name.* FROM `domains` WHERE waf_detect = \\?").
		WillReturnError(errors.New("domains down"))

	rows, err := repo.List(context.Background())
	require.Error(t, err)
	require.Nil(t, rows)
	require.NoError(t, mock.ExpectationsWereMet())
}
