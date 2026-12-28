package commands

import (
	"encoding/json"
	"reflect"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

// The reply of backup.restore carries the claims of backup.restore_from_tar in
// mode=upload, under the same JSON names; an own-server restore's reply has
// none of them.

var claimKeys = []string{
	"restored_databases", "restored_docker_slugs", "archive_mariadb_databases",
	"archive_postgres_databases", "ftp_passwords_staged",
}

func replyKeys(t *testing.T, v any) map[string]json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestBackupRestoreResult_UploadModeCarriesTheClaims(t *testing.T) {
	enf, err := restoreEnforcementFromParams(migrationParams(t, nil), "newacct")
	if err != nil {
		t.Fatal(err)
	}
	r := newBackupRestoreResult("job", backup.ManifestUser{}, enf)
	r.setClaims(&restoreClaims{
		Databases: []string{"newacct_wp"}, DockerSlugs: []string{"gitea"},
		ArchiveMariaDBs: []string{"newacct_wp"}, ArchivePostgresDBs: []string{"newacct_pg"},
	})
	r.FTPPasswordsStaged = []string{"newacct_web"}

	m := replyKeys(t, r)
	want := map[string]string{
		"restored_databases": `["newacct_wp"]`, "restored_docker_slugs": `["gitea"]`,
		"archive_mariadb_databases": `["newacct_wp"]`, "archive_postgres_databases": `["newacct_pg"]`,
		"ftp_passwords_staged": `["newacct_web"]`,
	}
	for k, v := range want {
		if string(m[k]) != v {
			t.Errorf("%s = %s, want %s", k, m[k], v)
		}
	}

	// Under the same names backup.restore_from_tar uses.
	tar := replyKeys(t, backupRestoreFromTarResult{})
	for _, k := range claimKeys[2:] {
		if _, ok := tar[k]; !ok {
			t.Errorf("restore_from_tar's reply has no %s: the two replies no longer share their names", k)
		}
	}
}

func TestBackupRestoreResult_UploadModeListsAreNeverMissing(t *testing.T) {
	enf, err := restoreEnforcementFromParams(migrationParams(t, nil), "newacct")
	if err != nil {
		t.Fatal(err)
	}
	r := newBackupRestoreResult("job", backup.ManifestUser{}, enf)
	r.setClaims(&restoreClaims{})
	m := replyKeys(t, r)
	for _, k := range claimKeys[2:] {
		if string(m[k]) != "[]" {
			t.Errorf("%s = %s, want an empty list (a missing one reads as an older agent)", k, m[k])
		}
	}
}

func TestBackupRestoreResult_OwnServerRestoreHasNoClaims(t *testing.T) {
	r := newBackupRestoreResult("job", backup.ManifestUser{}, restoreEnforcement{})
	m := replyKeys(t, r)
	for _, k := range claimKeys {
		if _, ok := m[k]; ok {
			t.Errorf("an own-server restore's reply has %s", k)
		}
	}
	if !reflect.DeepEqual(m["upload_confinement_enforced"], json.RawMessage("false")) {
		t.Errorf("upload_confinement_enforced = %s, want false", m["upload_confinement_enforced"])
	}
}
