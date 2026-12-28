package backupmetadata

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	internalbackup "git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Reseller packages P1b: the package of an account a restore creates is
// decided before anything is created. The backup's package is used only when
// it is an existing admin package now; a reseller's own package or one that
// is gone falls back to the server's default package, and without a usable
// default the account is refused with no row and no sign-in identity.

const (
	rpResellerID = "01RPRESELLER00000000000000"
	rpAdminPkg   = "01RPADMINPKG00000000000000"
	rpOwnedPkg   = "01RPOWNEDPKG00000000000000"
	rpDefaultPkg = "01RPDEFAULTPKG000000000000"
	rpOwnedDef   = "01RPOWNEDDEFAULT0000000000"
	rpGonePkg    = "01RPGONEPKG000000000000000"
)

func rpStr(s string) *string { return &s }

// rpUsers forces the create path for the restored account, resolves the
// reseller's row, and keeps the row Apply created. order records the steps.
type rpUsers struct {
	repository.UserRepository
	reseller *models.User
	created  []*models.User
	order    *[]string
}

func (r *rpUsers) FindByID(_ context.Context, id string) (*models.User, error) {
	if r.reseller != nil && id == r.reseller.ID {
		return r.reseller, nil
	}
	return nil, repository.ErrNotFound
}
func (r *rpUsers) Create(_ context.Context, u *models.User) error {
	*r.order = append(*r.order, "create user row")
	r.created = append(r.created, u)
	return nil
}

type rpKratos struct {
	recordingKratos
	order *[]string
}

func (k *rpKratos) CreateIdentityWithPassword(ctx context.Context, tr kratosclient.AdminTraits, hash string) (string, error) {
	*k.order = append(*k.order, "create kratos identity")
	return k.recordingKratos.CreateIdentityWithPassword(ctx, tr, hash)
}

type rpPackages struct {
	repository.PackageRepository
	byID map[string]*models.HostingPackage
	err  error
}

func (r rpPackages) FindByID(_ context.Context, id string) (*models.HostingPackage, error) {
	if r.err != nil {
		return nil, r.err
	}
	if p, ok := r.byID[id]; ok {
		return p, nil
	}
	return nil, repository.ErrNotFound
}

type rpSettings struct {
	def *string
	err error
}

func (s rpSettings) Get(context.Context) (*models.ServerSettings, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &models.ServerSettings{ID: 1, DefaultPackageID: s.def}, nil
}

type rpAudit struct{ events []*models.AuditEvent }

func (a *rpAudit) Record(e *models.AuditEvent) { a.events = append(a.events, e) }

type rpFixture struct {
	users  *rpUsers
	kratos *rpKratos
	audit  *rpAudit
	order  []string
	deps   Deps
}

func newRPFixture(defaultPkg *string) *rpFixture {
	f := &rpFixture{audit: &rpAudit{}}
	f.users = &rpUsers{order: &f.order, reseller: &models.User{ID: rpResellerID, Username: rpStr("zipora"), IsReseller: true}}
	f.kratos = &rpKratos{order: &f.order}
	f.deps = Deps{
		Users:        f.users,
		KratosClient: f.kratos,
		Packages: rpPackages{byID: map[string]*models.HostingPackage{
			rpAdminPkg:   {ID: rpAdminPkg, Name: "Tier 2"},
			rpDefaultPkg: {ID: rpDefaultPkg, Name: "Tier 3"},
			rpOwnedPkg:   {ID: rpOwnedPkg, Name: "Zipora Small", OwnerResellerID: rpStr(rpResellerID), BasePackageID: rpStr(rpAdminPkg)},
			rpOwnedDef:   {ID: rpOwnedDef, Name: "Zipora Default", OwnerResellerID: rpStr(rpResellerID), BasePackageID: rpStr(rpAdminPkg)},
		}},
		ServerSettings: rpSettings{def: defaultPkg},
		Audit:          f.audit,
	}
	return f
}

func rpMeta(pkg *string) *internalbackup.AccountMetadata {
	return &internalbackup.AccountMetadata{User: internalbackup.MetadataUser{
		ID: "u-restored", Username: rpStr("web1"),
		// A realistic-length hash, so the sign-in identity would be created.
		PasswordHash: "$2a$10$" + strings.Repeat("a", 53),
		PackageID:    pkg,
	}}
}

