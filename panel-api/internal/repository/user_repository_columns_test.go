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

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// newUserColumnsDB opens an in-memory SQLite database behind the MySQL
// dialector with the users columns the account writers touch.
func newUserColumnsDB(t *testing.T) (*gorm.DB, *sql.DB) {
	t.Helper()
	raw, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	_, err = raw.Exec("CREATE TABLE users (id TEXT PRIMARY KEY, email TEXT, name_first TEXT, name_last TEXT, password_hash TEXT, linux_uid INTEGER, package_id TEXT, updated_at DATETIME)")
	require.NoError(t, err)
	_, err = raw.Exec("INSERT INTO users (id, email, name_first, name_last, password_hash, linux_uid, package_id) VALUES ('u1','a@example.test','A','B','H1',1001,'P1')")
	require.NoError(t, err)
	gdb, err := gorm.Open(mysql.New(mysql.Config{Conn: raw, SkipInitializeWithVersion: true}),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	return gdb, raw
}

type userCols struct {
	email, first, hash string
	uid                sql.NullInt64
	pkg                sql.NullString
}

func readUserCols(t *testing.T, raw *sql.DB) userCols {
	t.Helper()
	var c userCols
	require.NoError(t, raw.QueryRow("SELECT email, name_first, password_hash, linux_uid, package_id FROM users WHERE id = 'u1'").
		Scan(&c.email, &c.first, &c.hash, &c.uid, &c.pkg))
	return c
}

func TestUserRepository_UpdateLeavesPlanUIDAndHashAlone(t *testing.T) {
	gdb, raw := newUserColumnsDB(t)
	repo := repository.NewUserRepository(gdb)
	p0, uid := "P0", uint32(2002)
	stale := &models.User{ID: "u1", Email: "a@example.test", NameFirst: "N", NameLast: "B", PasswordHash: "H2", LinuxUID: &uid, PackageID: &p0}
	require.NoError(t, repo.Update(context.Background(), stale))
	got := readUserCols(t, raw)
	require.Equal(t, "N", got.first)
	require.Equal(t, "H1", got.hash)
	require.EqualValues(t, 1001, got.uid.Int64)
	require.Equal(t, "P1", got.pkg.String)
}

func TestUserRepository_SingleColumnWriters(t *testing.T) {
	ctx := context.Background()
	gdb, raw := newUserColumnsDB(t)
	repo := repository.NewUserRepository(gdb)

	require.NoError(t, repo.SetPasswordHash(ctx, "u1", "H3"))
	got := readUserCols(t, raw)
	require.Equal(t, userCols{email: "a@example.test", first: "A", hash: "H3", uid: sql.NullInt64{Int64: 1001, Valid: true}, pkg: sql.NullString{String: "P1", Valid: true}}, got)

	uid := uint32(3003)
	require.NoError(t, repo.SetLinuxUID(ctx, "u1", &uid))
	got = readUserCols(t, raw)
	require.EqualValues(t, 3003, got.uid.Int64)
	require.Equal(t, "H3", got.hash)
	require.Equal(t, "P1", got.pkg.String)

	p2 := "P2"
	require.NoError(t, repo.SetPackageID(ctx, "u1", &p2))
	got = readUserCols(t, raw)
	require.Equal(t, "P2", got.pkg.String)
	require.EqualValues(t, 3003, got.uid.Int64)
	require.Equal(t, "H3", got.hash)

	require.NoError(t, repo.SetPackageID(ctx, "u1", nil))
	require.False(t, readUserCols(t, raw).pkg.Valid)
}

func TestUserRepository_SingleColumnWritersUnknownID(t *testing.T) {
	ctx := context.Background()
	gdb, _ := newUserColumnsDB(t)
	repo := repository.NewUserRepository(gdb)
	uid, pkg := uint32(1), "P"
	require.ErrorIs(t, repo.SetPasswordHash(ctx, "nope", "H"), repository.ErrNotFound)
	require.ErrorIs(t, repo.SetLinuxUID(ctx, "nope", &uid), repository.ErrNotFound)
	require.ErrorIs(t, repo.SetPackageID(ctx, "nope", &pkg), repository.ErrNotFound)
}

func TestUserRepository_FindAllByEmail(t *testing.T) {
	ctx := context.Background()
	gdb, raw := newUserColumnsDB(t)
	_, err := raw.Exec("INSERT INTO users (id, email) VALUES ('u0','a@example.test'),('u2','a@example.test'),('u3','b@example.test')")
	require.NoError(t, err)
	repo := repository.NewUserRepository(gdb)
	rows, err := repo.FindAllByEmail(ctx, "a@example.test", 2)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, "u0", rows[0].ID)
	require.Equal(t, "u1", rows[1].ID)
	rows, err = repo.FindAllByEmail(ctx, "none@example.test", 2)
	require.NoError(t, err)
	require.Empty(t, rows)
}
