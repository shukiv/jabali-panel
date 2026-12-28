package backupmetadata

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	internalbackup "git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// An account Apply creates from an uploaded file's bundle (Deps.Untrusted) is a
// plain tenant with a NEW sign-in identity: traits from the new row, the
// password from the file's hash only when this server accepts it, and an
// identity already on this server is never touched.

// ulKratos is a Kratos that knows existing identities by email and records
// every call that would change one.
type ulKratos struct {
	existing      map[string]string // email → identity id
	withPassword  []string          // hashes given to CreateIdentityWithPassword
	passwordless  int
	imports       int
	conflictOnNew bool // a create answers ErrIdentityExisted, as a 409 does
	deleted       []string
	deleteErr     error
}

func (k *ulKratos) CreateIdentityWithPassword(_ context.Context, _ kratosclient.AdminTraits, hash string) (string, error) {
	k.withPassword = append(k.withPassword, hash)
	if k.conflictOnNew {
		return "someone-elses", kratosclient.ErrIdentityExisted
	}
	return "id-new", nil
}
func (k *ulKratos) CreateIdentityWithoutPassword(context.Context, kratosclient.AdminTraits) (string, error) {
	k.passwordless++
	if k.conflictOnNew {
		return "someone-elses", kratosclient.ErrIdentityExisted
	}
	return "id-new", nil
}
func (k *ulKratos) ImportIdentities(_ context.Context, ids []kratosclient.ExportedIdentity) error {
	k.imports += len(ids)
	return nil
}
func (k *ulKratos) IdentityIDByEmail(_ context.Context, email string) (string, error) {
	return k.existing[email], nil
}
func (k *ulKratos) DeleteIdentity(_ context.Context, id string) error {
	k.deleted = append(k.deleted, id)
	return k.deleteErr
}
func (k *ulKratos) IdentityHasPassword(context.Context, string) (bool, error) { return true, nil }

func ulApply(t *testing.T, k *ulKratos, m *internalbackup.AccountMetadata, mutate func(*Deps)) (*rpFixture, ApplyResult) {
	t.Helper()
	f := newRPFixture(rpStr(rpDefaultPkg))
	f.deps.KratosClient = k
	f.deps.Untrusted = true
	if mutate != nil {
		mutate(&f.deps)
	}
	return f, Apply(context.Background(), m, f.deps)
}

func ulMeta(hash string) *internalbackup.AccountMetadata {
	m := rpMeta(nil)
	m.User.Email = "web1@example.com"
	m.User.PasswordHash = hash
	return m
}

func bcryptAtCost(t *testing.T, cost int) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte("pw"), cost)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

func TestUntrusted_AdminBundleIsRefused(t *testing.T) {
	m := ulMeta(bcryptAtCost(t, 10))
	m.User.IsAdmin = true
	k := &ulKratos{}
	f, r := ulApply(t, k, m, nil)
	if len(f.users.created) != 0 || len(k.withPassword)+k.passwordless != 0 || r.UserCreated {
		t.Fatalf("an admin bundle created a row (%d) or an identity (%d)", len(f.users.created), len(k.withPassword)+k.passwordless)
	}
}

