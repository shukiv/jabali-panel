package repository_test

import (
	"context"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// GH #2846: the two writers touch one column each, so a settings change or a
// zone move can never undo a concurrent full-row save.

func TestDNSZoneSetPublishedIn_WritesOnlyThatColumn(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewDNSZoneRepository(gdb)
	parent := "zone-parent"

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("UPDATE `dns_zones` SET `published_in_zone_id`=? WHERE id = ?")).
		WithArgs("zone-parent", "zone-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, repo.SetPublishedIn(context.Background(), "zone-1", &parent))

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("UPDATE `dns_zones` SET `published_in_zone_id`=? WHERE id = ?")).
		WithArgs(nil, "zone-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, repo.SetPublishedIn(context.Background(), "zone-1", nil))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestDomainSetDNSInParentZone_NilWritesNull(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewDomainRepository(gdb)
	yes := true

	mock.ExpectBegin()
	mock.ExpectExec("UPDATE `domains` SET `dns_in_parent_zone`=\\?,`updated_at`=\\? WHERE id = \\?").
		WithArgs(true, sqlmock.AnyArg(), "dom-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, repo.SetDNSInParentZone(context.Background(), "dom-1", &yes))

	mock.ExpectBegin()
	mock.ExpectExec("UPDATE `domains` SET `dns_in_parent_zone`=\\?,`updated_at`=\\? WHERE id = \\?").
		WithArgs(nil, sqlmock.AnyArg(), "dom-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, repo.SetDNSInParentZone(context.Background(), "dom-1", nil))

	mock.ExpectBegin()
	mock.ExpectExec("UPDATE `domains`").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()
	require.ErrorIs(t, repo.SetDNSInParentZone(context.Background(), "missing", nil), repository.ErrNotFound)
	require.NoError(t, mock.ExpectationsWereMet())
}
