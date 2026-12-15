package models

// ResellerAllocation is the live use of a reseller's quota.
type ResellerAllocation struct {
	Accounts    int64  `json:"accounts"`
	DiskMB      uint64 `json:"disk_mb"`
	BandwidthMB uint64 `json:"bandwidth_mb"`
}

// ResellerCustomer is the admin overview row for an attached account.
type ResellerCustomer struct {
	ID                    string  `json:"id"`
	Username              *string `json:"username"`
	PackageID             *string `json:"package_id"`
	PackageName           *string `json:"package_name"`
	Suspended             bool    `json:"suspended"`
	SuspendedWithReseller bool    `json:"suspended_with_reseller"`
}
