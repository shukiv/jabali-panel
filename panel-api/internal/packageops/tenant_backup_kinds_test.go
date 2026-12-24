package packageops

import (
	"reflect"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// GH #2907, addition D: tenant_backup_destination_kinds follows the same rule
// as egress_ssh_out. A derived (reseller) package copies it from the admin
// base, a reseller cannot set or widen it, and it re-syncs when the base
// changes.

func TestTenantBackupKinds_IsCopiedLikeEgressSSHOut(t *testing.T) {
	if ResellerFieldClasses["TenantBackupDestinationKinds"] != Copied || ResellerFieldClasses["EgressSSHOut"] != Copied {
		t.Fatal("TenantBackupDestinationKinds must be classed like EgressSSHOut: Copied")
	}
	if !contains(ResellerUpdateColumns(), "tenant_backup_destination_kinds") {
		t.Fatal("a re-sync must be able to write the column")
	}
}

func TestTenantBackupKinds_ResellerInputCannotCarryIt(t *testing.T) {
	typ := reflect.TypeOf(ResellerPackageInput{})
	for i := 0; i < typ.NumField(); i++ {
		if strings.Contains(strings.ToLower(typ.Field(i).Name), "backup") {
			t.Fatalf("ResellerPackageInput.%s: a reseller must not set backup entitlements", typ.Field(i).Name)
		}
	}
}

func TestTenantBackupKinds_DerivedPackageCopiesTheBase(t *testing.T) {
	base := &models.HostingPackage{ID: "base", DiskQuotaMB: 100, BandwidthQuotaMB: 100, TenantBackupDestinationKinds: "s3"}
	name := "derived"
	derived, err := Derive(base, "r1", ResellerPackageInput{Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	if derived.TenantBackupDestinationKinds != "s3" {
		t.Fatalf("derived kinds %q, want the base's s3", derived.TenantBackupDestinationKinds)
	}
	// A reseller edit keeps it and cannot move it.
	edited, err := ApplyEdit(base, derived, ResellerPackageInput{DiskQuotaMB: u32(50)})
	if err != nil {
		t.Fatal(err)
	}
	if edited.TenantBackupDestinationKinds != "s3" {
		t.Fatalf("edited kinds %q", edited.TenantBackupDestinationKinds)
	}
}

func TestTenantBackupKinds_ResyncNarrowsAWidenedDerivedPackage(t *testing.T) {
	base := &models.HostingPackage{ID: "base", DiskQuotaMB: 100, BandwidthQuotaMB: 100, TenantBackupDestinationKinds: "s3"}
	derived := &models.HostingPackage{ID: "d", BasePackageID: strptr("base"), OwnerResellerID: strptr("r1"), Name: "d",
		DiskQuotaMB: 50, BandwidthQuotaMB: 50, TenantBackupDestinationKinds: "sftp,s3"} // widened behind the API's back
	synced, changed := Resync(base, derived)
	if synced.TenantBackupDestinationKinds != "s3" {
		t.Fatalf("resynced kinds %q, want s3", synced.TenantBackupDestinationKinds)
	}
	if !contains(changed, "tenant_backup_destination_kinds") {
		t.Fatalf("changed columns %v do not name tenant_backup_destination_kinds", changed)
	}
}

// An edit of the base reaches the derived package, both ways.
func TestTenantBackupKinds_BaseEditReachesTheDerivedPackage(t *testing.T) {
	base := &models.HostingPackage{ID: "base", DiskQuotaMB: 100, BandwidthQuotaMB: 100}
	derived := &models.HostingPackage{ID: "d", BasePackageID: strptr("base"), OwnerResellerID: strptr("r1"), Name: "d",
		DiskQuotaMB: 50, BandwidthQuotaMB: 50}
	for _, kinds := range []string{"sftp,s3", "s3", ""} {
		base.TenantBackupDestinationKinds = kinds
		synced, _ := Resync(base, derived)
		if synced.TenantBackupDestinationKinds != kinds {
			t.Fatalf("base %q -> derived %q", kinds, synced.TenantBackupDestinationKinds)
		}
		derived = synced
	}
}

func TestValidateRefusesUnknownTenantBackupKinds(t *testing.T) {
	valid := func() *models.HostingPackage {
		return &models.HostingPackage{
			Name:                  "ok",
			FpmMaxChildrenCap:     20,
			FpmWorkerMemMb:        64,
			FpmVersionDefaults:    "{}",
			BackupRetentionPolicy: models.BackupRetentionReject,
			RedisKeysPerCall:      models.RedisKeysPerCallDefault,
		}
	}
	for _, bad := range []string{"local", "b2", "sftp,rest", "ftp"} {
		p := valid()
		p.TenantBackupDestinationKinds = bad
		if err := Validate(p); err == nil {
			t.Errorf("Validate accepted tenant kinds %q", bad)
		}
	}
	for _, ok := range []string{"", "sftp", "s3", "sftp,s3"} {
		p := valid()
		p.TenantBackupDestinationKinds = ok
		if err := Validate(p); err != nil {
			t.Errorf("Validate refused tenant kinds %q: %v", ok, err)
		}
	}
}
