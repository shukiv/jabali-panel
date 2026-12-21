package models

import (
	"reflect"
	"testing"
)

func TestApplyNewPackageDefaults(t *testing.T) {
	var p HostingPackage
	ApplyNewPackageDefaults(&p, PackageFieldsSet{})
	want := HostingPackage{MaxBackupSchedules: 1, FpmMaxChildrenCap: 20, FpmWorkerMemMb: 64, RedisKeysPerCall: 500, BackupRetentionPolicy: "reject", FpmVersionDefaults: "{}"}
	if !reflect.DeepEqual(p, want) {
		t.Errorf("fields not set by the caller must get the defaults:\n got %+v\nwant %+v", p, want)
	}

	p = HostingPackage{}
	ApplyNewPackageDefaults(&p, PackageFieldsSet{MaxBackupSchedules: true, FpmMaxChildrenCap: true, FpmWorkerMemMb: true, RedisKeysPerCall: true, BackupRetentionPolicy: true, FpmVersionDefaults: true})
	if !reflect.DeepEqual(p, HostingPackage{}) {
		t.Errorf("a field the caller set to 0 or \"\" must stay as given, got %+v", p)
	}
}
