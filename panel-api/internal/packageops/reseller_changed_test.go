package packageops

import (
	"errors"
	"reflect"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func changedBase() *models.HostingPackage {
	return &models.HostingPackage{ID: "base", Name: "Base", DiskQuotaMB: 100, BandwidthQuotaMB: 200, MaxDomains: 10,
		MaxEmailAccounts: 10, MaxDatabases: 10, MaxDatabaseUsers: 10, MaxFTPAccounts: 3, SSHEnabled: true,
		GitDeployEnabled: true, ComposerEnabled: true, CPUQuotaPercent: 50}
}

func changedDerived(t *testing.T) *models.HostingPackage {
	t.Helper()
	name := "Mine"
	out, err := Derive(changedBase(), "reseller", ResellerPackageInput{Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestChangedColumns(t *testing.T) {
	cases := []struct {
		name   string
		change func(p *models.HostingPackage)
		want   []string
	}{
		{"no change", func(*models.HostingPackage) {}, []string{}},
		{"name only (Identity)", func(p *models.HostingPackage) { p.Name = "Other" }, []string{"name"}},
		{"LowerFinite", func(p *models.HostingPackage) { p.DiskQuotaMB = 50 }, []string{"disk_quota_mb"}},
		{"LowerUnlimitedOK", func(p *models.HostingPackage) { p.MaxDomains = 5 }, []string{"max_domains"}},
		{"LowerZeroOff", func(p *models.HostingPackage) { p.MaxFTPAccounts = 0 }, []string{"max_ftp_accounts"}},
		{"OffOnly", func(p *models.HostingPackage) { p.SSHEnabled = false }, []string{"ssh_enabled"}},
		{"Copied", func(p *models.HostingPackage) { p.CPUQuotaPercent = 25 }, []string{"cpu_quota_percent"}},
		{"sorted", func(p *models.HostingPackage) { p.SSHEnabled, p.Name, p.BandwidthQuotaMB = false, "Z", 1 }, []string{"bandwidth_quota_mb", "name", "ssh_enabled"}},
		{"other identity fields are never reported", func(p *models.HostingPackage) { p.ID = "x"; other := "y"; p.OwnerResellerID = &other }, []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := changedDerived(t)
			after := clone(before)
			tc.change(after)
			if got := ChangedColumns(before, after); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// Every changed column is one the update writes.
func TestChangedColumnsAreAllUpdateColumns(t *testing.T) {
	writable := map[string]bool{}
	for _, c := range ResellerUpdateColumns() {
		writable[c] = true
	}
	before := &models.HostingPackage{}
	after := changedBase()
	for _, c := range ChangedColumns(before, after) {
		if !writable[c] || c == "updated_at" {
			t.Errorf("changed column %q is not written by the update", c)
		}
	}
}

func TestEditOwned(t *testing.T) {
	base, current := changedBase(), changedDerived(t)
	off, ftp := false, uint32(0)
	out, cols, err := EditOwned(ResellerPackageInput{SSHEnabled: &off, MaxFTPAccounts: &ftp})(base, current)
	if err != nil {
		t.Fatal(err)
	}
	if out.SSHEnabled || out.MaxFTPAccounts != 0 || !reflect.DeepEqual(cols, []string{"max_ftp_accounts", "ssh_enabled"}) {
		t.Fatalf("got ssh=%v ftp=%d cols=%v", out.SSHEnabled, out.MaxFTPAccounts, cols)
	}
	above := uint32(101)
	_, _, err = EditOwned(ResellerPackageInput{DiskQuotaMB: &above})(base, current)
	var e ErrAboveBase
	if !errors.As(err, &e) || e.Field != "DiskQuotaMB" {
		t.Fatalf("got %v, want ErrAboveBase{DiskQuotaMB}", err)
	}
	if _, cols, err := EditOwned(ResellerPackageInput{})(base, current); err != nil || len(cols) != 0 {
		t.Fatalf("an empty edit: cols=%v err=%v", cols, err)
	}
}
