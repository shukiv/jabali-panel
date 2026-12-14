package api

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type cloneDispatchInstallRepo struct {
	*mockWordPressInstallRepo
	listed  []models.ApplicationInstall
	listErr error
}

func (r *cloneDispatchInstallRepo) ListByDomainIDs(context.Context, []string) ([]models.ApplicationInstall, error) {
	return r.listed, r.listErr
}

type cloneDispatchDomainRepo struct {
	*mockDomainRepo
	domains  []models.Domain
	listErr  error
	listOpts repository.ListOptions
}

func (r *cloneDispatchDomainRepo) ListByUserID(_ context.Context, _ string, opts repository.ListOptions) ([]models.Domain, int64, error) {
	r.listOpts = opts
	return r.domains, int64(len(r.domains)), r.listErr
}

type cloneDispatchDatabaseRepo struct {
	*mockDatabaseRepo
}

func (r *cloneDispatchDatabaseRepo) FindByID(_ context.Context, id string) (*models.Database, error) {
	for i := range r.databases {
		if r.databases[i].ID == id {
			return &r.databases[i], nil
		}
	}
	return nil, repository.ErrNotFound
}

type cloneDispatchGrants struct {
	*mockDatabaseGrantRepo
	grant models.DatabaseUserGrant
}

func (r *cloneDispatchGrants) ListByDatabaseID(context.Context, string) ([]models.DatabaseUserGrant, error) {
	return []models.DatabaseUserGrant{r.grant}, nil
}

type cloneDispatchDatabaseUsers struct {
	*mockDatabaseUserRepo
	user models.DatabaseUser
}

func (r *cloneDispatchDatabaseUsers) FindByID(context.Context, string) (*models.DatabaseUser, error) {
	return &r.user, nil
}

