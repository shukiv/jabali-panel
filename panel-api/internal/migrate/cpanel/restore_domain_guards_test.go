package cpanel

import (
	"context"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Permissive stores: nothing is aliased, no settings row, no containment.
type freeAliases struct{}

func (freeAliases) FindByHostname(context.Context, string) (*models.WebDomainAlias, error) {
	return nil, repository.ErrNotFound
}

type noSettings struct{}

func (noSettings) Get(context.Context) (*models.ServerSettings, error) {
	return nil, repository.ErrNotFound
}

type notContained struct {
	repository.AccountContainmentRepository
}

func (notContained) Get(context.Context, string) (*models.AccountContainment, error) {
	return nil, repository.ErrNotFound
}

func testGuards() *DomainGuards {
	return &DomainGuards{Aliases: freeAliases{}, Settings: noSettings{}, Containments: notContained{}}
}

func importDomainsT(ctx context.Context, repo repository.DomainRepository, ag agent.AgentInterface,
	parsed *ParsedTarball, uid, uname string) (*DomainImportResult, error) {
	return ImportDomainsWith(ctx, repo, ag, parsed, uid, uname, nil, testGuards())
}

func importExtrasT(ctx context.Context, d repository.DomainRepository, mb repository.MailboxRepository,
	fw repository.EmailForwarderRepository, ar repository.EmailAutoresponderRepository,
	fl repository.EmailFilterRepository, pp repository.PHPPoolRepository, ag agent.AgentInterface,
	parsed *ParsedTarball, uid, uname string, preserve bool) (*ExtrasResult, error) {
	return ImportExtrasWith(ctx, d, mb, fw, ar, fl, pp, ag, parsed, uid, uname, preserve, testGuards())
}

// guardRepo holds domains owned by other users and records created rows.
type guardRepo struct {
	repository.DomainRepository
	owned   map[string]string // name -> owner user id
	created []models.Domain
}

func (r *guardRepo) FindByName(_ context.Context, name string) (*models.Domain, error) {
	if uid, ok := r.owned[name]; ok {
		return &models.Domain{ID: "dom-" + name, Name: name, UserID: uid}, nil
	}
	return nil, repository.ErrNotFound
}

func (r *guardRepo) FindStrictSubdomains(context.Context, string) ([]models.Domain, error) {
	return nil, nil
}

func (r *guardRepo) Create(_ context.Context, d *models.Domain) error {
	r.created = append(r.created, *d)
	return nil
}

func anyHasPrefix(list []string, prefix string) bool {
	for _, s := range list {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// A domain nested under another user's domain is refused before any vhost or
// row exists; an unrelated domain in the same import is still created.
func TestImportDomains_RefusesNameUnderOtherUsersDomain(t *testing.T) {
	repo := &guardRepo{owned: map[string]string{"owned.example": "other-user"}}
	ag := &createRecordingAgent{}
	parsed := &ParsedTarball{
		ExtractDir:  t.TempDir(),
		SourceUser:  "alice",
		DomainNames: []string{"shop.owned.example", "fine.example"},
	}

	res, err := importDomainsT(context.Background(), repo, ag, parsed, "target-user", "alice")
	if err != nil {
		t.Fatalf("ImportDomains: %v", err)
	}
	if len(ag.created) != 1 || ag.created[0] != "fine.example" {
		t.Fatalf("domain.create = %v, want only [fine.example]", ag.created)
	}
	if len(repo.created) != 1 || repo.created[0].Name != "fine.example" {
		t.Fatalf("rows created = %v, want only fine.example", repo.created)
	}
	if res.Created != 1 || len(res.Failed) != 1 || !strings.Contains(res.Failed[0], "shop.owned.example") {
		t.Fatalf("Created=%d Failed=%v, want 1 created and shop.owned.example failed", res.Created, res.Failed)
	}
	if !anyHasPrefix(res.Skipped, "domain_refused:") {
		t.Fatalf("Skipped = %v, want a domain_refused: entry", res.Skipped)
	}
}

// The same rule holds for the subdomain stage.
func TestImportExtras_RefusesSubdomainUnderOtherUsersDomain(t *testing.T) {
	parsed := writeMain(t, realMainManifest) // yields staging.example-d.co.il
	repo := &guardRepo{owned: map[string]string{"example-d.co.il": "other-user"}}
	ag := &domainCreateAgent{}

	res, err := importExtrasT(context.Background(), repo, nil, nil, nil, nil, nil, ag,
		parsed, "target-user", "someuser", false)
	if err != nil {
		t.Fatalf("ImportExtras: %v", err)
	}
	if len(ag.creates) != 0 || len(repo.created) != 0 {
		t.Fatalf("vhost dispatches=%d rows=%d, want none", len(ag.creates), len(repo.created))
	}
	if res.SubdomainsCreated != 0 || !anyHasPrefix(res.Skipped, "domain_refused:") {
		t.Fatalf("SubdomainsCreated=%d Skipped=%v, want 0 and a domain_refused: entry", res.SubdomainsCreated, res.Skipped)
	}
}

// A name nested under the target user's OWN domain is a normal import.
func TestImportDomains_AllowsNameUnderOwnDomain(t *testing.T) {
	repo := &guardRepo{owned: map[string]string{"owned.example": "target-user"}}
	ag := &createRecordingAgent{}
	parsed := &ParsedTarball{ExtractDir: t.TempDir(), SourceUser: "alice", DomainNames: []string{"shop.owned.example"}}

	res, err := importDomainsT(context.Background(), repo, ag, parsed, "target-user", "alice")
	if err != nil || res.Created != 1 || len(ag.created) != 1 {
		t.Fatalf("err=%v Created=%d agent=%v, want one created", err, res.Created, ag.created)
	}
}

// containedRepo is a containment store whose Get returns a fixed record.
type containedRepo struct {
	repository.AccountContainmentRepository
	row *models.AccountContainment
	err error
}

func (c containedRepo) Get(context.Context, string) (*models.AccountContainment, error) {
	return c.row, c.err
}

// An account whose containment holds its sites offline gets no new domain,
// and a containment read error refuses too.
func TestImportDomains_ContainedTargetGetsNoDomain(t *testing.T) {
	for name, cr := range map[string]containedRepo{
		"site_offline": {row: &models.AccountContainment{SiteOffline: true}},
		"read_error":   {err: context.DeadlineExceeded},
	} {
		t.Run(name, func(t *testing.T) {
			repo := &guardRepo{}
			ag := &createRecordingAgent{}
			parsed := &ParsedTarball{ExtractDir: t.TempDir(), SourceUser: "alice", DomainNames: []string{"fine.example"}}
			res, err := ImportDomainsWith(context.Background(), repo, ag, parsed, "target-user", "alice", nil,
				&DomainGuards{Aliases: freeAliases{}, Settings: noSettings{}, Containments: cr})
			if err != nil {
				t.Fatalf("ImportDomainsWith: %v", err)
			}
			if len(ag.created) != 0 || len(repo.created) != 0 || res.Created != 0 {
				t.Fatalf("agent=%v rows=%d created=%d, want none", ag.created, len(repo.created), res.Created)
			}
			if !anyHasPrefix(res.Skipped, "domain_refused:contained:fine.example") || len(res.Failed) != 1 {
				t.Fatalf("Skipped=%v Failed=%v", res.Skipped, res.Failed)
			}
		})
	}
}

func TestImportExtras_ContainedTargetGetsNoSubdomain(t *testing.T) {
	parsed := writeMain(t, realMainManifest)
	repo := &guardRepo{}
	ag := &domainCreateAgent{}
	res, err := ImportExtrasWith(context.Background(), repo, nil, nil, nil, nil, nil, ag,
		parsed, "target-user", "someuser", false,
		&DomainGuards{Aliases: freeAliases{}, Settings: noSettings{}, Containments: containedRepo{row: &models.AccountContainment{SiteOffline: true}}})
	if err != nil {
		t.Fatalf("ImportExtrasWith: %v", err)
	}
	if len(ag.creates) != 0 || len(repo.created) != 0 || !anyHasPrefix(res.Skipped, "domain_refused:contained:") {
		t.Fatalf("dispatches=%d rows=%d Skipped=%v", len(ag.creates), len(repo.created), res.Skipped)
	}
}

// A contained account that is not held offline imports normally.
func TestImportDomains_UncontainedTargetImports(t *testing.T) {
	repo := &guardRepo{}
	ag := &createRecordingAgent{}
	parsed := &ParsedTarball{ExtractDir: t.TempDir(), SourceUser: "alice", DomainNames: []string{"fine.example"}}
	res, err := ImportDomainsWith(context.Background(), repo, ag, parsed, "target-user", "alice", nil,
		testGuards())
	if err != nil || res.Created != 1 {
		t.Fatalf("err=%v Created=%d", err, res.Created)
	}
}

// A missing name-check store would read as "no conflict": both stages refuse
// to run, and create nothing, when any store is nil.
func TestImport_RefusesWhenGuardStoresUnwired(t *testing.T) {
	full := testGuards()
	cases := map[string]*DomainGuards{
		"nil_guards":      nil,
		"nil_aliases":     {Settings: full.Settings, Containments: full.Containments},
		"nil_settings":    {Aliases: full.Aliases, Containments: full.Containments},
		"nil_containment": {Aliases: full.Aliases, Settings: full.Settings},
	}
	for name, g := range cases {
		t.Run(name+"/domains", func(t *testing.T) {
			repo := &guardRepo{}
			ag := &createRecordingAgent{}
			parsed := &ParsedTarball{ExtractDir: t.TempDir(), SourceUser: "alice", DomainNames: []string{"fine.example"}}
			if _, err := ImportDomainsWith(context.Background(), repo, ag, parsed, "target-user", "alice", nil, g); err == nil {
				t.Fatal("want an error when a guard store is nil")
			}
			if len(ag.created) != 0 || len(repo.created) != 0 {
				t.Fatalf("agent=%v rows=%d, want nothing created", ag.created, len(repo.created))
			}
		})
		t.Run(name+"/extras", func(t *testing.T) {
			repo := &guardRepo{}
			ag := &domainCreateAgent{}
			if _, err := ImportExtrasWith(context.Background(), repo, nil, nil, nil, nil, nil, ag,
				writeMain(t, realMainManifest), "target-user", "someuser", false, g); err == nil {
				t.Fatal("want an error when a guard store is nil")
			}
			if len(ag.creates) != 0 || len(repo.created) != 0 {
				t.Fatalf("dispatches=%d rows=%d, want nothing created", len(ag.creates), len(repo.created))
			}
		})
	}
}

// Fakes that embed a nil DomainRepository need the suffix lookup the name
// guard now makes.
func (*recordingDomainRepo) FindStrictSubdomains(context.Context, string) ([]models.Domain, error) {
	return nil, nil
}

func (failingDomainRepo) FindStrictSubdomains(context.Context, string) ([]models.Domain, error) {
	return nil, nil
}

func (*bindDomainRepo) FindStrictSubdomains(context.Context, string) ([]models.Domain, error) {
	return nil, nil
}
