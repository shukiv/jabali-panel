package app

import (
	"reflect"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// movedRawRepos lists the Deps fields NewWithDeps builds from Deps.DB in
// fillRawRepos. Later PRs append to it.
var movedRawRepos = []string{"SharedResources"}

func newRawRepoDB(t *testing.T) *gorm.DB {
	t.Helper()
	raw, _, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: raw, SkipInitializeWithVersion: true}),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	return db
}

func rawRepoField(t *testing.T, d *Deps, name string) reflect.Value {
	t.Helper()
	f := reflect.ValueOf(d).Elem().FieldByName(name)
	require.True(t, f.IsValid(), "Deps has no field %s", name)
	return f
}

func TestFillRawRepos(t *testing.T) {
	for _, name := range movedRawRepos {
		t.Run(name, func(t *testing.T) {
			built := Deps{DB: newRawRepoDB(t)}
			fillRawRepos(&built)
			value := rawRepoField(t, &built, name)
			require.False(t, value.IsNil(), "fillRawRepos did not build %s", name)

			alreadySet := Deps{DB: newRawRepoDB(t)}
			rawRepoField(t, &alreadySet, name).Set(value)
			fillRawRepos(&alreadySet)
			require.Equal(t, value.Interface(), rawRepoField(t, &alreadySet, name).Interface(),
				"fillRawRepos replaced %s that was already set", name)

			var noDB Deps
			fillRawRepos(&noDB)
			require.True(t, rawRepoField(t, &noDB, name).IsNil(),
				"fillRawRepos built %s without a DB", name)
		})
	}
}
