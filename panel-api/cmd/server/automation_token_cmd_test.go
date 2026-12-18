package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/config"
)

func TestAutomationTokenMint_NameConflictMessage(t *testing.T) {
	raw, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer raw.Close()
	mock.ExpectQuery(`SELECT VERSION\(\)`).WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("10.11.6-MariaDB"))
	db, err := gorm.Open(gormmysql.New(gormmysql.Config{Conn: raw}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)

	keyPath := filepath.Join(t.TempDir(), "sso.key")
	require.NoError(t, os.WriteFile(keyPath, make([]byte, 32), 0600))
	savedDB, savedCfg := sharedDB, sharedCfg
	t.Cleanup(func() { sharedDB, sharedCfg = savedDB, savedCfg })
	sharedDB = db
	sharedCfg = &config.Config{}
	sharedCfg.SSO.KeyPath = keyPath

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO `automation_tokens`").WillReturnError(&mysql.MySQLError{
		Number: 1062, Message: "Duplicate entry 'claude' for key 'uq_automation_tokens_name'",
	})
	mock.ExpectRollback()

	cmd := newAutomationTokenMintCmd()
	cmd.SetContext(context.Background())
	require.NoError(t, cmd.Flags().Set("scope", "read:status"))
	err = cmd.RunE(cmd, []string{"claude"})
	require.EqualError(t, err, "an automation token named \"claude\" already exists (revoked tokens keep their name); choose another name")
	require.NoError(t, mock.ExpectationsWereMet())
}
