package models

import "time"

type AccountContainment struct {
	UserID              string    `gorm:"type:char(26);primaryKey" json:"user_id"`
	Reason              string    `gorm:"type:varchar(500);not null" json:"reason"`
	ContainedBy         *string   `gorm:"type:char(26)" json:"contained_by,omitempty"`
	Source              string    `gorm:"type:enum('manual','auto');not null" json:"source"`
	MalwareEventID      *string   `gorm:"type:char(26)" json:"malware_event_id,omitempty"`
	MalwareQuarantineID *string   `gorm:"type:char(26)" json:"malware_quarantine_id,omitempty"`
	Egress              bool      `gorm:"type:tinyint(1);not null" json:"egress"`
	Cron                bool      `gorm:"type:tinyint(1);not null" json:"cron"`
	Mail                bool      `gorm:"type:tinyint(1);not null" json:"mail"`
	SiteOffline         bool      `gorm:"column:site_offline;type:tinyint(1);not null" json:"site_offline"`
	Docker              bool      `gorm:"type:tinyint(1);not null" json:"docker"`
	ContainedAt         time.Time `gorm:"type:datetime(6);not null" json:"contained_at"`
	UpdatedAt           time.Time `gorm:"type:datetime(6);not null" json:"updated_at"`
}

func (AccountContainment) TableName() string { return "account_containments" }
