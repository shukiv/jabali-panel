package packageops

import (
	"errors"
	"reflect"
	"testing"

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
	if _, err = Derive(base, "r", ResellerPackageInput{Name: &name}); !errors.Is(err, ErrNotFinite) {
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
	for _, want := range []string{"max_ftp_accounts", "ssh_enabled", "max_backup_schedules", "name", "updated_at"} {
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
