package models

import "time"

// WPRepairRun records one administrator initiated WordPress core repair.
type WPRepairRun struct {
	ID             string     `gorm:"type:char(26);primaryKey" json:"id"`
	InstallID      string     `gorm:"type:char(26);not null;index:idx_wp_repair_install_created,priority:1" json:"install_id"`
	IntegrityRunID string     `gorm:"type:char(26);not null" json:"integrity_run_id"`
	State          string     `gorm:"type:varchar(16);not null;default:running" json:"state"`
	FileCount      int        `gorm:"not null;default:0" json:"file_count"`
	RequestedBy    string     `gorm:"type:char(26);not null;default:''" json:"requested_by"`
	Result         *string    `gorm:"type:mediumtext" json:"-"`
	ErrorText      string     `gorm:"column:error_text;type:varchar(1024);not null;default:''" json:"error,omitempty"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
	CreatedAt      time.Time  `gorm:"index:idx_wp_repair_install_created,priority:2" json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

const (
	WPRepairStateRunning = "running"
	WPRepairStateDone    = "done"
	WPRepairStateFailed  = "failed"
)

func (WPRepairRun) TableName() string { return "wp_repair_runs" }