// requireNothingCreated: the refusal left no user row and no Kratos identity.
func requireNothingCreated(t *testing.T, f *rpFixture, r ApplyResult, wantInError string) {
	t.Helper()
	if len(f.users.created) != 0 {
		t.Fatalf("no user row may be created, got %d", len(f.users.created))
	}
	if f.kratos.mints != 0 || len(f.order) != 0 {
		t.Fatalf("no Kratos identity may be created on a refusal, got %d (%v)", f.kratos.mints, f.order)
	}
	if r.UserCreated {
		t.Fatal("UserCreated must be false")
	}
	if len(f.audit.events) != 0 {
		t.Fatalf("a refusal records no fallback, got %d event(s)", len(f.audit.events))
	}
	joined := strings.Join(r.Errors, "\n")
	if !strings.Contains(joined, wantInError) || !strings.Contains(joined, "was not created") {
		t.Fatalf("want an error with %q and \"was not created\", got %v", wantInError, r.Errors)
	}
}

func TestApplyRestore_AdminPackageIsKept(t *testing.T) {
	f := newRPFixture(rpStr(rpDefaultPkg))
	r := Apply(context.Background(), rpMeta(rpStr(rpAdminPkg)), f.deps)

	if len(r.Errors) != 0 || len(r.Warnings) != 0 {
		t.Fatalf("want a clean apply, got errors %v warnings %v", r.Errors, r.Warnings)
	}
	if len(f.users.created) != 1 || f.users.created[0].PackageID == nil || *f.users.created[0].PackageID != rpAdminPkg {
		t.Fatalf("the account keeps the backup's admin package, got %+v", f.users.created)
	}
	if len(f.audit.events) != 0 {
		t.Fatalf("no fallback to record, got %d event(s)", len(f.audit.events))
	}
	// The package is decided first; the identity comes before the row.
	if want := []string{"create kratos identity", "create user row"}; strings.Join(f.order, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", f.order, want)
	}
}

// A backup with no package still creates an account with none (#282).
func TestApplyRestore_NoPackageStaysNoPackage(t *testing.T) {
	f := newRPFixture(rpStr(rpDefaultPkg))
	r := Apply(context.Background(), rpMeta(nil), f.deps)
	if len(r.Errors) != 0 || len(r.Warnings) != 0 || len(f.users.created) != 1 || f.users.created[0].PackageID != nil {
		t.Fatalf("want one account with no package, got %+v errors %v warnings %v", f.users.created, r.Errors, r.Warnings)
	}
}

func TestApplyRestore_ResellerPackageFallsBackToTheDefault(t *testing.T) {
	f := newRPFixture(rpStr(rpDefaultPkg))
	r := Apply(context.Background(), rpMeta(rpStr(rpOwnedPkg)), f.deps)

	if len(r.Errors) != 0 {
		t.Fatalf("unexpected errors %v", r.Errors)
	}
	if len(f.users.created) != 1 || f.users.created[0].PackageID == nil || *f.users.created[0].PackageID != rpDefaultPkg {
		t.Fatalf("the account goes on the default package, got %+v", f.users.created)
	}
	if len(r.Warnings) != 1 {
		t.Fatalf("want one warning, got %v", r.Warnings)
	}
	w := r.Warnings[0]
	for _, want := range []string{`"Tier 3"`, `"Zipora Small"`, `reseller "zipora"`} {
		if !strings.Contains(w, want) {
			t.Errorf("warning %q lacks %s", w, want)
		}
	}
	requireNoIDs(t, w)
	meta := requireFallbackAudit(t, f)
	if meta["package"] != "Tier 3" || meta["reason"] != "reseller_package" || meta["reseller"] != "zipora" || meta["backup_package"] != "Zipora Small" {
		t.Fatalf("audit meta = %v", meta)
	}
}

// The reseller's row is gone: the warning and the audit row name no reseller.
func TestApplyRestore_ResellerPackageWhoseResellerIsGone(t *testing.T) {
	f := newRPFixture(rpStr(rpDefaultPkg))
	f.users.reseller = nil
	r := Apply(context.Background(), rpMeta(rpStr(rpOwnedPkg)), f.deps)

	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "belongs to a reseller") {
		t.Fatalf("want a warning without a reseller name, got %v", r.Warnings)
	}
	requireNoIDs(t, r.Warnings[0])
	if _, named := requireFallbackAudit(t, f)["reseller"]; named {
		t.Fatal("the audit row names no reseller when its row is gone")
	}
}

func TestApplyRestore_DanglingPackageFallsBackToTheDefault(t *testing.T) {
	f := newRPFixture(rpStr(rpDefaultPkg))
	r := Apply(context.Background(), rpMeta(rpStr(rpGonePkg)), f.deps)

	if len(r.Errors) != 0 {
		t.Fatalf("unexpected errors %v", r.Errors)
	}
	if len(f.users.created) != 1 || f.users.created[0].PackageID == nil || *f.users.created[0].PackageID != rpDefaultPkg {
		t.Fatalf("the account goes on the default package, got %+v", f.users.created)
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], `"Tier 3"`) || !strings.Contains(r.Warnings[0], "no longer exists") {
		t.Fatalf("want a warning naming the default package, got %v", r.Warnings)
	}
	requireNoIDs(t, r.Warnings[0])
	if meta := requireFallbackAudit(t, f); meta["package"] != "Tier 3" || meta["reason"] != "package_missing" {
		t.Fatalf("audit meta = %v", meta)
	}
}

