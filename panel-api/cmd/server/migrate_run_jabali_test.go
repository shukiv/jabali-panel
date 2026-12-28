package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// A Jabali import restores a repository the source server built, so its
// backup.restore call carries the confinement of an uploaded backup file.

type jiJobs struct {
	repository.MigrationJobRepository
}

func (jiJobs) UpdateDestUser(context.Context, string, string) error              { return nil }
func (jiJobs) UpdateDestDomain(context.Context, string, string) error            { return nil }
func (jiJobs) UpdateState(context.Context, string, string, *string) error        { return nil }
func (jiJobs) CreateStage(context.Context, *models.MigrationStage) error         { return nil }
func (jiJobs) UpdateStage(context.Context, string, string, int64, *string) error { return nil }

type jiUsers struct{ repository.UserRepository }

func (jiUsers) FindByUsername(context.Context, string) (*models.User, error) {
	return nil, repository.ErrNotFound
}
func (jiUsers) FindByID(context.Context, string) (*models.User, error) {
	return nil, repository.ErrNotFound
}

type jiDomains struct {
	repository.DomainRepository
	existing map[string]string // name → owner
	err      error
}

func (r jiDomains) FindByName(_ context.Context, name string) (*models.Domain, error) {
	if r.err != nil {
		return nil, r.err
	}
	if owner, ok := r.existing[name]; ok {
		return &models.Domain{Name: name, UserID: owner}, nil
	}
	return nil, repository.ErrNotFound
}
func (r jiDomains) ListByUserID(context.Context, string, repository.ListOptions) ([]models.Domain, int64, error) {
	return nil, 0, nil
}

type jiDBs struct{ repository.DatabaseRepository }

func (jiDBs) List(context.Context, repository.ListOptions) ([]models.Database, int64, error) {
	return []models.Database{{UserID: "BOB", Name: "bob_shop"}, {UserID: "BOB", Name: "jabali_panel"}}, 2, nil
}

type jiApps struct{ repository.DockerAppRepository }

func (jiApps) ListAll(context.Context) ([]*models.DockerApp, error) {
	bob := "BOB"
	return []*models.DockerApp{{UserID: &bob, Slug: "gitea"}, {Slug: "uptime-kuma"}}, nil
}

// jiRun stages a job, runs runJabaliImport against the mock agent and returns
// the error and the mock.
func jiRun(t *testing.T, ag *agent.MockClient, domains jiDomains, target string) error {
	t.Helper()
	return jiRunPkg(t, ag, domains, target, "")
}

// jiLastAgent is the mock agent of the latest jiRunPkg.
var jiLastAgent *agent.MockClient

// jiRunPkg is jiRun with the package the admin picked for the import.
func jiRunPkg(t *testing.T, ag *agent.MockClient, domains jiDomains, target, pkg string) error {
	t.Helper()
	jiLastAgent = ag
	root := t.TempDir()
	prev := jabaliMigrationsRoot
	jabaliMigrationsRoot = root
	t.Cleanup(func() { jabaliMigrationsRoot = prev })
	prevAgent := jabaliImportAgent
	jabaliImportAgent = func() agent.AgentInterface { return ag }
	t.Cleanup(func() { jabaliImportAgent = prevAgent })

	const jobID = "01HZZZZZZZZZZZZZZZZZZZZZZZ"
	if err := os.MkdirAll(filepath.Join(root, jobID, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, jobID, "source-restic.password"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	job := &models.MigrationJob{ID: jobID, SourceKind: models.MigrationSourceJabali, SourceUser: "alice"}
	cmd := &cobra.Command{}
	return runJabaliImport(context.Background(), cmd, job, jiJobs{}, jiUsers{}, domains, jiDBs{}, jiApps{}, target, pkg, true)
}

func jiAgent(caps []string, restoreReply any) *agent.MockClient {
	ag := agent.NewMockClient()
	ag.On("agent.version", map[string]any{"capabilities": caps})
	ag.On("backup.account_list_manifests", map[string]any{
		"manifests": []map[string]any{{"snapshot_id": "snap1", "user_id": "SRCULID"}}, "total": 1})
	ag.On("backup.manifest_read", map[string]any{"domains": []string{"Mine.org", "bob.org", "new.example"}})
	ag.On("backup.restore", restoreReply)
	return ag
}

func jiCall(t *testing.T, ag *agent.MockClient, command string) map[string]any {
	t.Helper()
	for _, c := range ag.Calls() {
		if c.Command == command {
			var p map[string]any
			if err := json.Unmarshal(c.Params, &p); err != nil {
				t.Fatal(err)
			}
			return p
		}
	}
	return nil
}

func jiStrs(v any) string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

func TestRunJabaliImport_RestoreIsConfinedLikeAnUpload(t *testing.T) {
	ag := jiAgent([]string{api.CapRestoreRepoConfinement}, map[string]any{"upload_confinement_enforced": false})
	err := jiRun(t, ag, jiDomains{existing: map[string]string{"bob.org": "BOB"}}, "newacct")
	if err == nil || !strings.Contains(err.Error(), "did not confirm") {
		t.Fatalf("err = %v, want the unconfirmed restore refused", err)
	}
	p := jiCall(t, ag, "backup.restore")
	if p == nil {
		t.Fatal("backup.restore was not called")
	}
	if p["mode"] != "upload" || p["target_username"] != "newacct" || p["password_file"] == nil {
		t.Errorf("params %v: want mode=upload for the new account", p)
	}
	for k, want := range map[string]string{
		"allowed_db_names":     "",                      // the new account owns no database yet
		"foreign_db_names":     "bob_shop,jabali_panel", // every existing name is refused
		"owned_docker_slugs":   "",                      // a new account owns no app
		"foreign_docker_slugs": "gitea,uptime-kuma",     // every existing app is refused
		"allowed_mail_domains": "mine.org,new.example",  // the manifest's domains not already here
	} {
		v, ok := p[k].([]any)
		if !ok {
			t.Errorf("%s = %v, want a list (null fails closed on the agent)", k, p[k])
			continue
		}
		if got := jiStrs(v); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

func TestRunJabaliImport_RefusesAnAgentWithoutTheConfinement(t *testing.T) {
	ag := jiAgent([]string{"restore_upload_confinement"}, map[string]any{"upload_confinement_enforced": true})
	err := jiRun(t, ag, jiDomains{}, "newacct")
	if err == nil || !strings.Contains(err.Error(), "agent must be updated") {
		t.Fatalf("err = %v, want the import refused", err)
	}
	if jiCall(t, ag, "backup.restore") != nil {
		t.Error("backup.restore ran on an agent that can't confine it")
	}
}

func TestRunJabaliImport_RefusesWhenItCantListWhatExists(t *testing.T) {
	ag := jiAgent([]string{api.CapRestoreRepoConfinement}, map[string]any{"upload_confinement_enforced": true})
	err := jiRun(t, ag, jiDomains{err: errors.New("db down")}, "newacct")
	if err == nil || jiCall(t, ag, "backup.restore") != nil {
		t.Fatalf("err = %v, restore called = %v: a failed lookup must refuse the import", err, jiCall(t, ag, "backup.restore") != nil)
	}
}
