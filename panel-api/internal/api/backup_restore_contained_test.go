package api

import (
	"context"
	"errors"
	"strings"
	"testing"

	internalbackup "git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/backupmetadata"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// rcoDomains is a domain store that behaves like the repository for the two
// writes a metadata restore makes: Create stores every column it is given
// (is_enabled=false is turned into the column default true), Update writes only
// the three switches (contain_disabled is not in its column list).
type rcoDomains struct {
	repository.DomainRepository
	rows map[string]models.Domain
}

func (r *rcoDomains) FindByID(context.Context, string) (*models.Domain, error) {
	return nil, repository.ErrNotFound
}
func (r *rcoDomains) FindByName(context.Context, string) (*models.Domain, error) {
	return nil, repository.ErrNotFound
}
func (r *rcoDomains) FindStrictSubdomains(context.Context, string) ([]models.Domain, error) {
	return nil, nil
}
func (r *rcoDomains) Create(_ context.Context, d *models.Domain) error {
	c := *d
	c.IsEnabled = true
	r.rows[d.ID] = c
	return nil
}
func (r *rcoDomains) Update(_ context.Context, d *models.Domain) error {
	c := r.rows[d.ID]
	c.IsEnabled, c.SSLEnabled, c.WebmailEnabled = d.IsEnabled, d.SSLEnabled, d.WebmailEnabled
	r.rows[d.ID] = c
	return nil
}

type rcoUsers struct{ repository.UserRepository }

func (rcoUsers) FindByID(context.Context, string) (*models.User, error) {
	return nil, repository.ErrNotFound
}
func (rcoUsers) Create(context.Context, *models.User) error { return nil }

// restoreOneDomain runs a real metadata restore of one enabled domain through
// RestoreDomainCheck with the given containment reader, and returns the row as
// the store holds it.
func restoreOneDomain(t *testing.T, cont repository.AccountContainmentRepository) (models.Domain, bool, []string) {
	t.Helper()
	store := &rcoDomains{rows: map[string]models.Domain{}}
	deps := backupmetadata.Deps{
		Users: rcoUsers{}, Domains: store, MailAddresses: nil,
		CheckDomain: RestoreDomainCheck(store, rdcAliases{}, rdcSettings{}, rdcShared{}, nil, cont, RestoreFromOwnBackup),
	}
	uname := "alice"
	meta := &internalbackup.AccountMetadata{
		User: internalbackup.MetadataUser{ID: "u1", Email: "alice@example.com", Username: &uname},
		Domains: []internalbackup.MetadataDomain{{
			ID: "d1", Name: "shop.example.org", IsEnabled: true,
			DocRoot: "/home/alice/domains/shop.example.org/public_html",
		}},
	}
	r := backupmetadata.Apply(context.Background(), meta, deps)
	row, ok := store.rows["d1"]
	return row, ok, r.Errors
}

func TestRestoreMetadata_ContainedAccountRestoresDomainOffline(t *testing.T) {
	const warning = "domain restored offline: the account is contained (site offline); it comes back online when the containment is released"

	row, ok, errs := restoreOneDomain(t, containFake{row: &models.AccountContainment{UserID: "u1", SiteOffline: true}})
	if !ok {
		t.Fatalf("the domain must still be restored, errors %v", errs)
	}
	if row.IsEnabled || !row.ContainDisabled {
		t.Errorf("stored row is_enabled=%v contain_disabled=%v, want false/true", row.IsEnabled, row.ContainDisabled)
	}
	found := false
	for _, e := range errs {
		found = found || strings.Contains(e, warning)
	}
	if !found {
		t.Errorf("warning missing: %v", errs)
	}

	row, ok, errs = restoreOneDomain(t, containFake{})
	if !ok || !row.IsEnabled || row.ContainDisabled {
		t.Errorf("a free account: stored=%v is_enabled=%v contain_disabled=%v, want true/true/false (%v)", ok, row.IsEnabled, row.ContainDisabled, errs)
	}

	row, ok, errs = restoreOneDomain(t, containFake{err: errors.New("db down")})
	if ok {
		t.Errorf("a containment read error must refuse the domain, stored %+v", row)
	}
	refused := false
	for _, e := range errs {
		refused = refused || (strings.Contains(e, "not restored") && strings.Contains(e, "could not read the account's containment"))
	}
	if !refused {
		t.Errorf("refusal not reported: %v", errs)
	}
}

// A missing containment reader refuses, as the other nil stores do.
func TestRestoreDomainCheck_NilContainmentsRefuses(t *testing.T) {
	check := RestoreDomainCheck(rdcDomains{}, rdcAliases{}, rdcSettings{}, rdcShared{}, nil, nil, RestoreFromOwnBackup)
	if _, err := check(context.Background(), rdcRow("site.org"), "alice"); !errors.Is(err, errRestoreChecksUnwired) {
		t.Fatalf("want errRestoreChecksUnwired, got %v", err)
	}
}
