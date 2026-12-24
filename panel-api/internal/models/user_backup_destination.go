package models

import (
	"fmt"
	"strings"
	"time"
)

// Tenant backup destination kinds (GH #2907). Only these two are valid for a
// tenant; the admin kinds in AllBackupDestinationKinds are not.
const (
	TenantBackupKindSFTP = "sftp"
	TenantBackupKindS3   = "s3"
)

// TenantBackupDestinationKinds is the canonical list.
var TenantBackupDestinationKinds = []string{TenantBackupKindSFTP, TenantBackupKindS3}

// MaxTenantBackupDestinations is the per-account cap.
const MaxTenantBackupDestinations = 5

// IsValidTenantBackupKind reports whether kind is sftp or s3.
func IsValidTenantBackupKind(kind string) bool {
	return kind == TenantBackupKindSFTP || kind == TenantBackupKindS3
}

// NormalizeTenantBackupKindsCSV validates and canonicalises the package's
// tenant destination kinds: lower-cased, trimmed, deduped, in the canonical
// order (sftp, s3). Any other kind is an error. Empty is valid (none).
func NormalizeTenantBackupKindsCSV(csv string) (string, error) {
	have := map[string]bool{}
	for _, part := range strings.Split(csv, ",") {
		k := strings.ToLower(strings.TrimSpace(part))
		if k == "" {
			continue
		}
		if !IsValidTenantBackupKind(k) {
			return "", fmt.Errorf("unknown tenant backup destination kind %q (valid: %s)", k, strings.Join(TenantBackupDestinationKinds, ", "))
		}
		have[k] = true
	}
	out := make([]string, 0, 2)
	for _, k := range TenantBackupDestinationKinds {
		if have[k] {
			out = append(out, k)
		}
	}
	return strings.Join(out, ","), nil
}

// UserBackupDestination is one of a tenant's own remote backup destinations
// (GH #2907). SecretEnc (the S3 secret access key; NULL for sftp) and
// RepoPasswordEnc are sealed with the sso key and never leave the panel: no
// API response, log line or backup metadata carries them. SFTPHostKey is set
// by the server only.
type UserBackupDestination struct {
	ID     string `gorm:"column:id;type:char(26);primaryKey" json:"id"`
	UserID string `gorm:"column:user_id;type:char(26);not null" json:"-"`
	Name   string `gorm:"column:name;type:varchar(64);not null" json:"name"`
	Kind   string `gorm:"column:kind;type:enum('sftp','s3');not null" json:"kind"`

	SFTPHost    string  `gorm:"column:sftp_host;type:varchar(253);not null" json:"-"`
	SFTPPort    int     `gorm:"column:sftp_port;not null" json:"-"`
	SFTPUser    string  `gorm:"column:sftp_user;type:varchar(64);not null" json:"-"`
	SFTPPath    string  `gorm:"column:sftp_path;type:varchar(255);not null" json:"-"`
	SFTPKeyName string  `gorm:"column:sftp_key_name;type:varchar(64);not null" json:"-"`
	SFTPHostKey *string `gorm:"column:sftp_host_key;type:text" json:"-"`

	S3Endpoint    string `gorm:"column:s3_endpoint;type:varchar(255);not null" json:"-"`
	S3Bucket      string `gorm:"column:s3_bucket;type:varchar(63);not null" json:"-"`
	S3Prefix      string `gorm:"column:s3_prefix;type:varchar(200);not null" json:"-"`
	S3Region      string `gorm:"column:s3_region;type:varchar(32);not null" json:"-"`
	S3AccessKeyID string `gorm:"column:s3_access_key_id;type:varchar(128);not null" json:"-"`

	SecretEnc       []byte `gorm:"column:secret_enc;type:varbinary(1024)" json:"-"`
	RepoPasswordEnc []byte `gorm:"column:repo_password_enc;type:varbinary(1024);not null" json:"-"`

	CreatedAt time.Time `gorm:"column:created_at;type:datetime(6);not null" json:"created_at"`
	UpdatedAt time.Time `gorm:"column:updated_at;type:datetime(6);not null" json:"updated_at"`
}

func (UserBackupDestination) TableName() string { return "user_backup_destinations" }
