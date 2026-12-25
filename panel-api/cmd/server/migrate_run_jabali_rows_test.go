package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	internalbackup "git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/backupmetadata"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// A Jabali import rebuilds the panel rows of the repository's account as an
// uploaded file's: untrusted, and only for what the agent says it restored.

type jrCapture struct {
	called int
	raw    json.RawMessage
	claims *api.UploadedClaims
}

// jrRun runs the import with the metadata rebuild swapped for a recorder.
func jrRun(t *testing.T, reply map[string]any, pkg string) (*jrCapture, error) {
	t.Helper()
	c := &jrCapture{}
	prev := applyImportedMetadata
	applyImportedMetadata = func(_ context.Context, _ *cobra.Command, raw json.RawMessage, claims *api.UploadedClaims) {
		c.called++
		c.raw, c.claims = raw, claims
	}
	t.Cleanup(func() { applyImportedMetadata = prev })
	reply["upload_confinement_enforced"] = true
	ag := jiAgent([]string{api.CapRestoreRepoConfinement}, reply)
	return c, jiRunPkg(t, ag, jiDomains{}, "newacct", pkg)
}

func jrReply(metaUserID string) map[string]any {
	return map[string]any{
		"user": map[string]any{"id": "SRCULID", "username": "newacct"},
		"metadata": map[string]any{
			"user": map[string]any{"id": metaUserID, "username": "newacct", "email": "a@example.com"},
		},
		"restored_databases":         []string{"newacct_wp"},
		"restored_docker_slugs":      []string{"blog"},
		"archive_mariadb_databases":  []string{"newacct_wp"},
		"archive_postgres_databases": []string{},
		"ftp_passwords_staged":       []string{"newacct_web"},
	}
}

func TestRunJabaliImport_RowsAreRebuiltAsAnUploadedBackups(t *testing.T) {
	c, err := jrRun(t, jrReply("SRCULID"), "PKGPICKED")
	if err != nil {
		t.Fatal(err)
	}
	if c.called != 1 || c.claims == nil {
		t.Fatalf("the rebuild ran %d time(s) with claims %v, want once, untrusted", c.called, c.claims)
	}
	var d backupmetadata.Deps
	c.claims.ApplyTo(&d)
	if !d.Untrusted || d.RestoreCertificates || !d.AccountCreated || !d.RestoresDNS {
		t.Errorf("untrusted=%v certificates=%v accountCreated=%v dns=%v, want true false true true", d.Untrusted, d.RestoreCertificates, d.AccountCreated, d.RestoresDNS)
	}
	if !d.RestoredDatabases["newacct_wp"] || !d.RestoredDockerSlugs["blog"] || !d.ArchiveMariaDBs["newacct_wp"] ||
		d.ArchivePostgresDBs == nil || !d.FtpPasswordsStaged["newacct_web"] {
		t.Errorf("the reply's claims are not in the deps: %+v", d)
	}
	if d.ImportPackageID != "PKGPICKED" {
		t.Errorf("package %q, want the one the admin picked", d.ImportPackageID)
	}
	if p := jiCall(t, jiLastAgent, "backup.restore"); p["ftp_passwords"] != true {
		t.Errorf("ftp_passwords = %v: the restore creates the account, so its FTP passwords come from the file", p["ftp_passwords"])
	}
}

func TestRunJabaliImport_RefusesAnotherAccountsMetadata(t *testing.T) {
	c, err := jrRun(t, jrReply("VICTIMULID"), "")
	if err == nil || c.called != 0 {
		t.Fatalf("err = %v, rebuild ran %d time(s): metadata of another account must not be applied", err, c.called)
	}
}

// What the file lists beyond what the agent restored is not registered.
func TestRunJabaliImport_NoRowForADatabaseTheAgentDidNotRestore(t *testing.T) {
	c, err := jrRun(t, jrReply("SRCULID"), "")
	if err != nil {
		t.Fatal(err)
	}
	dbs := &jrDBs{}
	deps := backupmetadata.Deps{Users: jrUsers{}, Databases: dbs}
	c.claims.ApplyTo(&deps)
	username := "newacct"
	meta := &internalbackup.AccountMetadata{User: internalbackup.MetadataUser{ID: "SRCULID", Username: &username}}
	for i, n := range []string{"newacct_wp", "newacct_other"} {
		meta.Databases = append(meta.Databases, internalbackup.MetadataDatabase{ID: "db" + string(rune('a'+i)), Name: n, Engine: "mariadb"})
	}
	r := backupmetadata.Apply(context.Background(), meta, deps)
	if len(dbs.created) != 1 || dbs.created[0] != "newacct_wp" {
		t.Fatalf("created %v (errors %v), want only the database the agent restored", dbs.created, r.Errors)
	}
	if !strings.Contains(strings.Join(r.Errors, ";"), "newacct_other") {
		t.Errorf("errors %v should name the database that was left out", r.Errors)
	}
}

type jrUsers struct{ repository.UserRepository }

func (jrUsers) FindByID(_ context.Context, id string) (*models.User, error) {
	n := "newacct"
	return &models.User{ID: id, Username: &n}, nil
}

type jrDBs struct {
	repository.DatabaseRepository
	created []string
}

func (r *jrDBs) List(context.Context, repository.ListOptions) ([]models.Database, int64, error) {
	return nil, 0, nil
}
func (r *jrDBs) Create(_ context.Context, d *models.Database) error {
	r.created = append(r.created, d.Name)
	return nil
}

// The bundle's username is replaced by the one the account was created under.
func TestRunJabaliImport_MetadataTakesTheCreatedUsername(t *testing.T) {
	reply := jrReply("SRCULID")
	reply["metadata"].(map[string]any)["user"].(map[string]any)["username"] = "root"
	c, err := jrRun(t, reply, "")
	if err != nil || c.called != 1 {
		t.Fatalf("err = %v, rebuild ran %d time(s)", err, c.called)
	}
	var m struct {
		User struct {
			ID, Username string
		} `json:"user"`
	}
	if jerr := json.Unmarshal(c.raw, &m); jerr != nil || m.User.Username != "newacct" || m.User.ID != "SRCULID" {
		t.Fatalf("metadata user = %+v (%v), want newacct under SRCULID", m.User, jerr)
	}
}
