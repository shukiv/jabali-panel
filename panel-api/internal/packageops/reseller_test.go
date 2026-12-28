package packageops

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestResellerFieldClassesCoverHostingPackage(t *testing.T) {
	typ := reflect.TypeOf(models.HostingPackage{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if _, ok := ResellerFieldClasses[f.Name]; !ok {
			t.Errorf("unclassified HostingPackage field %s", f.Name)
		}
	}
	for name := range ResellerFieldClasses {
		if _, ok := typ.FieldByName(name); !ok {
			t.Errorf("class map names missing field %s", name)
		}
	}
}

func TestResellerDeriveAndResyncRules(t *testing.T) {
	base := &models.HostingPackage{ID: "base", DiskQuotaMB: 100, BandwidthQuotaMB: 200, MaxDomains: 0, MaxEmailAccounts: 10, MaxDatabases: 5, MaxDatabaseUsers: 5, MaxFTPAccounts: 3, SSHEnabled: true, GitDeployEnabled: true, ComposerEnabled: true}
	name := "derived"
	got, err := Derive(base, "reseller", ResellerPackageInput{Name: &name, DiskQuotaMB: u32(50), MaxDomains: u32(0), SSHEnabled: b(false)})
	if err != nil {
		t.Fatal(err)
	}
	if got.DiskQuotaMB != 50 || got.MaxDomains != 0 || got.SSHEnabled {
		t.Fatalf("unexpected derive: %+v", got)
	}
	if _, err = Derive(base, "r", ResellerPackageInput{Name: &name, DiskQuotaMB: u32(101)}); err == nil {
		t.Fatal("expected above-base error")
	}
	base.DiskQuotaMB = 0
	if _, err = Derive(base, "r", ResellerPackageInput{Name: &name}); !hasNotFinite(err, "DiskQuotaMB") {
		t.Fatalf("finite zero-base error = %v", err)
	}
	if finite, deriveErr := Derive(base, "r", ResellerPackageInput{Name: &name, DiskQuotaMB: u32(25), BandwidthQuotaMB: u32(30)}); deriveErr != nil || finite.DiskQuotaMB != 25 {
		t.Fatalf("explicit finite limit against unlimited base: package=%+v err=%v", finite, deriveErr)
	}
	base.DiskQuotaMB = 100
	base.MaxDomains = 10
	got.MaxDomains = 0
	synced, changed := Resync(base, got)
	if synced.MaxDomains != 10 {
		t.Fatalf("unlimited derived value not lowered: %d", synced.MaxDomains)
	}
	if !contains(changed, "max_domains") {
		t.Fatalf("changed columns %v", changed)
	}
	base.MaxFTPAccounts = 0
	base.SSHEnabled = false
	synced, _ = Resync(base, got)
	if synced.MaxFTPAccounts != 0 || synced.SSHEnabled {
		t.Fatal("base restrictions did not flow down")
	}
	base.MaxDomains = 0
	got.MaxDomains = 4
	synced, _ = Resync(base, got)
	if synced.MaxDomains != 4 {
		t.Fatalf("finite derived changed for unlimited base: %d", synced.MaxDomains)
	}
}

func TestApplyEditNilKeepsCurrentAndCopiedResync(t *testing.T) {
	base := &models.HostingPackage{ID: "base", DiskQuotaMB: 100, BandwidthQuotaMB: 100, PHPSettingsPolicy: "policy", MaxDomains: 4}
	n := "derived"
	current, err := Derive(base, "r", ResellerPackageInput{Name: &n, DiskQuotaMB: u32(50), MaxDomains: u32(3)})
	if err != nil {
		t.Fatal(err)
	}
	edited, err := ApplyEdit(base, current, ResellerPackageInput{DiskQuotaMB: u32(40)})
	if err != nil {
		t.Fatal(err)
	}
	if edited.DiskQuotaMB != 40 || edited.MaxDomains != 3 {
		t.Fatalf("edit did not preserve nil field: %+v", edited)
	}
	base.PHPSettingsPolicy = "new"
	synced, _ := Resync(base, edited)
	if synced.PHPSettingsPolicy != "new" {
		t.Fatal("copied field did not resync")
	}
}
func TestResellerUpdateColumnsIncludesZeroWritableFields(t *testing.T) {
	cols := ResellerUpdateColumns()
	for _, want := range []string{"max_ftp_accounts", "ssh_enabled", "max_backup_schedules", "max_database_users", "fpm_max_children_cap", "php_disabled_functions", "name", "updated_at"} {
		if !contains(cols, want) {
			t.Errorf("missing %s", want)
		}
	}
}
func u32(v uint32) *uint32 { return &v }
func b(v bool) *bool       { return &v }
func contains(a []string, s string) bool {
	for _, v := range a {
		if v == s {
			return true
		}
	}
	return false
}

func TestDeriveLowerFiniteBoundaries(t *testing.T) {
	for _, field := range []string{"DiskQuotaMB", "BandwidthQuotaMB"} {
		t.Run(field, func(t *testing.T) {
			base := resellerBase()
			setPkgUint(base, field, 10)
			name := "small"
			got, err := Derive(base, "r", ResellerPackageInput{Name: &name})
			requireNoError(t, err)
			requireEqual(t, uint64(10), pkgUint(got, field))
			unlimitedDerived := clone(got)
			setPkgUint(unlimitedDerived, field, 0)
			loweredUnlimited, changed := Resync(base, unlimitedDerived)
			requireEqual(t, uint64(10), pkgUint(loweredUnlimited, field))
			if !contains(changed, columnName(field)) {
				t.Fatalf("missing changed column for unlimited derived %s: %v", field, changed)
			}
			in := ResellerPackageInput{Name: &name}
			setInputUint(&in, field, 9)
			got, err = Derive(base, "r", in)
			requireNoError(t, err)
			requireEqual(t, uint64(9), pkgUint(got, field))
			setInputUint(&in, field, 11)
			_, err = Derive(base, "r", in)
			requireAbove(t, err, field)
			setInputUint(&in, field, 0)
			_, err = Derive(base, "r", in)
			if !hasNotFinite(err, field) {
				t.Fatalf("want finite error for %s, got %v", field, err)
			}
			setPkgUint(base, field, 0)
			finiteDerived := clone(got)
			setPkgUint(finiteDerived, field, 5)
			finiteResynced, _ := Resync(base, finiteDerived)
			requireEqual(t, uint64(5), pkgUint(finiteResynced, field))
			_, err = Derive(base, "r", ResellerPackageInput{Name: &name})
			if !hasNotFinite(err, field) {
				t.Fatalf("want finite error for %s, got %v", field, err)
			}
			setInputUint(&in, field, 5)
			got, err = Derive(base, "r", in)
			requireNoError(t, err)
			requireEqual(t, uint64(5), pkgUint(got, field))
		})
	}
}

func TestDeriveUnlimitedNumericBoundaries(t *testing.T) {
	for _, field := range []string{"MaxDomains", "MaxEmailAccounts", "MaxDatabases", "MaxDatabaseUsers"} {
		t.Run(field, func(t *testing.T) {
			base := resellerBase()
			setPkgUint(base, field, 10)
			name := "small"
			got, err := Derive(base, "r", ResellerPackageInput{Name: &name})
			requireNoError(t, err)
			requireEqual(t, uint64(10), pkgUint(got, field))
			in := ResellerPackageInput{Name: &name}
			setInputUint(&in, field, 10)
			_, err = Derive(base, "r", in)
			requireNoError(t, err)
			setInputUint(&in, field, 11)
			_, err = Derive(base, "r", in)
			requireAbove(t, err, field)
			setInputUint(&in, field, 0)
			_, err = Derive(base, "r", in)
			requireUnlimited(t, err, field)
			setPkgUint(base, field, 0)
			got, err = Derive(base, "r", ResellerPackageInput{Name: &name})
			requireNoError(t, err)
			requireEqual(t, uint64(0), pkgUint(got, field))
			derived := clone(got)
			setPkgUint(derived, field, 0)
			setPkgUint(base, field, 7)
			synced, _ := Resync(base, derived)
			requireEqual(t, uint64(7), pkgUint(synced, field))
			setPkgUint(derived, field, 5)
			setPkgUint(base, field, 0)
			synced, _ = Resync(base, derived)
			requireEqual(t, uint64(5), pkgUint(synced, field))
		})
	}
}

func TestLowerZeroOffAndOffOnlyBoundaries(t *testing.T) {
	for _, field := range []string{"MaxFTPAccounts", "MaxBackgroundWorkers"} {
		t.Run(field, func(t *testing.T) {
			base := resellerBase()
			setPkgUint(base, field, 3)
			name := "x"
			got, err := Derive(base, "r", ResellerPackageInput{Name: &name})
			requireNoError(t, err)
			in := ResellerPackageInput{Name: &name}
			setInputUint(&in, field, 0)
			_, err = Derive(base, "r", in)
			requireNoError(t, err)
			setInputUint(&in, field, 4)
			_, err = Derive(base, "r", in)
			requireAbove(t, err, field)
			setPkgUint(base, field, 0)
			derived := clone(got)
			setPkgUint(derived, field, 2)
			synced, _ := Resync(base, derived)
			requireEqual(t, uint64(0), pkgUint(synced, field))
		})
	}
	for _, field := range []string{"SSHEnabled", "GitDeployEnabled", "ComposerEnabled"} {
		t.Run(field, func(t *testing.T) {
			base := resellerBase()
			setPkgBool(base, field, true)
			name := "x"
			got, err := Derive(base, "r", ResellerPackageInput{Name: &name})
			requireNoError(t, err)
			in := ResellerPackageInput{Name: &name}
			setInputBool(&in, field, false)
			got, err = Derive(base, "r", in)
			requireNoError(t, err)
			setInputBool(&in, field, true)
			baseBool := false
			setPkgBool(base, field, baseBool)
			_, err = Derive(base, "r", in)
			requireAbove(t, err, field)
			setPkgBool(base, field, true)
			derived := clone(got)
			setPkgBool(derived, field, true)
			setPkgBool(base, field, false)
			synced, _ := Resync(base, derived)
			if pkgBool(synced, field) {
				t.Fatalf("%s: false base did not force off", field)
			}
		})
	}
}

func TestDeriveRequiresAdminBaseAndValidName(t *testing.T) {
	b := resellerBase()
	n := "ok"
	b.OwnerResellerID = ptr("other")
	if _, err := Derive(b, "r", ResellerPackageInput{Name: &n}); !errors.Is(err, ErrBaseNotAdminPackage) {
		t.Fatalf("own/foreign base error: %v", err)
	}
	b.OwnerResellerID = nil
	for _, name := range []string{"  ", strings.Repeat("x", 65), "bad\nname", "bad\u202ename"} {
		if _, err := Derive(b, "r", ResellerPackageInput{Name: &name}); !errors.Is(err, ErrInvalidPackageName) {
			t.Errorf("accepted invalid name %q", name)
		}
	}
}

func TestResyncDeepCopiesNullableStringsAndAllCopiedFields(t *testing.T) {
	b := resellerBase()
	b.PHPDisabledFunctions = ptr("exec")
	b.NspawnImageVersion = ptr("bookworm")
	n := "derived"
	d, err := Derive(b, "r", ResellerPackageInput{Name: &n})
	requireNoError(t, err)
	b.PHPSettingsPolicy = "policy2"
	b.MaxBackupSchedules = 0
	b.WebmailEnabled = false
	d.PHPDisabledFunctions = ptr("different")
	d.NspawnImageVersion = nil
	synced, cols := Resync(b, d)
	if synced.PHPDisabledFunctions == nil || *synced.PHPDisabledFunctions != "exec" || synced.NspawnImageVersion == nil || *synced.NspawnImageVersion != "bookworm" {
		t.Fatalf("nullable copied fields not copied: %+v", synced)
	}
	if synced.PHPSettingsPolicy != "policy2" || synced.MaxBackupSchedules != 0 || synced.WebmailEnabled {
		t.Fatalf("copied fields mismatch: %+v", synced)
	}
	if !contains(cols, "php_disabled_functions") || !contains(cols, "nspawn_image_version") {
		t.Fatalf("changed columns omitted copied pointers: %v", cols)
	}
}

func TestApplyEditKeepsIdentityAndNilValues(t *testing.T) {
	b := resellerBase()
	n := "initial"
	d, err := Derive(b, "r", ResellerPackageInput{Name: &n})
	requireNoError(t, err)
	oldID, oldOwner, oldBase := d.ID, *d.OwnerResellerID, *d.BasePackageID
	edited, err := ApplyEdit(b, d, ResellerPackageInput{})
	requireNoError(t, err)
	if edited.Name != n || edited.ID != oldID || *edited.OwnerResellerID != oldOwner || *edited.BasePackageID != oldBase {
		t.Fatalf("identity changed: %+v", edited)
	}
	n2 := "renamed"
	edited, err = ApplyEdit(b, d, ResellerPackageInput{Name: &n2})
	requireNoError(t, err)
	if edited.Name != n2 {
		t.Fatalf("name edit = %q", edited.Name)
	}
}

func resellerBase() *models.HostingPackage {
	return &models.HostingPackage{ID: "base", DiskQuotaMB: 100, BandwidthQuotaMB: 200, MaxDomains: 10, MaxEmailAccounts: 10, MaxDatabases: 10, MaxDatabaseUsers: 10, MaxFTPAccounts: 3}
}
func setPkgUint(p *models.HostingPackage, n string, v uint32) {
	reflect.ValueOf(p).Elem().FieldByName(n).SetUint(uint64(v))
}
func pkgUint(p *models.HostingPackage, n string) uint64 {
	return reflect.ValueOf(p).Elem().FieldByName(n).Uint()
}
func setPkgBool(p *models.HostingPackage, n string, v bool) {
	reflect.ValueOf(p).Elem().FieldByName(n).SetBool(v)
}
func pkgBool(p *models.HostingPackage, n string) bool {
	return reflect.ValueOf(p).Elem().FieldByName(n).Bool()
}
func setInputUint(i *ResellerPackageInput, n string, v uint32) {
	p := u32(v)
	switch n {
	case "DiskQuotaMB":
		i.DiskQuotaMB = p
	case "BandwidthQuotaMB":
		i.BandwidthQuotaMB = p
	case "MaxDomains":
		i.MaxDomains = p
	case "MaxEmailAccounts":
		i.MaxEmailAccounts = p
	case "MaxDatabases":
		i.MaxDatabases = p
	case "MaxDatabaseUsers":
		i.MaxDatabaseUsers = p
	case "MaxFTPAccounts":
		i.MaxFTPAccounts = p
	case "MaxBackgroundWorkers":
		i.MaxBackgroundWorkers = p
	}
}
func setInputBool(i *ResellerPackageInput, n string, v bool) {
	p := b(v)
	switch n {
	case "SSHEnabled":
		i.SSHEnabled = p
	case "GitDeployEnabled":
		i.GitDeployEnabled = p
	case "ComposerEnabled":
		i.ComposerEnabled = p
	}
}
func ptr(s string) *string { return &s }
func requireNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func requireEqual(t *testing.T, want, got uint64) {
	t.Helper()
	if want != got {
		t.Fatalf("want %d, got %d", want, got)
	}
}
func requireIs(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("want errors.Is(%v), got %v", target, err)
	}
}
func requireAbove(t *testing.T, err error, field string) {
	t.Helper()
	var above ErrAboveBase
	if !errors.As(err, &above) || above.Field != field {
		t.Fatalf("want ErrAboveBase(%s), got %v", field, err)
	}
}
func requireUnlimited(t *testing.T, err error, field string) {
	t.Helper()
	var unlimited ErrUnlimitedNotAllowed
	if !errors.As(err, &unlimited) || unlimited.Field != field {
		t.Fatalf("want ErrUnlimitedNotAllowed(%s), got %v", field, err)
	}
}

