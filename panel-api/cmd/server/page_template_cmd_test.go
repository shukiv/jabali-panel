package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// `jabali page-template set bot_challenge` saves past the API handler, so it
// applies the handler's check itself: a challenge page that cannot be solved
// is refused before anything is written.
func TestPageTemplateSet_RefusesUnusableBotChallenge(t *testing.T) {
	raw, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer raw.Close()
	mock.ExpectQuery(`SELECT VERSION\(\)`).WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("10.11.6-MariaDB"))
	db, err := gorm.Open(gormmysql.New(gormmysql.Config{Conn: raw}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	savedDB := sharedDB
	t.Cleanup(func() { sharedDB = savedDB })
	sharedDB = db

	for name, content := range map[string]string{
		"no token":       "<html><body><h1>Wait</h1></body></html>",
		"token in an if": "<html><body>{{if .Title}}{{.CrowdsecChallenge}}{{end}}</body></html>",
		"token in title": "<html><head><title>{{.CrowdsecChallenge}}</title></head><body></body></html>",
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "page.html")
			require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
			cmd := newPageTemplateSetCmd()
			require.NoError(t, cmd.Flags().Set("file", file))

			err := cmd.RunE(cmd, []string{models.PageTemplateBotChallenge})
			require.Error(t, err)
			require.Contains(t, err.Error(), "Template not saved: the page must contain {{.CrowdsecChallenge}} exactly once")
		})
	}
	// No statement reached the database.
	require.NoError(t, mock.ExpectationsWereMet())
}