func TestApplyRestore_RefusedWithoutAUsableDefault(t *testing.T) {
	for _, c := range []struct {
		name       string
		defaultPkg *string
		backupPkg  string
		want       string
	}{
		{"default unset, reseller package", nil, rpOwnedPkg, "no default package"},
		{"default unset, dangling package", nil, rpGonePkg, "no default package"},
		{"default is a reseller package", rpStr(rpOwnedDef), rpOwnedPkg, "default package belongs to a reseller"},
		{"default is gone", rpStr(rpGonePkg), rpOwnedPkg, "default package no longer exists"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRPFixture(c.defaultPkg)
			r := Apply(context.Background(), rpMeta(rpStr(c.backupPkg)), f.deps)
			requireNothingCreated(t, f, r, c.want)
			requireNoIDs(t, strings.Join(r.Errors, "\n"))
		})
	}
}

// What cannot be checked is refused, never guessed: no settings reader, no
// package repo, or a lookup that failed.
func TestApplyRestore_RefusedWhenThePackageCannotBeChecked(t *testing.T) {
	t.Run("no settings reader", func(t *testing.T) {
		f := newRPFixture(rpStr(rpDefaultPkg))
		f.deps.ServerSettings = nil
		requireNothingCreated(t, f, Apply(context.Background(), rpMeta(rpStr(rpOwnedPkg)), f.deps), "default package cannot be read")
	})
	t.Run("no package repo", func(t *testing.T) {
		f := newRPFixture(rpStr(rpDefaultPkg))
		f.deps.Packages = nil
		requireNothingCreated(t, f, Apply(context.Background(), rpMeta(rpStr(rpAdminPkg)), f.deps), "cannot be checked")
	})
	t.Run("package lookup failed", func(t *testing.T) {
		f := newRPFixture(rpStr(rpDefaultPkg))
		f.deps.Packages = rpPackages{err: errors.New("db down")}
		r := Apply(context.Background(), rpMeta(rpStr(rpAdminPkg)), f.deps)
		if len(f.users.created) != 0 || f.kratos.mints != 0 || len(r.Errors) == 0 {
			t.Fatalf("want a refusal with nothing created, got rows %d mints %d errors %v", len(f.users.created), f.kratos.mints, r.Errors)
		}
	})
}

func requireNoIDs(t *testing.T, s string) {
	t.Helper()
	for _, id := range []string{rpResellerID, rpAdminPkg, rpOwnedPkg, rpDefaultPkg, rpOwnedDef, rpGonePkg} {
		if strings.Contains(s, id) {
			t.Fatalf("%q carries the id %s", s, id)
		}
	}
}

// requireFallbackAudit returns the meta of the one fallback audit event.
func requireFallbackAudit(t *testing.T, f *rpFixture) map[string]any {
	t.Helper()
	if len(f.audit.events) != 1 {
		t.Fatalf("want one audit event, got %d", len(f.audit.events))
	}
	e := f.audit.events[0]
	if e.Action != "account.restore.default_package" || e.TargetType != "user" || e.TargetID != "u-restored" {
		t.Fatalf("audit event = %+v", e)
	}
	requireNoIDs(t, string(e.Meta))
	var meta map[string]any
	if err := json.Unmarshal(e.Meta, &meta); err != nil {
		t.Fatalf("audit meta: %v", err)
	}
	return meta
}

// A restore whose account name is refused stops before the package lookup,
// the sign-in identity and the row.
func TestApplyRestore_RefusedAccountName(t *testing.T) {
	for _, name := range []string{"root", "bob-s01hv3k8n5q7r2m4t6w9x0y1z2a", "Bad Name"} {
		t.Run(name, func(t *testing.T) {
			f := newRPFixture(rpStr(rpDefaultPkg))
			m := rpMeta(nil)
			m.User.Username = rpStr(name)
			r := Apply(context.Background(), m, f.deps)
			requireNothingCreated(t, f, r, "is not allowed")
		})
	}
}

// Names reserved for new accounts (service and panel names) are refused at the
// restore door too, before any row, identity or package lookup.
func TestApplyRestore_RefusedReservedNewAccountName(t *testing.T) {
	for _, name := range []string{"jabali-x", "docker"} {
		t.Run(name, func(t *testing.T) {
			f := newRPFixture(rpStr(rpDefaultPkg))
			m := rpMeta(nil)
			m.User.Username = rpStr(name)
			r := Apply(context.Background(), m, f.deps)
			requireNothingCreated(t, f, r, "is not allowed")
		})
	}
}
