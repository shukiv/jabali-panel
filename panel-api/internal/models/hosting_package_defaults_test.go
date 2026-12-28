package models

import (
	"reflect"
	"testing"
)

func TestApplyNewPackageDefaults(t *testing.T) {
	var p HostingPackage
	ApplyNewPackageDefaults(&p, PackageFieldsSet{})
	want := HostingPackage{MaxBackupSchedules: 1, FpmMaxChildrenCap: 20, FpmWorkerMemMb: 64, RedisKeysPerCall: 500, BackupRetentionPolicy: "reject", FpmVersionDefaults: "{}", MaxBackgroundWorkers: 10}
	if !reflect.DeepEqual(p, want) {
		t.Errorf("fields not set by the caller must get the defaults:\n got %+v\nwant %+v", p, want)
	}

	p = HostingPackage{}
	ApplyNewPackageDefaults(&p, PackageFieldsSet{MaxBackupSchedules: true, FpmMaxChildrenCap: true, FpmWorkerMemMb: true, RedisKeysPerCall: true, BackupRetentionPolicy: true, FpmVersionDefaults: true, MaxBackgroundWorkers: true})
	if !reflect.DeepEqual(p, HostingPackage{}) {
		t.Errorf("a field the caller set to 0 or \"\" must stay as given, got %+v", p)
	}
}

func TestEffectiveFpmMaxChildrenCap(t *testing.T) {
	if got := EffectiveFpmMaxChildrenCap(nil); got != 0 {
		t.Errorf("no package: got %d, want 0 (no package cap)", got)
	}
	if got := EffectiveFpmMaxChildrenCap(&HostingPackage{}); got != 20 {
		t.Errorf("a stored 0: got %d, want the default cap 20", got)
	}
	if got := EffectiveFpmMaxChildrenCap(&HostingPackage{FpmMaxChildrenCap: 7}); got != 7 {
		t.Errorf("a stored 7: got %d, want 7", got)
	}
}
