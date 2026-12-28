package models

import "strings"

// Tenant-facing backup error text. Raw restic output can name the admin's
// repository location and internal paths, so anything a tenant sees uses one
// of these fixed texts; the raw text stays in admin views and the logs.
const (
	TenantBackupFailedText = "The backup failed. Your administrator can see the details."
	BackupWholeHomeText    = "this backup was made from a folder selection by an older version and can't be downloaded or restored; delete it and make a new backup"
	// TenantBackupMailPartialText stands for every mail warning of an account
	// backup (a mailbox that could not be exported, or no mail export because
	// the mail server was down); the mailbox names and causes stay admin-side.
	TenantBackupMailPartialText = "Some mail could not be fully backed up. Your administrator can see the details."
	BackupRepoBusyText          = "the backup repository is busy (another backup, restore, or cleanup is running) — try again in a few minutes"
)

// TenantBackupErrorText maps a stored error text to what a tenant may see: the
// whole-home refusal and the "repository is busy" text are written for the
// tenant and stay; anything else becomes the fixed text.
func TenantBackupErrorText(s string) string {
	switch {
	case s == "":
		return ""
	case strings.Contains(s, BackupWholeHomeText):
		return BackupWholeHomeText
	case strings.Contains(s, BackupRepoBusyText):
		return BackupRepoBusyText
	}
	return TenantBackupFailedText
}