func TestLowerZeroOffRejectsEnablingFTPAndDeriveClearsTimestamps(t *testing.T) {
	base := resellerBase()
	base.MaxFTPAccounts = 0
	base.CreatedAt = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	base.UpdatedAt = base.CreatedAt
	name := "derived"
	in := ResellerPackageInput{Name: &name, MaxFTPAccounts: u32(5)}
	_, err := Derive(base, "r", in)
	requireAbove(t, err, "MaxFTPAccounts")
	base.MaxFTPAccounts = 3
	in.MaxFTPAccounts = u32(4)
	_, err = Derive(base, "r", in)
	requireAbove(t, err, "MaxFTPAccounts")
	in.MaxFTPAccounts = u32(3)
	derived, err := Derive(base, "r", in)
	requireNoError(t, err)
	if !derived.CreatedAt.IsZero() || !derived.UpdatedAt.IsZero() {
		t.Fatalf("derive retained base timestamps: created=%v updated=%v", derived.CreatedAt, derived.UpdatedAt)
	}
	current := clone(derived)
	current.MaxFTPAccounts = 0
	in.MaxFTPAccounts = u32(5)
	_, err = ApplyEdit(base, current, in)
	requireAbove(t, err, "MaxFTPAccounts")
}
func hasNotFinite(err error, field string) bool {
	var nf ErrNotFinite
	return errors.As(err, &nf) && nf.Field == field
}

