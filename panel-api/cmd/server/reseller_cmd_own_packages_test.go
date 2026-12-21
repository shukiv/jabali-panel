package main

import (
	"bytes"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func TestResellerShowPrintsTheResellersOwnPackages(t *testing.T) {
	reports := resellerOwnPackageReports([]repository.OwnedPackage{
		{Package: models.HostingPackage{Name: "Mini", DiskQuotaMB: 500, BandwidthQuotaMB: 1000}, BaseName: "Tier 1", Customers: 3},
		{Package: models.HostingPackage{Name: "Plus", DiskQuotaMB: 2000, BandwidthQuotaMB: 4000}, BaseName: "Tier 2"},
	})
	var out bytes.Buffer
	if err := writeResellerOwnPackages(&out, reports); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 || lines[0] != "Own packages:" {
		t.Fatalf("got:\n%s", out.String())
	}
	if got := strings.Fields(lines[1]); strings.Join(got, " ") != "NAME BASE DISK MB BANDWIDTH MB CUSTOMERS" {
		t.Errorf("header: %q", lines[1])
	}
	for i, want := range []string{"Mini Tier 1 500 1000 3", "Plus Tier 2 2000 4000 0"} {
		if got := strings.Join(strings.Fields(lines[i+2]), " "); got != want {
			t.Errorf("row %d: got %q, want %q", i, got, want)
		}
	}

	out.Reset()
	if err := writeResellerOwnPackages(&out, resellerOwnPackageReports(nil)); err != nil || out.String() != "Own packages: none\n" {
		t.Fatalf("no packages: %q, %v", out.String(), err)
	}
}