// The package is never the file's: the server's default one, or the one the
// admin picked for the import.
func TestUntrusted_AccountIsAPlainTenantOnTheDefaultPackage(t *testing.T) {
	for name, filePkg := range map[string]*string{
		"a reseller's package": rpStr(rpOwnedPkg), "an admin package": rpStr(rpAdminPkg), "none": nil,
	} {
		m := ulMeta(bcryptAtCost(t, 10))
		m.User.PackageID = filePkg
		f, r := ulApply(t, &ulKratos{}, m, nil)
		if len(f.users.created) != 1 {
			t.Fatalf("%s: want one account, got %d (errors %v)", name, len(f.users.created), r.Errors)
		}
		u := f.users.created[0]
		if u.PackageID == nil || *u.PackageID != rpDefaultPkg {
			t.Errorf("%s: package %v, want the server's default", name, u.PackageID)
		}
		if u.IsAdmin || u.IsReseller || u.ParentUserID != nil {
			t.Errorf("%s: the account is admin=%v reseller=%v parent=%v, want a plain tenant", name, u.IsAdmin, u.IsReseller, u.ParentUserID)
		}
	}

	f, _ := ulApply(t, &ulKratos{}, ulMeta(""), func(d *Deps) { d.ImportPackageID = rpAdminPkg })
	if len(f.users.created) != 1 || f.users.created[0].PackageID == nil || *f.users.created[0].PackageID != rpAdminPkg {
		t.Errorf("the package the admin picked was not used: %+v", f.users.created)
	}
	f, r := ulApply(t, &ulKratos{}, ulMeta(""), func(d *Deps) { d.ImportPackageID = rpOwnedPkg })
	if len(f.users.created) != 0 || !strings.Contains(strings.Join(r.Errors, ";"), "reseller") {
		t.Errorf("a reseller's package chosen for the import: want a refusal, got rows %d errors %v", len(f.users.created), r.Errors)
	}
}

func TestUntrusted_NormalBcryptKeepsThePassword(t *testing.T) {
	hash := bcryptAtCost(t, 10)
	k := &ulKratos{}
	f, r := ulApply(t, k, ulMeta(hash), nil)
	if len(k.withPassword) != 1 || k.withPassword[0] != hash || k.passwordless != 0 {
		t.Fatalf("identity created with %v (passwordless %d), want the file's hash", k.withPassword, k.passwordless)
	}
	if !r.LoginRestored || f.users.created[0].PasswordHash != hash || f.users.created[0].KratosIdentityID == nil {
		t.Errorf("login restored=%v note %q row %+v", r.LoginRestored, r.LoginNote, f.users.created[0])
	}
}

func TestUntrusted_HashThisServerDoesNotAcceptGivesAnIdentityWithoutPassword(t *testing.T) {
	good := bcryptAtCost(t, 10)
	for name, hash := range map[string]string{
		"a bcrypt hash of cost 13": bcryptAtCost(t, 13),
		"a bcrypt hash of cost 31": "$2a$31$" + good[7:],
		"argon2id":                 "$argon2id$v=19$m=65536,t=3,p=4$c29tZXNhbHQ$" + strings.Repeat("a", 43),
		"md5 crypt":                "$1$saltsalt$" + strings.Repeat("a", 22),
		"sha1":                     "{SHA}" + strings.Repeat("a", 28),
	} {
		k := &ulKratos{}
		f, r := ulApply(t, k, ulMeta(hash), nil)
		if len(k.withPassword) != 0 || k.passwordless != 1 {
			t.Errorf("%s: with password %v, without %d; want one identity and no password", name, k.withPassword, k.passwordless)
		}
		if len(f.users.created) != 1 || f.users.created[0].PasswordHash != "!" {
			t.Errorf("%s: panel hash %+v, want \"!\"", name, f.users.created)
		}
		if r.LoginRestored || !strings.Contains(r.LoginNote, "reset link") || !strings.Contains(r.LoginNote, "--link") {
			t.Errorf("%s: restored=%v note %q, want the reset-link note", name, r.LoginRestored, r.LoginNote)
		}
	}
}

