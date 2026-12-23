package models

import "time"

// BackgroundWorker is a long-running command a tenant keeps alive in their
// own SSH sandbox (GH #2878).
type BackgroundWorker struct {
	ID     string   `gorm:"type:char(26);primaryKey" json:"id"`
	UserID string   `gorm:"type:char(26);not null" json:"user_id"`
	Name   string   `gorm:"type:varchar(100);not null" json:"name"`
	Argv   []string `gorm:"type:text;not null;serializer:json" json:"argv"`
	// Workdir is absolute and inside the owner's home.
	Workdir string `gorm:"type:varchar(1024);not null" json:"workdir"`
	// EnvEnc is the env map as JSON sealed with the SSO key; nil when the
	// worker has no env. Never serialised: env values are secrets.
	EnvEnc     []byte `gorm:"column:env_enc;type:mediumblob" json:"-"`
	Restart    string `gorm:"type:varchar(16);not null" json:"restart"`
	RestartSec int    `gorm:"type:int;not null" json:"restart_sec"`
	// MemoryMaxMB and CPUQuotaPct are optional caps; nil means none.
	MemoryMaxMB *int `gorm:"column:memory_max_mb;type:int;null" json:"memory_max_mb"`
	CPUQuotaPct *int `gorm:"column:cpu_quota_pct;type:int;null" json:"cpu_quota_pct"`
	// No gorm `default` tag: see CronJob.Enabled. GORM would turn an
	// intentional false into the default on insert.
	Enabled   bool      `gorm:"type:tinyint(1);not null" json:"enabled"`
	LastError *string   `gorm:"type:varchar(1024);null" json:"last_error"`
	CreatedAt time.Time `gorm:"type:timestamp;not null;default:CURRENT_TIMESTAMP" json:"created_at"`
	UpdatedAt time.Time `gorm:"type:timestamp;not null;default:CURRENT_TIMESTAMP;onUpdate:CURRENT_TIMESTAMP" json:"updated_at"`
}

func (BackgroundWorker) TableName() string { return "background_workers" }
