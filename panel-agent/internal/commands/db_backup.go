package commands

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/hostreserve"
	"os"
	"os/user"
	"regexp"
	"strconv"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

var dbBackupFileChown = func(f *os.File, uid, gid int) error { return f.Chown(uid, gid) }

// dbBackupLookupUser resolves the panel service user; tests override it so they
// run on hosts (e.g. CI) where the "jabali" account does not exist.
var dbBackupLookupUser = func() (*user.User, error) { return user.Lookup(systemServiceUser) }

// reownBackupForPanel re-owns a freshly written dump to the panel service user
// and pins its mode to 0640. The dump is created by the agent (root) but
// streamed back to the HTTP client by panel-api, which runs as the unprivileged
// service user ("jabali"). A root:root 0640 file is unreadable by that user —
// it is not in the root group — so the panel's os.Open fails and the download
// 500s (GH #1045). Chowning the OWNER (not just the group) is deliberate:
// panel-api's systemd unit sets Group=jabali-sockets, so the service user's
// primary "jabali" group is only a supplementary group and is not guaranteed
// present on every install (see feedback_systemd_group_supplementary) —
// owner-read on 0640 works regardless. The backup dir is 0700 jabali:jabali, so
// the re-owned file stays reachable only by the panel, which can also unlink it
// after streaming. Mirrors the agent->panel handoff in sendmail_cred.go.
func reownBackupForPanel(f *os.File) error {
	svc, err := dbBackupLookupUser()
	if err != nil {
		return fmt.Errorf("resolve service user: %w", err)
	}
	uid, err := strconv.Atoi(svc.Uid)
	if err != nil {
		return fmt.Errorf("service uid %q: %w", svc.Uid, err)
	}
	gid, err := strconv.Atoi(svc.Gid)
	if err != nil {
		return fmt.Errorf("service gid %q: %w", svc.Gid, err)
	}
	if err := dbBackupFileChown(f, uid, gid); err != nil {
		return fmt.Errorf("chown backup descriptor: %w", err)
	}
	if err := f.Chmod(0640); err != nil {
		return fmt.Errorf("chmod backup descriptor: %w", err)
	}
	return nil
}

// dbBackupParams is the input shape for db.backup.
type dbBackupParams struct {
	DBName string `json:"db_name"`
	Path   string `json:"path"`
}

// dbBackupResponse is the output shape for db.backup.
type dbBackupResponse struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
}

// dbBackupNameRegex validates MariaDB database name format.
var dbBackupNameRegex = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)

// dbBackupStagingDir is where the dump is written for panel-api to stream back
// (GH #1045). It deliberately is NOT /var/lib/jabali/backups: the panel unit
// runs ProtectSystem=strict without that dir in ReadWritePaths, and its
// AppArmor profile only grants read on the downloads/ subtree — so the panel
// could neither reliably read the dump nor unlink it afterwards, stranding a
// full dump per download. /var/lib/jabali-uploads is the established
// agent->panel handoff dir: it is in the panel's ReadWritePaths and its
// AppArmor profile grants rwk, so the panel can read AND delete the temp file
// under both ProtectSystem and AppArmor enforce. The GH #425 tmpfiles reaper
// (12h) sweeps anything a crash strands. The agent still re-owns the file to
// the panel user (dir is 0750 jabali:jabali-sockets, not setgid, so a
// root-written file lands root:root) — see reownBackupForPanel.
// dbBackupStagingDir is a var so handler tests can use a temporary directory.
var dbBackupStagingDir = "/var/lib/jabali-uploads"

// dbBackupSlots (JAB-244): at most one dump per database (same-DB
// double-fire is wasted work) and two host-wide — each dump materializes
// a full .sql on shared staging before the panel consumes it. Refusals
// are retryable CodeUnavailable; the 12h sweeper (GH #1045) still reaps
// crash-stranded files.
var dbBackupSlots = hostreserve.NewKeyedSemaphore(1, 2)

func dbBackupHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p dbBackupParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}

	// Validate db_name format.
	if !dbBackupNameRegex.MatchString(p.DBName) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "invalid database name",
		}
	}
	if err := reservedDatabaseRefusal(p.DBName); err != nil {
		return nil, err
	}

	// Reject dangerous patterns (second layer of defense).
	if strings.Contains(p.DBName, "/") ||
		strings.Contains(p.DBName, "\\") ||
		strings.Contains(p.DBName, ";") ||
		strings.Contains(p.DBName, "\n") ||
		strings.Contains(p.DBName, "\r") ||
		strings.Contains(p.DBName, " ") ||
		strings.Contains(p.DBName, ".") {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "invalid database name",
		}
	}

	// The path field remains accepted for older callers, but is ignored.
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: "failed to generate backup path"}
	}
	name := fmt.Sprintf("jabali-db-backup-%s.sql", hex.EncodeToString(buf))
	backupPath := dbBackupStagingDir + "/" + name

	// JAB-244: bounded concurrency + host floor. Acquire a dump slot
	// (never blocks — a busy host answers retryable-unavailable), then
	// refuse outright when staging is already under the reserve floor.
	release, ok := dbBackupSlots.TryAcquire(p.DBName)
	if !ok {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeUnavailable,
			Message: "too many concurrent database backups — retry shortly",
		}
	}
	defer release()
	if err := checkHostReserve(dbBackupStagingDir, 0); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeUnavailable,
			Message: "backup staging is under the host disk reserve: " + err.Error(),
		}
	}

	// The staging dir is provisioned by install.sh (0750 jabali:jabali-sockets).
	// MkdirAll is a defensive no-op when it already exists; on the off chance it
	// is missing, 0750 keeps it panel-owner-writable rather than root-only.
	if err := os.MkdirAll(dbBackupStagingDir, 0750); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: "failed to create backup staging directory",
		}
	}

	// Create the backup file
	scope, err := filesafe.NewScope("system", "system", []string{dbBackupStagingDir})
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: "failed to open backup staging scope"}
	}
	f, err := scope.CreateExclInScope(backupPath, 0600)
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: "failed to create backup file",
		}
	}
	defer f.Close()

	// Run mysqldump with the database name as a positional argument (no interpolation).
	cmd := execCommandContext(
		ctx,
		"mysqldump",
		"--single-transaction",
		"--quick",
		"--lock-tables=0",
		"--",
		p.DBName,
	)
	// JAB-244: mid-dump reserve cadence — a dump that started with room
	// stops when concurrent writers eat the disk (256 MiB re-checks).
	cmd.Stdout = hostreserve.GuardedWriter(f, dbBackupStagingDir)

	if err := cmd.Run(); err != nil {
		// Remove partial file on failure
		_ = f.Close()
		_ = scope.RemoveInScope(backupPath, false)
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: "failed to backup database",
		}
	}

	// Hand the dump off to panel-api (runs as the unprivileged service user),
	// which streams it to the client. See reownBackupForPanel for why this is
	// required (GH #1045).
	if err := reownBackupForPanel(f); err != nil {
		_ = f.Close()
		_ = scope.RemoveInScope(backupPath, false)
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: "failed to finalize backup file",
		}
	}

	// Get file size
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		_ = scope.RemoveInScope(backupPath, false)
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: "failed to stat backup file",
		}
	}

	if err := f.Close(); err != nil {
		_ = scope.RemoveInScope(backupPath, false)
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: "failed to close backup file"}
	}
	return dbBackupResponse{
		Path:      backupPath,
		SizeBytes: info.Size(),
	}, nil
}

func init() {
	Default.Register("db.backup", dbBackupHandler)
}