func TestUntrusted_ExistingIdentityIsLeftAlone(t *testing.T) {
	for name, k := range map[string]*ulKratos{
		"found by email":        {existing: map[string]string{"web1@example.com": "id-theirs"}},
		"conflict on create":    {conflictOnNew: true},
		"conflict, no password": {conflictOnNew: true},
	} {
		hash := bcryptAtCost(t, 10)
		if name == "conflict, no password" {
			hash = ""
		}
		f, r := ulApply(t, k, ulMeta(hash), nil)
		if k.imports != 0 {
			t.Errorf("%s: an identity was imported", name)
		}
		if name == "found by email" && len(k.withPassword)+k.passwordless != 0 {
			t.Errorf("%s: a create was tried although the identity exists", name)
		}
		if r.LoginRestored || !strings.Contains(r.LoginNote, "no sign-in identity was created") || !strings.Contains(r.LoginNote, "jabali admin rebuild-kratos") || strings.Contains(r.LoginNote, "--link") || strings.Contains(r.LoginNote, "restored") {
			t.Errorf("%s: restored=%v note %q, want not restored and the rebuild-kratos note without --link", name, r.LoginRestored, r.LoginNote)
		}
		if len(f.users.created) != 1 || f.users.created[0].KratosIdentityID != nil || f.users.created[0].PasswordHash != "!" {
			t.Errorf("%s: the row is linked to or carries a hash for the existing identity: %+v", name, f.users.created)
		}
	}
}

func TestUntrusted_SecondFactorOfTheExportedIdentityWarns(t *testing.T) {
	exported := func(creds string) *internalbackup.AccountMetadata {
		m := ulMeta(bcryptAtCost(t, 10))
		m.Kratos = &internalbackup.MetadataKratos{ExportedIdentity: `{"schema_id":"default","state":"active","credentials":` + creds + `}`}
		return m
	}
	const want = "two-factor sign-in must be set up again"
	for _, kind := range []string{"totp", "webauthn", "lookup_secret"} {
		k := &ulKratos{}
		_, r := ulApply(t, k, exported(`{"password":{"type":"password"},"`+kind+`":{"type":"`+kind+`"}}`), nil)
		if !ulHasWarning(r.Warnings, want) {
			t.Errorf("%s: warnings %v lack %q", kind, r.Warnings, want)
		}
		if k.imports != 0 {
			t.Errorf("%s: the exported identity was imported", kind)
		}
	}
	_, r := ulApply(t, &ulKratos{}, exported(`{"password":{"type":"password"}}`), nil)
	if ulHasWarning(r.Warnings, want) {
		t.Errorf("no second factor, but warned: %v", r.Warnings)
	}
}

