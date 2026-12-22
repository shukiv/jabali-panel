package repository_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	_ "modernc.org/sqlite"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// newLayerDB opens an in-memory SQLite database behind the MySQL dialector
// (the statements the repositories issue are valid in both) with the few
// columns the hold setters touch, so the tests read real rows back.
func newLayerDB(t *testing.T) (*gorm.DB, *sql.DB) {
	t.Helper()
	raw, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	for _, ddl := range []string{
		"CREATE TABLE domains (id TEXT PRIMARY KEY, user_id TEXT, is_enabled INTEGER NOT NULL DEFAULT 0, account_suspended INTEGER NOT NULL DEFAULT 0, is_quota_suspended INTEGER NOT NULL DEFAULT 0, contain_disabled INTEGER NOT NULL DEFAULT 0, updated_at DATETIME)",
		"CREATE TABLE python_apps (id TEXT PRIMARY KEY, user_id TEXT, suspend_stopped INTEGER NOT NULL DEFAULT 0, contain_stopped INTEGER NOT NULL DEFAULT 0)",
	} {
		_, err = raw.Exec(ddl)
		require.NoError(t, err)
	}
	gdb, err := gorm.Open(mysql.New(mysql.Config{Conn: raw, SkipInitializeWithVersion: true}),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	return gdb, raw
}

// domState is one domain row's hold markers.
type domState struct{ enabled, suspended, quota, contained bool }

func readDom(t *testing.T, raw *sql.DB, id string) domState {
	t.Helper()
	var s domState
	require.NoError(t, raw.QueryRow("SELECT is_enabled, account_suspended, is_quota_suspended, contain_disabled FROM domains WHERE id = ?", id).
		Scan(&s.enabled, &s.suspended, &s.quota, &s.contained))
	return s
}

func seedDom(t *testing.T, raw *sql.DB, id, user string, s domState) {
	t.Helper()
	_, err := raw.Exec("INSERT INTO domains (id, user_id, is_enabled, account_suspended, is_quota_suspended, contain_disabled) VALUES (?,?,?,?,?,?)",
		id, user, s.enabled, s.suspended, s.quota, s.contained)
	require.NoError(t, err)
}

func TestContainDisableByUserID_MarksEveryHeldOrEnabledRow(t *testing.T) {
	gdb, raw := newLayerDB(t)
	repo := repository.NewDomainRepository(gdb)
	ctx := context.Background()
	seedDom(t, raw, "on", "u1", domState{enabled: true})
	seedDom(t, raw, "susp", "u1", domState{suspended: true})
	seedDom(t, raw, "quota", "u1", domState{quota: true})
	seedDom(t, raw, "self", "u1", domState{}) // the tenant disabled it: no marker
	seedDom(t, raw, "other", "u2", domState{enabled: true})

	n, err := repo.ContainDisableByUserID(ctx, "u1")
	require.NoError(t, err)
	require.EqualValues(t, 3, n)
	require.Equal(t, domState{contained: true}, readDom(t, raw, "on"))
	require.Equal(t, domState{suspended: true, contained: true}, readDom(t, raw, "susp"))
	require.Equal(t, domState{quota: true, contained: true}, readDom(t, raw, "quota"))
	require.Equal(t, domState{}, readDom(t, raw, "self"))
	require.Equal(t, domState{enabled: true}, readDom(t, raw, "other"))
}

func TestContainRelease_Layering(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) (repository.DomainRepository, *sql.DB) {
		gdb, raw := newLayerDB(t)
		repo := repository.NewDomainRepository(gdb)
		seedDom(t, raw, "d", "u1", domState{enabled: true})
		seedDom(t, raw, "self", "u1", domState{})
		return repo, raw
	}

	t.Run("contain, suspend, release: still off; unsuspend: on", func(t *testing.T) {
		repo, raw := setup(t)
		_, err := repo.ContainDisableByUserID(ctx, "u1")
		require.NoError(t, err)
		_, err = repo.SuspendByUserID(ctx, "u1")
		require.NoError(t, err)
		require.Equal(t, domState{suspended: true, contained: true}, readDom(t, raw, "d"))
		_, err = repo.ContainReleaseByUserID(ctx, "u1")
		require.NoError(t, err)
		require.Equal(t, domState{suspended: true}, readDom(t, raw, "d"))
		_, err = repo.UnsuspendByUserID(ctx, "u1")
		require.NoError(t, err)
		require.Equal(t, domState{enabled: true}, readDom(t, raw, "d"))
		require.Equal(t, domState{}, readDom(t, raw, "self"))
	})

	t.Run("suspend, contain, unsuspend: still off; release: on", func(t *testing.T) {
		repo, raw := setup(t)
		_, err := repo.SuspendByUserID(ctx, "u1")
		require.NoError(t, err)
		_, err = repo.ContainDisableByUserID(ctx, "u1")
		require.NoError(t, err)
		require.Equal(t, domState{suspended: true, contained: true}, readDom(t, raw, "d"))
		_, err = repo.UnsuspendByUserID(ctx, "u1")
		require.NoError(t, err)
		require.Equal(t, domState{contained: true}, readDom(t, raw, "d"))
		_, err = repo.ContainReleaseByUserID(ctx, "u1")
		require.NoError(t, err)
		require.Equal(t, domState{enabled: true}, readDom(t, raw, "d"))
		require.Equal(t, domState{}, readDom(t, raw, "self"))
	})

	t.Run("a quota-suspended row stays off through both releases", func(t *testing.T) {
		gdb, raw := newLayerDB(t)
		repo := repository.NewDomainRepository(gdb)
		seedDom(t, raw, "q", "u1", domState{quota: true})
		_, err := repo.ContainDisableByUserID(ctx, "u1")
		require.NoError(t, err)
		_, err = repo.SuspendByUserID(ctx, "u1")
		require.NoError(t, err)
		_, err = repo.ContainReleaseByUserID(ctx, "u1")
		require.NoError(t, err)
		_, err = repo.UnsuspendByUserID(ctx, "u1")
		require.NoError(t, err)
		require.Equal(t, domState{quota: true}, readDom(t, raw, "q"))
	})
}

