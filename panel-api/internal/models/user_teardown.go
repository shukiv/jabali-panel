package models

import "time"

// UserTeardown keeps a deleted panel user's OS account locked until the agent
// has removed it successfully.
type UserTeardown struct {
	Username      string     `gorm:"column:username;type:varchar(32);primaryKey" json:"username"`
	LinuxUID      uint32     `gorm:"column:linux_uid;type:int unsigned;not null" json:"linux_uid"`
	Attempts      int        `gorm:"column:attempts;type:int;not null;default:0" json:"attempts"`
	LastError     string     `gorm:"column:last_error;type:varchar(1024);not null;default:''" json:"last_error"`
	LastAttemptAt *time.Time `gorm:"column:last_attempt_at;type:datetime(6)" json:"last_attempt_at,omitempty"`
	CreatedAt     time.Time  `gorm:"column:created_at;type:datetime(6);not null" json:"created_at"`
	// ContainEgress and ContainMailDomains carry the containment the deleted
	// user had (C2b-1), so the account stays contained until its Linux
	// account is gone.
	ContainEgress      bool     `gorm:"column:contain_egress;type:tinyint(1);not null" json:"contain_egress"`
	ContainMailDomains []string `gorm:"column:contain_mail_domains;type:text;serializer:json" json:"contain_mail_domains,omitempty"`
}

func (UserTeardown) TableName() string { return "user_teardowns" }
