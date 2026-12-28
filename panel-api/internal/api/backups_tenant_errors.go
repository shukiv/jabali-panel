package api

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// Tenant-facing backup error text. Raw restic output can name the admin's
// repository location and internal paths, so tenant routes show one of these
// fixed texts and the raw text stays in the admin views and the logs.
const (
	tenantBackupReadText      = "The backup could not be read. Your administrator can see the details."
	tenantReadWarningPrefix   = "could not read "
	tenantBackupFailedText    = models.TenantBackupFailedText
	backupWholeHomeText       = models.BackupWholeHomeText
	backupRepoBusyText        = models.BackupRepoBusyText
	tenantMailPartialText     = models.TenantBackupMailPartialText
	tenantWarningsDroppedText = "Some items had problems. Your administrator can see the details."
)

func tenantBackupError(s string) string { return models.TenantBackupErrorText(s) }

// tenantWarningText returns the text a tenant may see for one warning, or
// false to drop it. It is an allowlist (fail closed): the tenant's own read
// warnings, the two fixed texts (emitted as the constant, never the wrapper),
// and the agent/panel restore notes, none of which carry restic output.
func tenantWarningText(s string) (string, bool) {
	// The agent's mail warnings name mailboxes and carry mail-server errors:
	// the tenant gets the fixed text instead (emitted whole).
	if strings.Contains(s, backup.MailExportFailedWarning) || strings.Contains(s, backup.MailStalwartDownWarning) {
		return tenantMailPartialText, true
	}
	if strings.Contains(s, "stderr:") || strings.Contains(s, "restic ") {
		return "", false
	}
	switch {
	case strings.Contains(s, backupWholeHomeText):
		return backupWholeHomeText, true
	case strings.Contains(s, backupRepoBusyText):
		return backupRepoBusyText, true
	case strings.HasPrefix(s, tenantReadWarningPrefix),
		strings.HasSuffix(s, " — skipped"),
		strings.Contains(s, " — skipped ("),
		strings.HasSuffix(s, " — skip"),
		s == "nothing selected matched the backup — nothing to do",
		s == "restore failed — the panel log has the detail",
		strings.HasPrefix(s, "overwrite=false: "),
		strings.HasPrefix(s, "db ") && strings.Contains(s, " (postgres): no database user is granted on it"):
		return s, true
	}
	return "", false
}

// filterTenantWarnings drops what a tenant must not see and, if anything was
// dropped, adds one fixed note so the tenant still learns something went wrong.
func filterTenantWarnings(in []string) []string {
	out := make([]string, 0, len(in))
	dropped := false
	for _, w := range in {
		if t, ok := tenantWarningText(w); ok {
			if t == tenantMailPartialText && slices.Contains(out, t) {
				continue // one note however many mailboxes failed
			}
			out = append(out, t)
		} else {
			dropped = true
		}
	}
	if dropped {
		out = append(out, tenantWarningsDroppedText)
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

// tenantManifestJSON applies the same rules to a stored manifest/restore result:
// top-level warnings, and each stage's error and warnings. It never returns the
// raw input: anything that does not parse is dropped.
func tenantManifestJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil
	}
	if w, ok := m["warnings"]; ok {
		var ws []string
		if json.Unmarshal(w, &ws) == nil {
			m["warnings"], _ = json.Marshal(filterTenantWarnings(ws))
		} else {
			delete(m, "warnings")
		}
	}
	if st, ok := m["stages"]; ok {
		var stages []map[string]json.RawMessage
		if json.Unmarshal(st, &stages) != nil {
			delete(m, "stages")
		} else {
			for _, s := range stages {
				if s == nil {
					continue
				}
				if e, ok := s["error"]; ok {
					var es string
					if json.Unmarshal(e, &es) == nil {
						s["error"], _ = json.Marshal(tenantBackupError(es))
					} else {
						delete(s, "error")
					}
				}
				if w, ok := s["warnings"]; ok {
					var ws []string
					if json.Unmarshal(w, &ws) == nil {
						s["warnings"], _ = json.Marshal(filterTenantWarnings(ws))
					} else {
						delete(s, "warnings")
					}
				}
			}
			m["stages"], _ = json.Marshal(stages)
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return b
}

// tenantBackupJobView returns a copy of the job that is safe to show a tenant.
// The stored row is not changed.
func tenantBackupJobView(j models.BackupJob) models.BackupJob {
	j.ErrorText = tenantBackupError(j.ErrorText)
	j.WarningsJSON = tenantWarningsJSON(j.WarningsJSON)
	j.ManifestJSON = tenantManifestJSON(j.ManifestJSON)
	j.DeleteLastError, j.DeleteAttempts = nil, 0
	return j
}

// isWholeHomeRefusal reports an agent FailedPrecondition that carries the
// whole-home refusal text.
func isWholeHomeRefusal(err error) bool {
	var ae *agentwire.AgentError
	return errors.As(err, &ae) && ae.Code == agentwire.CodeFailedPrecondition &&
		strings.Contains(ae.Message, backupWholeHomeText)
}
