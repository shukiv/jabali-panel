package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/config"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey/sealed"
	"github.com/DATA-DOG/go-sqlmock"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestRotationRefusesActiveService(t *testing.T) {
	wasActive := rotateServiceActive
	rotateServiceActive = func() bool { return true }
	t.Cleanup(func() { rotateServiceActive = wasActive })
	if err := checkRotationService(false); err == nil || err.Error() != "stop jabali-panel first: systemctl stop jabali-panel" {
		t.Fatalf("active service error = %v", err)
	}
	if err := checkRotationService(true); err != nil {
		t.Fatalf("test override should bypass service check: %v", err)
	}
	if err := checkRotationServiceForMode(true, false); err != nil {
		t.Fatalf("dry-run should be allowed while active: %v", err)
	}
}

func TestRotateKeyStagesThenInstalls(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sso.key")
	var old, next ssokey.Key
	for i := range old {
		old[i], next[i] = 7, 8
	}
	if err := os.WriteFile(path, old[:], 0o600); err != nil {
		t.Fatal(err)
	}
	db, mock, closeDB := rotateMockDB(t)
	defer closeDB()
	mock.ExpectBegin()
	for _, entry := range sealed.Registry {
		mock.ExpectQuery("SELECT .* FROM .* WHERE " + regexp.QuoteMeta(entry.Column) + " IS NOT NULL").
			WillReturnRows(sqlmock.NewRows([]string{entry.IDColumn, entry.Column}))
	}
	mock.ExpectCommit()
	_, backup, err := rotateSSOKeyAndInstall(context.Background(), db, path, &old, &next)
	if err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, backup} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %o", p, info.Mode().Perm())
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(next[:]) {
		t.Error("key file does not contain new key")
	}
	got, err = os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(old[:]) {
		t.Error("backup does not contain old key")
	}
	if _, err := os.Stat(path + ".new"); !os.IsNotExist(err) {
		t.Errorf("recovery key remains after success: %v", err)
	}
}

func TestRotateRejectsDifferentCurrentKeyBeforeDBOrWrites(t *testing.T) {
	dir := t.TempDir()
	configured := filepath.Join(dir, "configured.key")
	other := filepath.Join(dir, "other.key")
	newPath := filepath.Join(dir, "next.key")
	var old, otherKey, next ssokey.Key
	old[0], otherKey[0], next[0] = 1, 2, 3
	for path, key := range map[string]ssokey.Key{configured: old, other: otherKey, newPath: next} {
		if err := os.WriteFile(path, key[:], 0o600); err != nil {
			t.Fatal(err)
		}
	}
	db, mock, closeDB := rotateMockDB(t)
	defer closeDB()
	setRotationGlobals(t, configured, db)
	cmd := newSSORotateKeyCmd()
	if err := cmd.Flags().Set("current-key", other); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("new-key", newPath); err != nil {
		t.Fatal(err)
	}
	err := runSSORotateKey(cmd, nil)
	want := "the panel reads its SSO key from " + configured + "; omit --current-key or point it at that file"
	if err == nil || err.Error() != want {
		t.Fatalf("rotation error = %v, want %q", err, want)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("database was accessed before rejecting the key path: %v", err)
	}
	for _, pattern := range []string{configured + ".new", configured + ".pre-rotate-*", other + ".new", other + ".pre-rotate-*"} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) != 0 {
			t.Errorf("unexpected staged key files for %q: %v", pattern, matches)
		}
	}
}

func TestRotateAllowsCurrentKeySymlinkAndInstallsAtConfiguredPath(t *testing.T) {
	dir := t.TempDir()
	configured := filepath.Join(dir, "configured.key")
	alias := filepath.Join(dir, "current-alias.key")
	newPath := filepath.Join(dir, "next.key")
	var old, next ssokey.Key
	old[0], next[0] = 4, 5
	if err := os.WriteFile(configured, old[:], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(configured, alias); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newPath, next[:], 0o600); err != nil {
		t.Fatal(err)
	}
	db, mock, closeDB := rotateMockDB(t)
	defer closeDB()
	setRotationGlobals(t, configured, db)
	mock.ExpectBegin()
	for _, entry := range sealed.Registry {
		mock.ExpectQuery("SELECT .* FROM .* WHERE " + regexp.QuoteMeta(entry.Column) + " IS NOT NULL").
			WillReturnRows(sqlmock.NewRows([]string{entry.IDColumn, entry.Column}))
	}
	mock.ExpectCommit()
	cmd := newSSORotateKeyCmd()
	if err := cmd.Flags().Set("current-key", alias); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("new-key", newPath); err != nil {
		t.Fatal(err)
	}
	if err := runSSORotateKey(cmd, nil); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(configured)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(next[:]) {
		t.Fatal("new key was not installed at the configured key path")
	}
	if _, err := os.Stat(configured + ".new"); !os.IsNotExist(err) {
		t.Fatalf("staged key remains: %v", err)
	}
	if _, err := os.Stat(alias); err != nil {
		t.Fatalf("current-key symlink was replaced or removed: %v", err)
	}
}