func ulHasWarning(ws []string, sub string) bool {
	for _, w := range ws {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

// KratosBcryptCost is what the Kratos config the installer writes says.
func TestKratosBcryptCostMatchesTheKratosTemplate(t *testing.T) {
	raw, err := os.ReadFile("../../../install/kratos.yml.tmpl")
	if err != nil {
		t.Fatalf("the Kratos template must be readable from the test: %v", err)
	}
	m := regexp.MustCompile(`(?m)^\s*bcrypt:\s*\n\s*cost:\s*(\d+)`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("no hashers.bcrypt.cost in the Kratos template")
	}
	if got, _ := strconv.Atoi(string(m[1])); got != KratosBcryptCost {
		t.Fatalf("the template's bcrypt cost is %d, KratosBcryptCost is %d", got, KratosBcryptCost)
	}
}

// The uid in an uploaded file's bundle is not recorded: it is whatever the
// file's author wrote.
func TestUntrusted_BundleUIDIsNotRecorded(t *testing.T) {
	uid := uint32(0)
	for _, untrusted := range []bool{true, false} {
		m := ulMeta("")
		m.User.LinuxUID = &uid
		f, _ := ulApply(t, &ulKratos{}, m, func(d *Deps) { d.Untrusted = untrusted })
		if len(f.users.created) != 1 || (f.users.created[0].LinuxUID == nil) != untrusted {
			t.Errorf("untrusted=%v: row uid %v", untrusted, f.users.created[0].LinuxUID)
		}
	}
}

// Cost 12 is the Kratos cost: kept. (Cost 13, above it, is in the table of
// TestUntrusted_HashThisServerDoesNotAcceptGivesAnIdentityWithoutPassword.)
func TestUntrusted_BcryptAtTheKratosCostKeepsThePassword(t *testing.T) {
	hash := bcryptAtCost(t, KratosBcryptCost)
	k := &ulKratos{}
	f, r := ulApply(t, k, ulMeta(hash), nil)
	if len(k.withPassword) != 1 || k.passwordless != 0 || !r.LoginRestored || f.users.created[0].PasswordHash != hash {
		t.Fatalf("with password %v, without %d, restored %v, row %+v", k.withPassword, k.passwordless, r.LoginRestored, f.users.created)
	}
}

// failingCreate is a user repo whose Create fails, so no row is stored.
type failingCreate struct{ *rpUsers }

func (failingCreate) Create(context.Context, *models.User) error {
	return errors.New("duplicate username")
}

// An identity created for an account whose row then can't be stored is removed.
func TestUntrusted_IdentityIsRemovedWhenTheRowCannotBeStored(t *testing.T) {
	for name, delErr := range map[string]error{"removed": nil, "removal fails": errors.New("kratos down")} {
		k := &ulKratos{deleteErr: delErr}
		_, r := ulApply(t, k, ulMeta(bcryptAtCost(t, 10)), func(d *Deps) { d.Users = failingCreate{d.Users.(*rpUsers)} })
		if len(k.deleted) != 1 || k.deleted[0] != "id-new" {
			t.Fatalf("%s: deleted %v, want the created identity once", name, k.deleted)
		}
		joined := strings.Join(r.Errors, ";")
		if !strings.Contains(joined, "duplicate username") || r.UserCreated {
			t.Errorf("%s: errors %v, created %v", name, r.Errors, r.UserCreated)
		}
		if mentions := strings.Contains(joined, "id-new was created and could not be removed"); mentions != (delErr != nil) {
			t.Errorf("%s: the identity id in the error = %v, want %v (%v)", name, mentions, delErr != nil, r.Errors)
		}
	}
}

// An identity that already existed is never deleted when the row fails.
func TestUntrusted_ExistingIdentityIsNotDeletedWhenTheRowCannotBeStored(t *testing.T) {
	k := &ulKratos{existing: map[string]string{"web1@example.com": "id-existing"}}
	_, r := ulApply(t, k, ulMeta(bcryptAtCost(t, 10)), func(d *Deps) { d.Users = failingCreate{d.Users.(*rpUsers)} })
	if len(k.deleted) != 0 {
		t.Fatalf("deleted %v, want no delete of the existing identity", k.deleted)
	}
	joined := strings.Join(r.Errors, ";")
	if !strings.Contains(joined, "duplicate username") || r.UserCreated {
		t.Errorf("errors %v, created %v", r.Errors, r.UserCreated)
	}
	if strings.Contains(joined, "could not be removed") {
		t.Errorf("error mentions a removal: %v", r.Errors)
	}
}

// withDefaultPackage gives deps what creating an uploaded file's account needs:
// a package to put it on (the server's default).
func withDefaultPackage(d *Deps) {
	d.Packages = rpPackages{byID: map[string]*models.HostingPackage{rpDefaultPkg: {ID: rpDefaultPkg, Name: "Default"}}}
	d.ServerSettings = rpSettings{def: rpStr(rpDefaultPkg)}
}

// A cancelled request still removes the identity it created.
func TestUntrusted_IdentityIsRemovedEvenWhenTheRequestIsCancelled(t *testing.T) {
	k := &ulKratos{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := removeCreatedIdentity(ctx, Deps{KratosClient: &ctxKratos{ulKratos: k}}, "id-new", errors.New("create: boom"))
	if len(k.deleted) != 1 || strings.Contains(err.Error(), "could not be removed") {
		t.Fatalf("deleted %v, err %v", k.deleted, err)
	}
}

// ctxKratos fails DeleteIdentity when its context is done.
type ctxKratos struct{ *ulKratos }

func (c *ctxKratos) DeleteIdentity(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.ulKratos.DeleteIdentity(ctx, id)
}