func TestApplyEditClassBoundaries(t *testing.T) {
	base := resellerBase()
	base.MaxDomains = 10
	base.MaxFTPAccounts = 3
	base.SSHEnabled = true
	name := "derived"
	cur, err := Derive(base, "r", ResellerPackageInput{Name: &name, DiskQuotaMB: u32(50), BandwidthQuotaMB: u32(50), MaxDomains: u32(5), MaxFTPAccounts: u32(2)})
	requireNoError(t, err)
	in := ResellerPackageInput{DiskQuotaMB: u32(100), MaxDomains: u32(10), MaxFTPAccounts: u32(3), SSHEnabled: b(false)}
	edited, err := ApplyEdit(base, cur, in)
	requireNoError(t, err)
	if edited.DiskQuotaMB != 100 || edited.MaxDomains != 10 || edited.MaxFTPAccounts != 3 || edited.SSHEnabled {
		t.Fatalf("equal/lower edit failed: %+v", edited)
	}
	in.DiskQuotaMB = u32(101)
	_, err = ApplyEdit(base, cur, in)
	requireAbove(t, err, "DiskQuotaMB")
	in.DiskQuotaMB = u32(0)
	_, err = ApplyEdit(base, cur, in)
	if !hasNotFinite(err, "DiskQuotaMB") {
		t.Fatalf("finite zero edit error=%v", err)
	}
	in.DiskQuotaMB = nil
	in.MaxDomains = u32(0)
	_, err = ApplyEdit(base, cur, in)
	requireUnlimited(t, err, "MaxDomains")
	in.MaxDomains = u32(11)
	_, err = ApplyEdit(base, cur, in)
	requireAbove(t, err, "MaxDomains")
	in.MaxDomains = u32(4)
	in.MaxFTPAccounts = u32(0)
	edited, err = ApplyEdit(base, cur, in)
	requireNoError(t, err)
	requireEqual(t, uint64(0), uint64(edited.MaxFTPAccounts))
	in.MaxFTPAccounts = u32(4)
	_, err = ApplyEdit(base, cur, in)
	requireAbove(t, err, "MaxFTPAccounts")
	in.MaxFTPAccounts = u32(2)
	in.SSHEnabled = b(true)
	_, err = ApplyEdit(base, cur, in)
	requireNoError(t, err)
	base.SSHEnabled = false
	_, err = ApplyEdit(base, cur, in)
	requireAbove(t, err, "SSHEnabled")
	base.SSHEnabled = true
	base.MaxDomains = 0
	in.MaxDomains = u32(0)
	edited, err = ApplyEdit(base, cur, in)
	requireNoError(t, err)
	requireEqual(t, uint64(0), uint64(edited.MaxDomains))
}
