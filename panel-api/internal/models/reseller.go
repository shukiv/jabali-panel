package models

// ResellerQuota is a reseller's totals (reseller lite, migration 000364).
// 0 = nothing allowed, and a reseller with no row has nothing allowed either:
// the check fails closed.
type ResellerQuota struct {
	ResellerID     string `gorm:"type:char(26);primaryKey"                      json:"reseller_id"`
	MaxAccounts    uint32 `gorm:"type:int unsigned;not null;default:0"          json:"max_accounts"`
	MaxDiskMB      uint64 `gorm:"column:max_disk_mb;type:bigint unsigned;not null;default:0"      json:"max_disk_mb"`
	MaxBandwidthMB uint64 `gorm:"column:max_bandwidth_mb;type:bigint unsigned;not null;default:0" json:"max_bandwidth_mb"`
}

func (ResellerQuota) TableName() string { return "reseller_quotas" }

// ResellerPackage is one admin-made hosting package a reseller may give its
// customers (migration 000364).
type ResellerPackage struct {
	ResellerID string `gorm:"type:char(26);primaryKey" json:"reseller_id"`
	PackageID  string `gorm:"type:char(26);primaryKey" json:"package_id"`
}

func (ResellerPackage) TableName() string { return "reseller_packages" }