func TestSetContainStopped_WritesOnlyThatColumn(t *testing.T) {
	gdb, raw := newLayerDB(t)
	repo := repository.NewPythonAppRepository(gdb)
	ctx := context.Background()
	_, err := raw.Exec("INSERT INTO python_apps (id, user_id, suspend_stopped) VALUES ('a1','u1',1),('a2','u1',0)")
	require.NoError(t, err)

	require.NoError(t, repo.SetContainStopped(ctx, "a1", true))
	var c1, s1, c2 bool
	require.NoError(t, raw.QueryRow("SELECT contain_stopped, suspend_stopped FROM python_apps WHERE id='a1'").Scan(&c1, &s1))
	require.NoError(t, raw.QueryRow("SELECT contain_stopped FROM python_apps WHERE id='a2'").Scan(&c2))
	require.True(t, c1)
	require.True(t, s1)
	require.False(t, c2)

	require.NoError(t, repo.SetContainStopped(ctx, "a1", false))
	require.NoError(t, raw.QueryRow("SELECT contain_stopped FROM python_apps WHERE id='a1'").Scan(&c1))
	require.False(t, c1)
}

// A quota-held domain of a suspended account is marked by the suspension too,
// so lifting the quota while suspended leaves it off, and the unsuspend then
// brings it back.
func TestSuspend_MarksQuotaHeldRowsAndUnsuspendRestoresThem(t *testing.T) {
	gdb, raw := newLayerDB(t)
	repo := repository.NewDomainRepository(gdb)
	ctx := context.Background()
	seedDom(t, raw, "q", "u1", domState{quota: true})

	_, err := repo.SuspendByUserID(ctx, "u1")
	require.NoError(t, err)
	require.Equal(t, domState{suspended: true, quota: true}, readDom(t, raw, "q"))

	// The quota lifts while suspended (what the reconciler writes): still off.
	_, err = raw.Exec("UPDATE domains SET is_quota_suspended = 0 WHERE id = 'q'")
	require.NoError(t, err)
	require.Equal(t, domState{suspended: true}, readDom(t, raw, "q"))

	_, err = repo.UnsuspendByUserID(ctx, "u1")
	require.NoError(t, err)
	require.Equal(t, domState{enabled: true}, readDom(t, raw, "q"))
}
