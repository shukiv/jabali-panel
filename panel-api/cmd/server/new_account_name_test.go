package main

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/spf13/cobra"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/config"
)

// mockSharedDB points sharedDB at a mock that answers nothing but the version
// probe: any row read is an empty result and any write fails the test.
func mockSharedDB(t *testing.T) sqlmock.Sqlmock {
	t.Helper()
	savedDB, savedCfg, savedAgent := sharedDB, sharedCfg, sharedAgent
	t.Cleanup(func() { sharedDB, sharedCfg, sharedAgent = savedDB, savedCfg, savedAgent })
	raw, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	mock.ExpectQuery(regexp.QuoteMeta("SELECT VERSION()")).
		WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("10.11.6-MariaDB"))
	gdb, err := gorm.Open(mysql.New(mysql.Config{Conn: raw}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sharedDB = gdb
	sharedCfg = &config.Config{}
	sharedAgent = nil
	return mock
}

const poolShapedName = "bob-s01hv3k8n5q7r2m4t6w9x0y1z2a"

func TestEnsurePanelUserRow_RefusesANameBeforeTheRow(t *testing.T) {
	mock := mockSharedDB(t)
	mock.ExpectQuery("users").WillReturnRows(sqlmock.NewRows([]string{"id"}))
	err := ensurePanelUserRow(context.Background(), &cobra.Command{},
		accountRestoreUserBlock{ID: "01HX0000000000000000000000", Username: poolShapedName}, "")
	if err == nil || !strings.Contains(err.Error(), "is not allowed") {
		t.Fatalf("err = %v, want a refused-name error", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("no row may be written: %v", err)
	}
}

func TestCreateUserDirect_RefusesANameBeforeTheRow(t *testing.T) {
	mockSharedDB(t)
	_, _, err := createUserDirect(context.Background(), cliUserInput{
		Username: poolShapedName, Password: "a-long-enough-password-1",
	})
	if err == nil || !strings.Contains(err.Error(), "is not allowed") {
		t.Fatalf("err = %v, want a refused-name error", err)
	}
}

func TestEnsurePanelUserRow_RefusesReservedNewNamesBeforeTheRow(t *testing.T) {
	for _, name := range []string{"jabali-x", "docker"} {
		mock := mockSharedDB(t)
		mock.ExpectQuery("users").WillReturnRows(sqlmock.NewRows([]string{"id"}))
		err := ensurePanelUserRow(context.Background(), &cobra.Command{},
			accountRestoreUserBlock{ID: "01HX0000000000000000000000", Username: name}, "")
		if err == nil || !strings.Contains(err.Error(), "is not allowed") {
			t.Fatalf("%s: err = %v, want a refused-name error", name, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("%s: no row may be written: %v", name, err)
		}
	}
}

func TestEnsurePanelUserRow_OrdinaryNameGetsPastTheNameCheck(t *testing.T) {
	mock := mockSharedDB(t)
	mock.ExpectQuery("users").WillReturnRows(sqlmock.NewRows([]string{"id"}))
	err := ensurePanelUserRow(context.Background(), &cobra.Command{},
		accountRestoreUserBlock{ID: "01HX0000000000000000000000", Username: "shop1"}, "")
	if err != nil && strings.Contains(err.Error(), "is not allowed") {
		t.Fatalf("an ordinary name was refused: %v", err)
	}
}
