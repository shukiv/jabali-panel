package api

import (
	"encoding/json"
	"errors"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// Tenant-facing backup error text. Raw restic output can name the admin's
// repository location and internal paths, so tenant routes show one of these
// fixed texts and the raw text stays in the admin views and the logs.
const (
	tenantBackupFailedText  = "The backup failed. Your administrator can see the details."
	tenantBackupReadText    = "The backup could not be read. Your administrator can see the details."
	backupWholeHomeText     = "this backup was made from a folder selection by an older version and can't be downloaded or restored; delete it and make a new backup"
	backupRepoBusyText      = "the backup repository is busy (another backup, restore, or cleanup is running) — try again in a few minutes"
	tenantReadWarningPrefix = "could not read "
)

// tenantBackupError maps a stored error text to what a tenant may see: the
// whole-home refusal and the "repository is busy" text are written for the
// tenant and stay; anything else becomes the fixed text.
func tenantBackupError(s string) string {
	switch {
	case s == "":
		return ""
	case strings.Contains(s, backupWholeHomeText):
		return backupWholeHomeText
	case strings.Contains(s, backupRepoBusyText):
		return backupRepoBusyText
	}
	return tenantBackupFailedText
}

// tenantWarningOK keeps only the tenant's own read warnings and the two
// tenant-readable texts; nothing that carries restic output.
func tenantWarningOK(s string) bool {
	if strings.Contains(s, "stderr:") || strings.Contains(s, "restic ") {
		return false
	}
	return strings.HasPrefix(s, tenantReadWarningPrefix) ||
		strings.Contains(s, backupWholeHomeText) || strings.Contains(s, backupRepoBusyText)
}

func filterTenantWarnings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, w := range in {
		if tenantWarningOK(w) {
			out = append(out, w)
		}
	}
	return out
}

// tenantWarningsJSON filters a job's warnings_json. It is a list of strings for
// a backup and an {applied,skipped,warnings} object for a selective restore;
// any other shape is dropped.
func tenantWarningsJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		b, _ := json.Marshal(filterTenantWarnings(list))
		return b
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return nil
	}
	var ws []string
	if json.Unmarshal(obj["warnings"], &ws) == nil {
		obj["warnings"], _ = json.Marshal(filterTenantWarnings(ws))
	} else {
		delete(obj, "warnings")
	}
	b, _ := json.Marshal(obj)
	return b
}

// tenantManifestJSON applies the same rules to the per-stage error and
// warnings of a stored manifest/restore result.
func tenantManifestJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return raw
	}
	var stages []map[string]json.RawMessage
	if json.Unmarshal(m["stages"], &stages) != nil {
		return raw
	}
	for _, st := range stages {
		var e string
		if json.Unmarshal(st["error"], &e) == nil && e != "" {
			st["error"], _ = json.Marshal(tenantBackupError(e))
		}
		var ws []string
		if json.Unmarshal(st["warnings"], &ws) == nil {
			st["warnings"], _ = json.Marshal(filterTenantWarnings(ws))
		}
	}
	m["stages"], _ = json.Marshal(stages)
	b, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return b
}

// tenantBackupJobView returns a copy of the job that is safe to show a tenant.
// The stored row is not changed.
func tenantBackupJobView(j models.BackupJob) models.BackupJob {
	j.ErrorText = tenantBackupError(j.ErrorText)
	j.WarningsJSON = tenantWarningsJSON(j.WarningsJSON)
	j.ManifestJSON = tenantManifestJSON(j.ManifestJSON)
	return j
}

// isWholeHomeRefusal reports an agent FailedPrecondition that carries the
// whole-home refusal text.
func isWholeHomeRefusal(err error) bool {
	var ae *agentwire.AgentError
	return errors.As(err, &ae) && ae.Code == agentwire.CodeFailedPrecondition &&
		strings.Contains(ae.Message, backupWholeHomeText)
}