func setRotationGlobals(t *testing.T, configuredPath string, db *gorm.DB) {
	t.Helper()
	previousCfg, previousDB, previousActive := sharedCfg, sharedDB, rotateServiceActive
	sharedCfg = &config.Config{SSO: config.SSOConfig{KeyPath: configuredPath}}
	sharedDB = db
	rotateServiceActive = func() bool { return false }
	t.Cleanup(func() { sharedCfg, sharedDB, rotateServiceActive = previousCfg, previousDB, previousActive })
}

func TestRotationRecoveryWriteFailureDoesNotTouchDB(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sso.key")
	var old, next ssokey.Key
	old[0], next[0] = 1, 2
	if err := os.WriteFile(path, old[:], 0o600); err != nil {
		t.Fatal(err)
	}
	db, mock, closeDB := rotateMockDB(t)
	defer closeDB()
	previous := writeRecoveryKeyFile
	writeRecoveryKeyFile = func(string, []byte, os.FileInfo) error { return errors.New("injected recovery write failure") }
	t.Cleanup(func() { writeRecoveryKeyFile = previous })
	_, _, err := rotateSSOKeyAndInstall(context.Background(), db, path, &old, &next)
	if err == nil || !strings.Contains(err.Error(), "write recovery key") {
		t.Fatalf("expected recovery-file error, got %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("DB was touched before key staging: %v", err)
	}
}

func TestFailedRotationRemovesRecoveryKeyAndKeepsBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sso.key")
	var old, next ssokey.Key
	old[0], next[0] = 3, 4
	if err := os.WriteFile(path, old[:], 0o600); err != nil {
		t.Fatal(err)
	}
	db, mock, closeDB := rotateMockDB(t)
	defer closeDB()
	entry := sealed.Registry[0]
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT .* FROM .* WHERE " + regexp.QuoteMeta(entry.Column) + " IS NOT NULL").
		WillReturnRows(sqlmock.NewRows([]string{entry.IDColumn, entry.Column}).AddRow("bad-row", []byte("invalid envelope")))
	mock.ExpectRollback()
	_, backup, err := rotateSSOKeyAndInstall(context.Background(), db, path, &old, &next)
	if err == nil {
		t.Fatal("expected rotation failure")
	}
	if _, statErr := os.Stat(path + ".new"); !os.IsNotExist(statErr) {
		t.Fatalf("recovery key should be removed after rollback; stat err=%v", statErr)
	}
	if _, statErr := os.Stat(backup); statErr != nil {
		t.Fatalf("old-key backup should be retained: %v", statErr)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRotateKeyHelpNoStaleInstructions(t *testing.T) {
	cmd := newSSORotateKeyCmd()
	if strings.Contains(cmd.Long, "SIGHUP") || strings.Contains(cmd.Long, "/etc/jabali/sso_key.txt") || !strings.Contains(cmd.Long, "head -c 32 /dev/urandom") {
		t.Fatalf("rotate-key help has stale key handling guidance: %s", cmd.Long)
	}
}

func TestUpdateHelpNamesGitHubReleaseSource(t *testing.T) {
	cmd := newUpdateCmd()
	usage := cmd.Flags().Lookup("from-source").Usage
	if strings.Contains(cmd.Long, "Gitea") || strings.Contains(usage, "Gitea") || !strings.Contains(usage, "the release tarball for the update channel (GitHub Releases)") {
		t.Fatalf("update help is stale: long=%q from-source=%q", cmd.Long, usage)
	}
}

func rotateMockDB(t *testing.T) (*gorm.DB, sqlmock.Sqlmock, func()) {
	t.Helper()
	raw, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	db, err := gorm.Open(gormmysql.New(gormmysql.Config{Conn: raw, SkipInitializeWithVersion: true}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		raw.Close()
		t.Fatal(err)
	}
	return db, mock, func() { _ = raw.Close() }
}
