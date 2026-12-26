package repository

import (
	"context"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// M49 (GH #170): the tenant-scoped reads must filter on user_id AND exclude the
// deleted tombstone, and FindByIDForUser must scope by owner so a tenant can't
// probe another tenant's app IDs.

func TestDockerApp_ListByUserID_FiltersOwnerAndNotDeleted(t *testing.T) {
	db, mock, raw := newMockPackageDB(t)
	defer raw.Close()
	repo := NewDockerAppRepository(db)

	mock.ExpectQuery(`SELECT \* FROM .docker_apps. WHERE user_id = \? AND status <> \?.*ORDER BY created_at DESC`).
		WithArgs("u1", "deleted").
		WillReturnRows(sqlmock.NewRows([]string{"id", "user_id", "slug", "name"}).
			AddRow("a1", "u1", "memos", "notes"))

	apps, err := repo.ListByUserID(context.Background(), "u1")
	require.NoError(t, err)
	require.Len(t, apps, 1)
	require.Equal(t, "a1", apps[0].ID)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestDockerApp_CountByUserID_ExcludesDeleted(t *testing.T) {
	db, mock, raw := newMockPackageDB(t)
	defer raw.Close()
	repo := NewDockerAppRepository(db)

	mock.ExpectQuery(`SELECT count\(\*\) FROM .docker_apps. WHERE user_id = \? AND status <> \?`).
		WithArgs("u1", "deleted").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))

	n, err := repo.CountByUserID(context.Background(), "u1")
	require.NoError(t, err)
	require.Equal(t, int64(2), n)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestDockerApp_FindByIDForUser_ScopesByOwner(t *testing.T) {
	db, mock, raw := newMockPackageDB(t)
	defer raw.Close()
	repo := NewDockerAppRepository(db)

	mock.ExpectQuery(`SELECT \* FROM .docker_apps. WHERE id = \? AND user_id = \?`).
		WithArgs("a1", "u1", 1). // First appends LIMIT 1
		WillReturnRows(sqlmock.NewRows([]string{"id", "user_id"}).AddRow("a1", "u1"))

	app, err := repo.FindByIDForUser(context.Background(), "a1", "u1")
	require.NoError(t, err)
	require.Equal(t, "a1", app.ID)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestDockerApp_FindByIDForUser_WrongOwnerIsNotFound(t *testing.T) {
	db, mock, raw := newMockPackageDB(t)
	defer raw.Close()
	repo := NewDockerAppRepository(db)

	mock.ExpectQuery(`SELECT \* FROM .docker_apps. WHERE id = \? AND user_id = \?`).
		WithArgs("a1", "intruder", 1).
		WillReturnError(sqlmock.ErrCancelled) // any miss -> translated error, nil app

	app, err := repo.FindByIDForUser(context.Background(), "a1", "intruder")
	require.Error(t, err)
	require.Nil(t, app)
	require.NoError(t, mock.ExpectationsWereMet())
}

// A host port is one per protocol on the server: 127.0.0.1:P and 0.0.0.0:P
// collide, so the allocator counts every bind interface's rows. skip lets the
// caller pass over ports it knows are taken (the request's own picks, ports
// in use on the host).
func TestDockerApp_FindFreeHostPort_CountsEveryBindInterface(t *testing.T) {
	db, mock, raw := newMockPackageDB(t)
	defer raw.Close()
	repo := NewDockerAppRepository(db)

	mock.ExpectQuery(`SELECT .host_port. FROM .docker_app_published_ports. WHERE protocol = \? ORDER BY host_port ASC`).
		WithArgs("tcp").
		WillReturnRows(sqlmock.NewRows([]string{"host_port"}).AddRow(10000).AddRow(10001))

	got, err := repo.FindFreeHostPort(context.Background(), "tcp", func(p int) bool { return p == 10002 })
	require.NoError(t, err)
	require.Equal(t, 10003, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestDockerApp_FindFreeHostPort_ExhaustedPool(t *testing.T) {
	db, mock, raw := newMockPackageDB(t)
	defer raw.Close()
	repo := NewDockerAppRepository(db)

	mock.ExpectQuery(`SELECT .host_port. FROM .docker_app_published_ports. WHERE protocol = \?`).
		WithArgs("udp").
		WillReturnRows(sqlmock.NewRows([]string{"host_port"}))

	_, err := repo.FindFreeHostPort(context.Background(), "udp", func(int) bool { return true })
	require.ErrorIs(t, err, ErrNotFound)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestDockerApp_HostPortInUse_CountsEveryBindInterface(t *testing.T) {
	db, mock, raw := newMockPackageDB(t)
	defer raw.Close()
	repo := NewDockerAppRepository(db)

	mock.ExpectQuery(`SELECT count\(\*\) FROM .docker_app_published_ports. WHERE \(protocol = \? AND host_port = \?\) AND app_id <> \?`).
		WithArgs("tcp", 10000, "a1").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))

	inUse, err := repo.HostPortInUse(context.Background(), "tcp", 10000, "a1")
	require.NoError(t, err)
	require.True(t, inUse)
	require.NoError(t, mock.ExpectationsWereMet())
}

// C2b-4: contain_stopped is written by one dedicated UPDATE of that column,
// true and false alike (a map/Updates form would drop the zero value), and the
// generic Update (Save) never touches it, so a stale row cannot rewrite it.
func TestDockerApp_SetContainStopped_WritesOnlyThatColumn(t *testing.T) {
	for _, stopped := range []bool{true, false} {
		db, mock, raw := newMockPackageDB(t)
		repo := NewDockerAppRepository(db)

		mock.ExpectBegin()
		mock.ExpectExec("^UPDATE `docker_apps` SET `contain_stopped`=\\? WHERE id = \\?$").
			WithArgs(stopped, "a1").
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()

		require.NoError(t, repo.SetContainStopped(context.Background(), "a1", stopped))
		require.NoError(t, mock.ExpectationsWereMet())
		raw.Close()
	}
}

func TestDockerApp_Update_NeverWritesContainStopped(t *testing.T) {
	var seen []string
	raw, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(func(_, actual string) error {
		seen = append(seen, actual)
		return nil
	})))
	require.NoError(t, err)
	defer raw.Close()
	mock.ExpectQuery("VERSION").WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("10.11.6-MariaDB"))
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: raw}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	repo := NewDockerAppRepository(db)

	mock.ExpectBegin()
	mock.ExpectExec("UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	app := &models.DockerApp{ID: "a1", Slug: "memos", Name: "notes", ContainStopped: true}
	require.NoError(t, repo.Update(context.Background(), app))
	require.NoError(t, mock.ExpectationsWereMet())

	var update string
	for _, q := range seen {
		if strings.HasPrefix(q, "UPDATE `docker_apps`") {
			update = q
		}
	}
	require.NotEmpty(t, update, "no UPDATE seen: %v", seen)
	require.NotContains(t, update, "contain_stopped")
}

// A deleted tombstone never holds an identity; a legacy row with an empty
// instance_slug holds its catalog slug.
func TestDockerApp_FindLiveByInstanceSlug_SkipsDeletedAndMatchesLegacy(t *testing.T) {
	db, mock, raw := newMockPackageDB(t)
	defer raw.Close()
	repo := NewDockerAppRepository(db)

	mock.ExpectQuery(`SELECT \* FROM .docker_apps. WHERE status <> \? AND \(\(instance_slug <> '' AND instance_slug = \?\) OR \(instance_slug = '' AND slug = \?\)\)`).
		WithArgs("deleted", "foo-bar", "foo-bar", 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "slug", "name", "instance_slug"}).AddRow("a1", "foo-bar", "x", ""))
	got, err := repo.FindLiveByInstanceSlug(context.Background(), "foo-bar")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, "a1", got.ID)

	mock.ExpectQuery(`SELECT \* FROM .docker_apps. WHERE status <> \?`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	got, err = repo.FindLiveByInstanceSlug(context.Background(), "nope")
	require.NoError(t, err)
	require.Nil(t, got)
	require.NoError(t, mock.ExpectationsWereMet())
}
