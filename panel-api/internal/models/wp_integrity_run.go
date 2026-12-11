package models

import "time"

// WPIntegrityRun is one WordPress file integrity check of an install
// (migration 000363). Result holds the JSON report once the check is done;
// ErrorText says why a failed check failed.
type WPIntegrityRun struct {
	ID         string     `gorm:"type:char(26);primaryKey" json:"id"`
	InstallID  string     `gorm:"type:char(26);not null" json:"install_id"`
	State      string     `gorm:"type:varchar(16);not null;default:running" json:"state"`
	Result     *string    `gorm:"type:mediumtext" json:"-"`
	ErrorText  string     `gorm:"column:error_text;type:varchar(1024);not null;default:''" json:"error,omitempty"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// Integrity check run states.
const (
	WPIntegrityStateRunning = "running"
	WPIntegrityStateDone    = "done"
	WPIntegrityStateFailed  = "failed"
)

func (WPIntegrityRun) TableName() string { return "wp_integrity_runs" }