func TestCreateCloneAndKickAgent_TransferScope(t *testing.T) {
	const sourceRoot = "/home/alice/domains/source.test/public_html"
	const destRoot = "/home/alice/domains/dest.test/public_html"
	for _, tc := range []struct {
		name             string
		subdirectory     string
		installs         []models.ApplicationInstall
		domains          []models.Domain
		wantSource       string
		wantExcludes     []string
		installListError error
		domainListError  error
		wantNoClone      bool
	}{
		{
			name:         "subdirectory source uses install path",
			subdirectory: "blog",
			installs:     []models.ApplicationInstall{{ID: "source", DomainID: "source-domain", Subdirectory: "blog"}},
			wantSource:   sourceRoot + "/blog",
		},
		{
			name: "root clone excludes source and destination installs",
			installs: []models.ApplicationInstall{
				{ID: "source", DomainID: "source-domain", Subdirectory: ""},
				{ID: "source-blog", DomainID: "source-domain", Subdirectory: "blog"},
				{ID: "dest-shop", DomainID: "dest-domain", Subdirectory: "shop"},
			},
			wantSource:   sourceRoot,
			wantExcludes: []string{"blog", "shop"},
		},
		{
			name:         "subdirectory clone ignores sibling install",
			subdirectory: "blog",
			installs: []models.ApplicationInstall{
				{ID: "source", DomainID: "source-domain", Subdirectory: "blog"},
				{ID: "dest-shop", DomainID: "dest-domain", Subdirectory: "shop"},
			},
			wantSource: sourceRoot + "/blog",
		},
		{
			name:         "nested docroot from another owner domain is excluded",
			installs:     []models.ApplicationInstall{{ID: "source", DomainID: "source-domain"}},
			domains:      []models.Domain{{ID: "nested-domain", UserID: "user1", DocRoot: destRoot + "/sub2"}},
			wantSource:   sourceRoot,
			wantExcludes: []string{"sub2"},
		},
		{
			name:             "install list error prevents app clone",
			installs:         []models.ApplicationInstall{{ID: "source", DomainID: "source-domain"}},
			installListError: errors.New("install list failed"),
			wantNoClone:      true,
		},
		{
			name:            "domain list error prevents app clone",
			installs:        []models.ApplicationInstall{{ID: "source", DomainID: "source-domain"}},
			domainListError: errors.New("domain list failed"),
			wantNoClone:     true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installs := &cloneDispatchInstallRepo{mockWordPressInstallRepo: &mockWordPressInstallRepo{}, listed: tc.installs, listErr: tc.installListError}
			_ = installs.Create(context.Background(), &models.WordPressInstall{ID: "source", UserID: "user1", DomainID: "source-domain", Subdirectory: tc.subdirectory, DBID: models.DBIDPtr("source-db")})
			_ = installs.Create(context.Background(), &models.WordPressInstall{ID: "clone", UserID: "user1", DomainID: "dest-domain", Subdirectory: tc.subdirectory, DBID: models.DBIDPtr("dest-db")})
			domains := []models.Domain{
				{ID: "source-domain", UserID: "user1", Name: "source.test", DocRoot: sourceRoot},
				{ID: "dest-domain", UserID: "user1", Name: "dest.test", DocRoot: destRoot},
			}
			domains = append(domains, tc.domains...)
			domainMap := make(map[string]*models.Domain, len(domains))
			for i := range domains {
				domainMap[domains[i].ID] = &domains[i]
			}
			domainRepo := &cloneDispatchDomainRepo{
				mockDomainRepo: &mockDomainRepo{domains: domainMap},
				domains:        domains,
				listErr:        tc.domainListError,
			}
			dbRepo := &cloneDispatchDatabaseRepo{mockDatabaseRepo: &mockDatabaseRepo{databases: []models.Database{
				{ID: "source-db", Name: "source_database"},
				{ID: "dest-db", Name: "dest_database"},
			}}}
			dbUsers := &cloneDispatchDatabaseUsers{mockDatabaseUserRepo: &mockDatabaseUserRepo{}, user: models.DatabaseUser{ID: "db-user", Username: "alice_db"}}
			agent := &mockAgent{}
			var cloneParams map[string]any
			agent.callFn = func(_ context.Context, command string, params any) (json.RawMessage, error) {
				if command == "app.clone" {
					cloneParams = params.(map[string]any)
				}
				return json.RawMessage(`{"version":"6.8"}`), nil
			}
			cfg := ApplicationHandlerConfig{
				ApplicationInstalls: installs,
				Databases:           dbRepo,
				DatabaseUsers:       dbUsers,
				DatabaseGrants:      &cloneDispatchGrants{mockDatabaseGrantRepo: &mockDatabaseGrantRepo{}, grant: models.DatabaseUserGrant{DatabaseUserID: "db-user"}},
				Domains:             domainRepo,
				Users:               &mockUserRepo{users: map[string]*models.User{"user1": {ID: "user1", Username: strPtr("alice")}}},
				Agent:               agent,
			}
			createCloneAndKickAgent(context.Background(), "clone", "source-domain", "dest-domain", "dest-db", tc.subdirectory, false, cfg)

			if tc.wantNoClone {
				if cloneParams != nil {
					t.Fatalf("app.clone called after ListByDomainIDs error: %#v", cloneParams)
				}
				if got := installs.installs["clone"].Status; got != "failed" {
					t.Fatalf("clone status = %q, want failed", got)
				}
				return
			}
			if cloneParams == nil {
				t.Fatal("app.clone was not called")
			}
			if got := cloneParams["src_docroot"]; got != tc.wantSource {
				t.Errorf("src_docroot = %v, want %q", got, tc.wantSource)
			}
			if got := cloneParams["dst_subdirectory"]; got != tc.subdirectory {
				t.Errorf("dst_subdirectory = %v, want %q", got, tc.subdirectory)
			}
			gotExcludes, ok := cloneParams["exclude_subdirectories"].([]string)
			if !ok {
				t.Fatalf("exclude_subdirectories type = %T", cloneParams["exclude_subdirectories"])
			}
			if len(gotExcludes) != len(tc.wantExcludes) {
				t.Fatalf("exclude_subdirectories = %v, want %v", gotExcludes, tc.wantExcludes)
			}
			for i := range gotExcludes {
				if gotExcludes[i] != tc.wantExcludes[i] {
					t.Fatalf("exclude_subdirectories = %v, want %v", gotExcludes, tc.wantExcludes)
				}
			}
			if domainRepo.listOpts.Limit != 0 || domainRepo.listOpts.Offset != 0 {
				t.Fatalf("ListByUserID options = %+v, want unbounded list", domainRepo.listOpts)
			}
		})
	}
}
