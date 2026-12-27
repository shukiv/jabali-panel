// Step 10 of M30: system.backup agent command. Bundles every panel/
// Kratos/PowerDNS DB + /etc/jabali-panel/* + service drop-ins +
// /var/lib/stalwart/ + /etc/letsencrypt/ + UFW + CrowdSec config
// into a stack of restic snapshots tagged kind=system_backup.
//
// V1 lays the orchestrator + manifest write; the per-stage panel_db
// dump shape (mariadb-dump per database) ships in the same handler.
// Service-config + mail_state + tls + security + os_users stages run
// best-effort: a missing dir is recorded as `skipped` rather than
// failing the whole job.
package commands

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/fsperm"
)

// systemPanelDatabases is the canonical list of MariaDB databases that
// belong to the panel/Kratos/PowerDNS plane. Per-database dumps land
// in separate restic snapshots tagged stage=panel_db,db=<name> so a
// targeted restore can drop just one.
var systemPanelDatabases = []string{
	"jabali_panel",
	"jabali_kratos",
	"jabali_pdns",
}

// systemUsersGroupAllowlist names the supplementary groups that always
// survive the os_users filter regardless of uid (system accounts that
// own jabali-internal sockets, mail spool, etc.).
var systemUsersGroupAllowlist = map[string]struct{}{
	"jabali":         {},
	"jabali-mail":    {},
	"jabali-sockets": {},
	"jabali-sftp":    {},
	"pdns":           {},
}

type systemBackupParams struct {
	JobID           string `json:"job_id"`
	IncludeAccounts bool   `json:"include_accounts"`
	// ScheduleID is the originating backup_schedules.id when the job
	// came from the scheduler. Empty for manual admin-create jobs.
	ScheduleID string `json:"schedule_id,omitempty"`
	// RepoURL + CredentialsRef + SFTP select the destination
	// repo per ADR-0080. Empty = legacy local repo.
	RepoURL         string            `json:"repo_url,omitempty"`
	CredentialsRef  string            `json:"credentials_ref,omitempty"`
	DestinationKind string            `json:"destination_kind,omitempty"`
	SFTP            *backupSFTPInputs `json:"sftp,omitempty"`
	// PasswordFile points at the destination's own sealed restic password
	// (M30.2.x), written by the agent under /run/jabali/restic-pw/. Blank
	// means the legacy shared /etc/jabali-panel/restic-repo.password. A
	// system backup writes to the same destinations as account backups, so
	// it needs this too — without it a rotated destination fails outright.
	PasswordFile string `json:"password_file,omitempty"`
	// Compression is the restic level ("" = auto / "off" / "max", the GH #294
	// whitelist) chosen for this System / Full Server run (GH #1646). Applied
	// to the restic config so every system-stage snapshot honours it. Empty
	// keeps restic's default, matching the account path.
	Compression string `json:"compression,omitempty"`
}

type systemBackupResult struct {
	JobID       string `json:"job_id"`
	SystemdUnit string `json:"systemd_unit"`
}

func systemBackupHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var req systemBackupParams
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, bkInvalidArg("malformed JSON body")
	}
	if !ulidRE.MatchString(req.JobID) {
		return nil, bkInvalidArg("job_id must be a 26-char ULID")
	}

	// Registered so system.backup_cancel can stop it and backup.status can
	// report how it ended (GH #2245).
	ctxBg := defaultBackupJobs.start(req.JobID, systemBackupTimeout)
	go func() {
		err := runSystemBackupOrchestrator(ctxBg, req)
		defaultBackupJobs.finish(req.JobID, err)
		if err != nil {
			fmt.Println("system backup orchestrator failed:", err)
		}
	}()

	return systemBackupResult{
		JobID:       req.JobID,
		SystemdUnit: fmt.Sprintf("jabali-system-backup-%s.service", req.JobID),
	}, nil
}

// systemResticConfig builds the restic config for a system backup run and
// applies the requested compression level (GH #1646) the same way the account
// path (backup_create.go) does, so every system-stage snapshot honours the
// operator's choice. Empty compression leaves restic's default (auto).
func systemResticConfig(req systemBackupParams) (backup.ResticConfig, error) {
	cfg, err := bkResticConfigWithPassword(req.RepoURL, req.CredentialsRef, req.PasswordFile, req.SFTP)
	if err != nil {
		return cfg, err
	}
	cfg.Compression = req.Compression
	return cfg, nil
}

// runSystemBackupOrchestrator walks every system stage in sequence.
func runSystemBackupOrchestrator(ctx context.Context, req systemBackupParams) error {
	jl := backup.NewJobLogger(req.JobID)
	defer jl.Close()
	jl.Printf("system_backup start include_accounts=%v destination=%s", req.IncludeAccounts, req.RepoURL)
	if err := bkEnsureRepoReady(ctx, req.RepoURL, req.CredentialsRef, req.DestinationKind, req.PasswordFile, req.SFTP); err != nil {
		jl.Printf("ensure_repo_failed=%v", err)
		return &backupDestinationError{err: err}
	}
	cfg, cerr := systemResticConfig(req)
	if cerr != nil {
		return fmt.Errorf("restic config: %w", cerr)
	}
	c := backup.New(cfg)
	host := hostname()
	manifest := backup.SystemManifest{
		SchemaVersion: backup.ManifestSchemaVersion,
		Kind:          backup.KindSystemBackup,
		JobID:         req.JobID,
		CreatedAt:     time.Now().UTC(),
		Source:        backup.ManifestSource{Hostname: host, PanelSHA: panelSHA()},
	}

	// panel_db: mariadb-dump per system DB into separate snapshots so a
	// targeted restore can replace just one. Each snapshot tagged
	// stage=panel_db,db=<name>.
	manifest.Stages = append(manifest.Stages,
		runSystemPanelDBStage(ctx, c, req.JobID, host, req.ScheduleID)...,
	)

	// panel_config: 0600 master password is the operator's off-host
	// responsibility (ADR-0075) — exclude from snapshots so a stolen
	// system_backup tarball doesn't leak the key needed to decrypt it.
	// GH #2502: the panel's branding pictures (panelStateDirs) travel with
	// it, so they come back with the panel_db rows that name them.
	manifest.Stages = append(manifest.Stages,
		runSystemMultiPathStage(ctx, c, req.JobID, host, req.ScheduleID, backup.StagePanelConfig, panelConfigPaths(),
			[]string{"/etc/jabali-panel/restic-repo.password"}))

	// service_config: every config tree the panel + reconciler write to.
	// Glob expansion on /etc/nginx/sites-* / /etc/php/*/fpm /
	// /etc/systemd/system/jabali-*.service.d/ happens at scan time so a
	// missing directory (e.g. PHP not installed) doesn't fail the stage.
	manifest.Stages = append(manifest.Stages,
		runSystemMultiPathStage(ctx, c, req.JobID, host, req.ScheduleID, backup.StageServiceConfig,
			expandServiceConfigPaths(), nil))

	manifest.Stages = append(manifest.Stages,
		runSystemPathStage(ctx, c, req.JobID, host, req.ScheduleID, backup.StageMailState,
			"/var/lib/stalwart",
			// LOG / LOG.old.* / LOCK are RocksDB runtime artefacts —
			// not data, just bloat. Same exclusions the per-user mail
			// stage uses for its bodies tarball.
			[]string{"LOG", "LOG.old.*", "LOCK"}),
		runSystemPathStage(ctx, c, req.JobID, host, req.ScheduleID, backup.StageTLS, "/etc/letsencrypt", nil),
	)

	// security: CrowdSec + UFW rules + ModSec config. UFW + ModSec
	// dirs may be absent on minimal installs; skip-on-missing keeps
	// the stage successful with warnings.
	manifest.Stages = append(manifest.Stages,
		runSystemMultiPathStage(ctx, c, req.JobID, host, req.ScheduleID, backup.StageSecurity,
			[]string{"/etc/crowdsec", "/etc/ufw", "/etc/modsecurity"}, nil))

	// os_users: stream filtered passwd/shadow/group/gshadow as a single
	// JSON blob via restic stdin. Capture only uid >= 1000 OR primary
	// group in the system-accounts allowlist (jabali, jabali-mail,
	// jabali-sockets, pdns).
	manifest.Stages = append(manifest.Stages,
		runSystemOSUsersStage(ctx, c, req.JobID, host, req.ScheduleID))

	// data_state: jabali runtime data living outside the MariaDB dump
	// (crowdsec decisions DB, redis AOF, ACME webroot). Distro-managed
	// dirs (fstab, network, apt, sshd, sudoers,
	// cron, hostname) are intentionally NOT captured — restore target
	// is a fresh OS the operator already configured; we only own the
	// jabali plane.
	dataPaths := expandDataStatePaths()
	manifest.Stages = append(manifest.Stages,
		runSystemMultiPathStage(ctx, dataStateClient(cfg, c, dataPaths), req.JobID, host, req.ScheduleID, backup.StageDataState,
			dataPaths, nil))

	// Sum stage byte counts into the top-level ManifestRestic so the
	// panel-side finalizer can record total bytes_added/bytes_total per
	// system backup without re-walking stages[].
	for _, s := range manifest.Stages {
		jl.Printf("stage=%s status=%s bytes_added=%d bytes_total=%d items=%v warnings=%v",
			s.Name, s.Status, s.BytesAdded, s.BytesTotal, s.Items, s.Warnings)
		manifest.Restic.BytesAdded += s.BytesAdded
		manifest.Restic.BytesTotal += s.BytesTotal
	}

	// A cancelled or timed-out job must not write its manifest: the panel
	// reads the manifest snapshot as "this backup finished" (GH #2245).
	if err := ctx.Err(); err != nil {
		jl.Printf("stage=manifest skipped: %v", err)
		return fmt.Errorf("stopped before the manifest snapshot: %w", err)
	}

	jl.Printf("stage=manifest start bytes_added_total=%d bytes_total_total=%d",
		manifest.Restic.BytesAdded, manifest.Restic.BytesTotal)
	body, err := manifest.ToBytes()
	if err != nil {
		jl.Printf("stage=manifest serialize_err=%v", err)
		return fmt.Errorf("manifest serialize: %w", err)
	}
	tags := backup.SystemBackupTags(req.JobID, host, req.ScheduleID, backup.StageManifest)
	_, err = c.Backup(ctx, backup.BackupOpts{
		Stdin:     strings.NewReader(string(body)),
		StdinName: "system_manifest.json",
		Tags:      tags,
	})
	if err != nil {
		jl.Printf("stage=manifest restic_err=%v", err)
	} else {
		jl.Printf("system_backup done")
	}
	return err
}

// runSystemPathStage backs up one path tree. Missing path → skipped
// stage with warning. Excludes is a list of basenames to drop.
func runSystemPathStage(ctx context.Context, c *backup.Client, jobID, hostname, scheduleID, stageName, path string, excludes []string) backup.ManifestStage {
	st := backup.ManifestStage{Name: stageName, Tag: "stage=" + stageName}
	if _, err := os.Stat(path); err != nil {
		st.Status = backup.StageStatusSkipped
		st.Warnings = []string{fmt.Sprintf("path missing: %s", path)}
		return st
	}
	tags := backup.SystemBackupTags(jobID, hostname, scheduleID, stageName)
	excludeArgs := make([]string, 0, len(excludes))
	for _, e := range excludes {
		excludeArgs = append(excludeArgs, filepath.Join(path, e))
	}
	summary, err := c.Backup(ctx, backup.BackupOpts{
		Paths:       []string{path},
		Tags:        tags,
		ExcludeArgs: excludeArgs,
	})
	if err != nil {
		st.Status = backup.StageStatusFailed
		st.Warnings = []string{err.Error()}
		return st
	}
	st.Status = backup.StageStatusOK
	st.SnapshotID = summary.SnapshotID
	st.BytesAdded = summary.DataAdded
	st.BytesTotal = summary.TotalBytesProcessed
	return st
}

func systemBackupStatusHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	// Reuse the account-backup status shape: list snapshots tagged with
	// the job-id, report whether the manifest is present.
	return backupStatusHandler(ctx, raw)
}

func systemBackupCancelHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	return backupCancelHandler(ctx, raw)
}

// systemRestoreListManifestsHandler returns every kind=system_backup
// manifest snapshot in the supplied repo (newest first). Used by the
// CLI's interactive disaster-recovery prompt so the operator picks a
// snapshot from a real list instead of typing a ULID.
func systemRestoreListManifestsHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var req struct {
		RepoURL        string            `json:"repo_url"`
		CredentialsRef string            `json:"credentials_ref,omitempty"`
		PasswordFile   string            `json:"password_file,omitempty"`
		SFTP           *backupSFTPInputs `json:"sftp,omitempty"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, bkInvalidArg("malformed JSON body")
	}
	if req.RepoURL == "" {
		return nil, bkInvalidArg("repo_url required")
	}
	cfg, cerr := bkResticConfigWithPassword(req.RepoURL, req.CredentialsRef, req.PasswordFile, req.SFTP)
	if cerr != nil {
		return nil, bkInternal("restic config", cerr)
	}
	c := backup.New(cfg)
	snaps, err := c.Snapshots(ctx, []backup.Tag{
		backup.MakeTag(backup.TagKeyKind, backup.KindSystemBackup),
		backup.MakeTag(backup.TagKeyStage, backup.StageManifest),
	})
	if err != nil {
		return nil, bkInternal("restic snapshots", err)
	}
	type manifestRow struct {
		SnapshotID string    `json:"snapshot_id"`
		Time       time.Time `json:"time"`
		Hostname   string    `json:"hostname,omitempty"`
		Tags       []string  `json:"tags,omitempty"`
	}
	out := make([]manifestRow, 0, len(snaps))
	for _, s := range snaps {
		out = append(out, manifestRow{
			SnapshotID: s.ID,
			Time:       s.Time,
			Hostname:   s.Hostname,
			Tags:       s.Tags,
		})
	}
	// Newest first.
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].Time.After(out[i].Time) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return map[string]any{"manifests": out, "total": len(out)}, nil
}

// latestSystemManifest queries restic for snapshots tagged
// kind=system_backup AND stage=manifest, returning the newest by Time.
// Empty string + nil error = no manifest snapshots in the repo (fresh
// disaster-recovery target).
func latestSystemManifest(ctx context.Context, c *backup.Client) (string, error) {
	snaps, err := c.Snapshots(ctx, []backup.Tag{
		backup.MakeTag(backup.TagKeyKind, backup.KindSystemBackup),
		backup.MakeTag(backup.TagKeyStage, backup.StageManifest),
	})
	if err != nil {
		return "", err
	}
	var newestID string
	var newestTime time.Time
	for _, s := range snaps {
		if newestID == "" || s.Time.After(newestTime) {
			newestID = s.ID
			newestTime = s.Time
		}
	}
	return newestID, nil
}

// systemRestoreHandler is the agent-side entry point for `jabali system
// restore` (Step 11 CLI). v1 reads the system manifest, restores every
// path stage in declared order, then re-loads MariaDB dumps. Service
// stop/start + verification live in the CLI wrapper for now so we can
// observe restore status interactively without the agent sandbox.
func systemRestoreHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var req struct {
		JobID              string            `json:"job_id"`
		ManifestSnapshotID string            `json:"manifest_snapshot_id"`
		IncludeAccounts    bool              `json:"include_accounts"`
		RepoURL            string            `json:"repo_url,omitempty"`
		CredentialsRef     string            `json:"credentials_ref,omitempty"`
		PasswordFile       string            `json:"password_file,omitempty"`
		SFTP               *backupSFTPInputs `json:"sftp,omitempty"`
		// Apply, when true, runs the post-stage apply phase: load
		// panel_db SQL into MariaDB, rsync panel_config to /etc/jabali-panel,
		// rsync tls to /etc/letsencrypt. Other stages (mail_state,
		// service_config, security, os_users, data_state) are flagged
		// with a warning but not auto-applied (operator-judgement).
		Apply bool `json:"apply,omitempty"`
		// ApplyStages, when non-empty, restricts the apply phase to
		// the named stages. Empty = apply all auto-recoverable stages
		// (panel_db, panel_config, tls).
		ApplyStages []string `json:"apply_stages,omitempty"`
		// DRPairing, when set (drsync standby ticks), re-asserts this box's
		// standby identity IN THE AGENT immediately after the panel_db load.
		// The load replaces server_settings with the primary's row
		// (role=primary, no pairing); the panel-side reassert that follows is
		// a separate process an entire agent round-trip later, and a
		// scheduler tick landing inside that window read role=primary and
		// enqueued the primary's schedules on the standby (GH #331 two-node
		// drill, observed live). Doing it here shrinks the window to
		// microseconds inside one handler.
		DRPairing *drPairingReassert `json:"dr_pairing,omitempty"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, bkInvalidArg("malformed JSON body")
	}
	if !ulidRE.MatchString(req.JobID) {
		return nil, bkInvalidArg("job_id must be a 26-char ULID")
	}

	cfg, cerr := bkResticConfigWithPassword(req.RepoURL, req.CredentialsRef, req.PasswordFile, req.SFTP)
	if cerr != nil {
		return nil, bkInternal("restic config", cerr)
	}
	c := backup.New(cfg)
	// Resolve "latest" → most-recent system_backup manifest snapshot.
	// Used by the disaster-recovery path (`jabali system restore
	// --snapshot=latest`) so the operator doesn't have to know a ULID
	// to bring a fresh host back online.
	if req.ManifestSnapshotID == "" || req.ManifestSnapshotID == "latest" {
		latest, lErr := latestSystemManifest(ctx, c)
		if lErr != nil {
			return nil, bkInternal("resolve latest system manifest", lErr)
		}
		if latest == "" {
			return nil, bkInvalidArg("no system_backup manifest snapshots found in this repo")
		}
		req.ManifestSnapshotID = latest
	}
	manifestBytes, err := c.Dump(ctx, req.ManifestSnapshotID, "system_manifest.json")
	if err != nil {
		return nil, bkInternal("read system manifest", err)
	}
	manifest, err := backup.SystemManifestFromBytes(manifestBytes)
	if err != nil {
		return nil, bkInternal("parse system manifest", err)
	}

	out := struct {
		JobID         string               `json:"job_id"`
		Stages        []backupRestoreStage `json:"stages"`
		Applied       []string             `json:"applied,omitempty"`
		ApplyWarnings []string             `json:"apply_warnings,omitempty"`
	}{JobID: req.JobID}

	if err := ensureRestoreStaging(); err != nil {
		return nil, bkInternal("secure restore staging", err)
	}
	stagingRoot := filepath.Join(restoreStagingRoot(), req.JobID)

	for _, st := range manifest.Stages {
		if st.SnapshotID == "" {
			out.Stages = append(out.Stages, backupRestoreStage{
				Name: st.Name, Status: backup.StageStatusSkipped,
			})
			continue
		}
		target := filepath.Join(stagingRoot, st.Name)
		if err := os.MkdirAll(target, 0o750); err != nil {
			out.Stages = append(out.Stages, backupRestoreStage{
				Name: st.Name, Status: backup.StageStatusFailed, Error: err.Error(),
			})
			continue
		}
		if err := c.Restore(ctx, backup.RestoreOpts{SnapshotID: st.SnapshotID, Target: target}); err != nil {
			out.Stages = append(out.Stages, backupRestoreStage{
				Name: st.Name, Status: backup.StageStatusFailed, Error: err.Error(),
			})
			continue
		}
		out.Stages = append(out.Stages, backupRestoreStage{
			Name: st.Name, Status: backup.StageStatusOK,
		})
	}

	if req.Apply {
		applied, warnings := applySystemRestore(ctx, stagingRoot, manifest.Stages, req.ApplyStages)
		out.Applied = applied
		out.ApplyWarnings = warnings

		// Re-assert DR standby identity IMMEDIATELY after the panel_db load
		// replaced server_settings — before anything else can read the
		// primary's role=primary row. See the DRPairing field doc.
		if req.DRPairing != nil {
			if err := reassertDRPairingSQL(ctx, req.DRPairing); err != nil {
				out.ApplyWarnings = append(out.ApplyWarnings,
					fmt.Sprintf("dr_pairing reassert: %v (box may read as a primary — re-run `jabali dr pair`)", err))
			} else {
				out.Applied = append(out.Applied, "dr_pairing re-asserted (role=standby)")
			}
		}

		// Post-apply MariaDB account password sync. mariadb-dump
		// --single-transaction does NOT emit CREATE USER / GRANT, so
		// after a cross-host restore the local MariaDB users still
		// hold the destination host's original passwords while
		// /etc/jabali-panel/<svc>-db-password files were just
		// overwritten with the source host's. Re-sync each known
		// service account so jabali-kratos / jabali-stalwart can
		// reach their DBs without manual ALTER USER.
		dbResyncs, dbWarnings := resyncDBAccountPasswords(ctx)
		out.Applied = append(out.Applied, dbResyncs...)
		out.ApplyWarnings = append(out.ApplyWarnings, dbWarnings...)
	}

	// include_accounts walks every kind=account_backup,stage=manifest
	// snapshot in the same repo, restores newest-per-user, and (when
	// apply=true) rsyncs home + loads each per-user database via the
	// mariadb unix socket. Mail + meta stages are staged-only with
	// operator warnings (Stalwart RocksDB import is destructive on a
	// running spool; meta re-converges via reconciler).
	if req.IncludeAccounts {
		acctApplied, acctWarnings := restoreAccounts(ctx, c, req.JobID, stagingRoot, req.Apply)
		out.Applied = append(out.Applied, acctApplied...)
		out.ApplyWarnings = append(out.ApplyWarnings, acctWarnings...)
	}

	// On a successful apply, clean the staging tree to reclaim disk
	// (per-user home tree + every restic restore lands here; multi-GB
	// per run × multiple runs filled the disk to 87% on mx, which
	// crashed migration 106 with "no space left on device"). Inspect
	// runs (apply=false) leave staging in place so the operator can
	// review.
	if req.Apply {
		if err := os.RemoveAll(stagingRoot); err != nil {
			out.ApplyWarnings = append(out.ApplyWarnings,
				fmt.Sprintf("staging cleanup: %v", err))
		} else {
			out.Applied = append(out.Applied, "staging cleaned: "+stagingRoot)
		}
	} else {
		markRestoreStagingKept(stagingRoot)
		out.ApplyWarnings = append(out.ApplyWarnings, "staging kept at "+stagingRoot+"; "+keptRestoreNote)
	}
	return out, nil
}

// PowerDNS DB credential contract — MUST match what install.sh writes into
// /etc/jabali-panel/pdns.env and /etc/powerdns/pdns.d/01-jabali-mysql.conf.
// TestPdnsResyncMatchesInstallContract pins both sides.
const (
	pdnsEnvFile        = "/etc/jabali-panel/pdns.env"
	pdnsEnvPasswordVar = "PDNS_DB_PASSWORD"
	pdnsMariaDBUser    = "jabali_pdns"
)

// drPairingReassert carries the standby identity to re-stamp after a
// panel_db load (GH #331). DestinationName re-resolves the DR channel among
// the primary's replicated destination rows; DestinationID is the fallback
// when no row carries that name.
type drPairingReassert struct {
	DestinationID   string `json:"destination_id"`
	DestinationName string `json:"destination_name"`
	PeerLabel       string `json:"peer_label"`
	PairedAt        string `json:"paired_at,omitempty"` // RFC3339
}

// drPairingIDRE constrains the fallback destination id to a ULID shape so it
// can be embedded in SQL without becoming an injection vector.
var drPairingIDRE = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)

// reassertDRPairingSQL re-stamps the four-column DR identity block on the
// single server_settings row via the mariadb socket, remapping the
// destination by name against the just-loaded (primary's) rows. All string
// values are quote-escaped; the fallback id must be a ULID.
func reassertDRPairingSQL(ctx context.Context, p *drPairingReassert) error {
	if !drPairingIDRE.MatchString(p.DestinationID) {
		return fmt.Errorf("destination_id %q is not a ULID", p.DestinationID)
	}
	pairedAt := "NULL"
	if p.PairedAt != "" {
		t, err := time.Parse(time.RFC3339, p.PairedAt)
		if err != nil {
			return fmt.Errorf("paired_at: %w", err)
		}
		pairedAt = fmt.Sprintf("'%s'", t.UTC().Format("2006-01-02 15:04:05.000000"))
	}
	stmt := fmt.Sprintf(
		"UPDATE jabali_panel.server_settings SET server_role='standby', "+
			"dr_destination_id=COALESCE((SELECT id FROM jabali_panel.backup_destinations WHERE name='%s' LIMIT 1),'%s'), "+
			"dr_peer_label='%s', dr_paired_at=%s WHERE 1=1;",
		sqlEscape(p.DestinationName), p.DestinationID, sqlEscape(p.PeerLabel), pairedAt)
	cmd := execCommandContext(ctx, "mariadb",
		"--protocol=socket", "--socket=/run/mysqld/mysqld.sock", "-e", stmt)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("mariadb: %w (output: %s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// resyncDBAccountPasswords re-runs ALTER USER for every known
// jabali-plane MariaDB account using the password file the just-
// applied panel_config landed at /etc/jabali-panel/. No-op on a host
// where the password file is missing or the MariaDB user doesn't
// exist (a non-jabali host with the same /etc/jabali-panel layout).
func resyncDBAccountPasswords(ctx context.Context) ([]string, []string) {
	type acct struct {
		mariadbUser  string
		host         string
		passwordFile string
	}
	accts := []acct{
		{mariadbUser: "jabali_kratos", host: "localhost", passwordFile: "/etc/jabali-panel/kratos-db-password"},
		{mariadbUser: "jabali-stalwart-ro", host: "localhost", passwordFile: "/etc/jabali-panel/stalwart-mariadb.password"},
	}
	// pdns password lives in pdns.env as PDNS_DB_PASSWORD for MariaDB user
	// jabali_pdns (both set by install.sh's 01-jabali-mysql.conf block). This
	// resync previously looked for PDNS_GMYSQL_PASSWORD / user "pdns" —
	// names that exist in NO install — so PowerDNS came out of every
	// cross-host restore with "Access denied for user 'jabali_pdns'" until
	// a manual ALTER USER (GH #331 two-node drill finding: a promoted DR
	// standby had no DNS).
	if pdnsPW, ok := readEnvFileVar(pdnsEnvFile, pdnsEnvPasswordVar); ok && pdnsPW != "" {
		// Persist to a tmp file so the helper signature stays uniform.
		tmp, terr := writeTempStr(pdnsPW)
		if terr == nil {
			defer os.Remove(tmp)
			accts = append(accts, acct{mariadbUser: pdnsMariaDBUser, host: "localhost", passwordFile: tmp})
		}
	}

	var applied, warnings []string
	for _, a := range accts {
		raw, err := os.ReadFile(a.passwordFile) // #nosec G304 — fixed allowlist
		if err != nil {
			warnings = append(warnings,
				fmt.Sprintf("db-account resync %s: read password %s: %v", a.mariadbUser, a.passwordFile, err))
			continue
		}
		pw := strings.TrimRight(string(raw), "\n")
		if pw == "" {
			warnings = append(warnings,
				fmt.Sprintf("db-account resync %s: password file empty", a.mariadbUser))
			continue
		}
		// ALTER USER ... IDENTIFIED BY '<pw>', on the client's stdin so
		// the password stays off the command line.
		stmt := fmt.Sprintf("ALTER USER '%s'@'%s' IDENTIFIED BY '%s'; FLUSH PRIVILEGES;",
			a.mariadbUser, a.host, sqlEscape(pw))
		cmd := sqlOnStdin(ctx, stmt, "mariadb",
			"--protocol=socket", "--socket=/run/mysqld/mysqld.sock",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			// 1396 = user doesn't exist on this host. Demote to warning.
			warnings = append(warnings,
				fmt.Sprintf("db-account resync %s: %v (output: %s)", a.mariadbUser, err,
					strings.TrimSpace(string(out))))
			continue
		}
		applied = append(applied, fmt.Sprintf("db-account-password: %s", a.mariadbUser))
	}
	return applied, warnings
}

// readEnvFileVar pulls KEY=VALUE out of a shell-style env file. Returns
// (value, true) on hit, ("", false) on miss / unreadable file.
func readEnvFileVar(path, key string) (string, bool) {
	raw, err := os.ReadFile(path) // #nosec G304 — fixed allowlist of env files
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.HasPrefix(line, key+"=") {
			continue
		}
		val := strings.TrimPrefix(line, key+"=")
		val = strings.Trim(val, `"'`)
		return val, true
	}
	return "", false
}

// writeTempStr stashes a small string into /run/jabali for a short-
// lived password handoff. 0600 root.
func writeTempStr(s string) (string, error) {
	if err := os.MkdirAll("/run/jabali", 0o750); err != nil {
		return "", err
	}
	f, err := os.CreateTemp("/run/jabali", "tmpw-*")
	if err != nil {
		return "", err
	}
	if _, werr := f.WriteString(s); werr != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return "", werr
	}
	_ = f.Chmod(0o600)
	return f.Name(), f.Close()
}

// sqlEscape escapes s for a single-quoted MariaDB string literal; the caller
// wraps the result in the quotes. MariaDB reads a backslash inside a literal
// as an escape (unless sql_mode has NO_BACKSLASH_ESCAPES), so a value holding
// \' or ending in \ would close the literal early and run what follows as
// SQL: the account reconstruction writes tenants' text this way, as root
// (GH #1993). Backslashes are doubled first, then quotes. Under
// NO_BACKSLASH_ESCAPES a backslash is stored twice, but the literal holds.
func sqlEscape(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return escapeLineBreaks(strings.ReplaceAll(s, "'", "''"))
}

// applySystemRestore walks staged restore output and applies the
// recoverable stages onto a freshly-installed host. Conservative:
// only panel_db (SQL load) + panel_config (rsync) + tls (rsync) are
// auto-applied. Service/state stages produce a warning so the
// operator addresses them after watching the panel come back up.
func applySystemRestore(ctx context.Context, stagingRoot string, stages []backup.ManifestStage, only []string) ([]string, []string) {
	whitelist := map[string]bool{}
	for _, s := range only {
		whitelist[s] = true
	}
	skip := func(name string) bool {
		if len(whitelist) == 0 {
			return false
		}
		return !whitelist[name]
	}
	var applied, warnings []string
	for _, st := range stages {
		if skip(st.Name) {
			continue
		}
		stageDir := filepath.Join(stagingRoot, st.Name)
		switch st.Name {
		case backup.StagePanelDB:
			if err := applyPanelDBStage(ctx, stageDir, st); err != nil {
				warnings = append(warnings, fmt.Sprintf("panel_db (%v): %v", st.Items, err))
				continue
			}
			applied = append(applied, fmt.Sprintf("panel_db: %v", st.Items))
		case backup.StagePanelConfig:
			if err := rsyncStageOnto(ctx, stageDir, "/etc/jabali-panel", []string{"restic-repo.password"}); err != nil {
				warnings = append(warnings, fmt.Sprintf("panel_config: %v", err))
				continue
			}
			applied = append(applied, "panel_config → /etc/jabali-panel")
			// GH #1169 gap 4: rsync preserved the SOURCE box's numeric uid/gid, so
			// on a cross-host restore /etc/jabali-panel files owned by system
			// accounts (jabali, jabali-mail) whose ids differ here become
			// unreadable by the local panel. Re-point them by NAME using the
			// restore's own os_users.json.
			ownApplied, ownWarn := normalizePanelConfigOwnership(stagingRoot, "/etc/jabali-panel")
			applied = append(applied, ownApplied...)
			warnings = append(warnings, ownWarn...)
			stateApplied, stateWarn := applyPanelStateDirs(stageDir)
			applied = append(applied, stateApplied...)
			warnings = append(warnings, stateWarn...)
		case backup.StageTLS:
			if err := rsyncStageOnto(ctx, stageDir, "/etc/letsencrypt", nil); err != nil {
				warnings = append(warnings, fmt.Sprintf("tls: %v", err))
				continue
			}
			applied = append(applied, "tls → /etc/letsencrypt")
		case backup.StageMailState:
			// Stalwart RocksDB requires the service stopped first. Only
			// apply when explicitly requested via apply_stages, since
			// auto-applying mid-disaster could corrupt a running mail spool.
			if !whitelist[st.Name] {
				warnings = append(warnings,
					fmt.Sprintf("mail_state staged at %s — pass --apply-stage=mail_state to load (stops Stalwart, rsync, restarts)",
						stageDir))
				continue
			}
			if err := applyMailState(ctx, stageDir); err != nil {
				warnings = append(warnings, fmt.Sprintf("mail_state: %v", err))
				continue
			}
			applied = append(applied, "mail_state → /var/lib/stalwart")
		case backup.StageServiceConfig:
			if !whitelist[st.Name] {
				warnings = append(warnings,
					fmt.Sprintf("service_config staged at %s — pass --apply-stage=service_config to overwrite nginx/php/systemd configs",
						stageDir))
				continue
			}
			// nginx, php pools, systemd drop-ins. Reload nginx after.
			if err := rsyncStageOnto(ctx, stageDir, "/etc/nginx", nil); err != nil {
				warnings = append(warnings, fmt.Sprintf("service_config nginx: %v", err))
			}
			if err := rsyncStageOnto(ctx, stageDir, "/etc/php", nil); err != nil {
				warnings = append(warnings, fmt.Sprintf("service_config php: %v", err))
			}
			_ = execCommandContext(ctx, "systemctl", "daemon-reload").Run()
			_ = execCommandContext(ctx, "systemctl", "reload", "nginx").Run()
			applied = append(applied, "service_config → /etc/nginx + /etc/php")
		case backup.StageSecurity:
			if !whitelist[st.Name] {
				warnings = append(warnings,
					fmt.Sprintf("security staged at %s — pass --apply-stage=security to overwrite UFW/CrowdSec",
						stageDir))
				continue
			}
			if err := rsyncStageOnto(ctx, stageDir, "/etc/ufw", nil); err != nil {
				warnings = append(warnings, fmt.Sprintf("security ufw: %v", err))
			}
			if err := rsyncStageOnto(ctx, stageDir, "/etc/crowdsec", nil); err != nil {
				warnings = append(warnings, fmt.Sprintf("security crowdsec: %v", err))
			}
			applied = append(applied, "security → /etc/ufw + /etc/crowdsec")
		case backup.StageOSUsers:
			// ADD-MISSING-ONLY merge (GH #331 two-node drill): a promoted DR
			// standby is a box where the tenant Linux users never existed,
			// and nothing else creates them. Existing users are never
			// modified, uid/gid conflicts are skipped with a warning — the
			// "cross-host /etc/passwd merge" hazard the old blanket warning
			// pointed at is the MODIFY case, which this never does. Still
			// whitelist-gated: only an explicit apply_stages request (the
			// promote path) runs it.
			if !whitelist[st.Name] {
				warnings = append(warnings,
					fmt.Sprintf("os_users staged at %s — pass --apply-stage=os_users to merge missing tenant users (add-only)", stageDir))
				continue
			}
			a, w := applyOSUsersMerge(ctx, stageDir)
			applied = append(applied, a...)
			warnings = append(warnings, w...)
		case backup.StageDataState:
			warnings = append(warnings,
				fmt.Sprintf("stage %q staged at %s — apply manually (auto-apply unsafe: per-user account_full restore)",
					st.Name, stageDir))
		}
	}
	return applied, warnings
}

func applyMailState(ctx context.Context, stageDir string) error {
	_ = execCommandContext(ctx, "systemctl", "stop", "jabali-stalwart.service").Run()
	defer func() {
		_ = execCommandContext(context.Background(), "systemctl", "start", "jabali-stalwart.service").Run()
	}()
	return rsyncStageOnto(ctx, stageDir, "/var/lib/stalwart", nil)
}

// applyPanelDBStage pipes the dumped SQL file from a panel_db
// restic snapshot back into MariaDB. The snapshot was created via
// `mariadb-dump <db> | restic backup --stdin --stdin-name=<db>.sql`,
// so after restore the file lives at <stageDir>/<db>.sql.
func applyPanelDBStage(ctx context.Context, stageDir string, st backup.ManifestStage) error {
	if len(st.Items) == 0 {
		return fmt.Errorf("manifest stage missing db name")
	}
	db := st.Items[0]
	// Only the panel's own databases are loaded, whatever a backup names.
	if !isSystemPanelDatabase(db) {
		return fmt.Errorf("%q is not a panel database (%s)", db, strings.Join(systemPanelDatabases, ", "))
	}
	candidates := []string{
		filepath.Join(stageDir, db+".sql"),
		filepath.Join(stageDir, "stdin"), // restic default name when StdinName empty
	}
	var src string
	for _, p := range candidates {
		if _, err := os.Lstat(p); err == nil {
			src = p
			break
		}
	}
	if src == "" {
		return fmt.Errorf("no SQL file in %s", stageDir)
	}
	// The dump must be a file of the backup's own, never a link to one.
	f, err := os.OpenFile(src, os.O_RDONLY|unix.O_NOFOLLOW, 0) // #nosec G304 — path built from server-controlled stage dir
	if err != nil {
		return fmt.Errorf("open %s: %w", src, err)
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", src)
	}
	cmd := execCommandContext(ctx, "mariadb",
		"--protocol=socket",
		"--socket=/run/mysqld/mysqld.sock",
		"--",
		db,
	)
	cmd.Stdin = f
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("mariadb load %s: %w (output: %s)", db, err,
			strings.TrimSpace(string(out)))
	}
	return nil
}

// rsyncStageOnto mirrors a staged directory tree onto the live target
// path. excludes are filenames (basename match) skipped during the
// copy — used for restic-repo.password which the operator already
// installed manually before the restore dispatch (see
// install_disaster_restore in install.sh).
//
// The staged tree is checked first, and nothing is applied when it fails:
// every folder from stageDir down to the staged target must be a folder, not
// a link, and no link in it may point outside target once in place (see
// linkStaysIn).
func rsyncStageOnto(ctx context.Context, stageDir, target string, excludes []string) error {
	src, err := stagedSource(stageDir, target)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return fmt.Errorf("mkdir target: %w", err)
	}
	args := []string{"-a", "--delete-after"}
	for _, e := range excludes {
		args = append(args, "--exclude="+e)
	}
	args = append(args, src+"/", target+"/")
	cmd := execCommandContext(ctx, "rsync", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("rsync %s -> %s: %w (output: %s)", src, target, err,
			strings.TrimSpace(string(out)))
	}
	return nil
}

// stagedSource returns where the staged tree holds target. It mirrors the
// original absolute path: e.g.
// stageDir=/var/lib/jabali-backups/restore-staging/<job>/panel_config
// holds <stageDir>/etc/jabali-panel/... for /etc/jabali-panel. Each folder on
// the way must be a real folder, and no link in the tree may point outside
// target.
func stagedSource(stageDir, target string) (string, error) {
	src := filepath.Join(stageDir, target)
	p := stageDir
	for _, c := range strings.Split(strings.TrimPrefix(target, "/"), "/") {
		p = filepath.Join(p, c)
		fi, err := os.Lstat(p)
		if err != nil {
			return "", fmt.Errorf("staged source %s/ missing: %w", src, err)
		}
		if !fi.IsDir() {
			return "", fmt.Errorf("staged source %s/: %s is not a folder", src, p)
		}
	}
	bad, err := outsideLinks(src, target)
	if err != nil {
		return "", fmt.Errorf("check staged links: %w", err)
	}
	if len(bad) > 0 {
		return "", fmt.Errorf("nothing applied: the staged %s holds links that point outside it: %s", target, strings.Join(bad, "; "))
	}
	return src, nil
}

// isSystemPanelDatabase reports whether db is one of systemPanelDatabases.
func isSystemPanelDatabase(db string) bool {
	for _, d := range systemPanelDatabases {
		if d == db {
			return true
		}
	}
	return false
}

// restoreLinkRoots are folders a restored link may point into besides the
// restore target itself: Debian's nginx modules-enabled links point at
// /usr/share/nginx/modules-available.
var restoreLinkRoots = map[string][]string{
	"/etc/nginx": {"/usr/share/nginx"},
}

// outsideLinks lists the links in the staged tree src, which is restored onto
// target, that would point outside target (and its restoreLinkRoots) once in
// place. The links a backup normally holds stay inside: nginx sites-enabled,
// letsencrypt live/, php conf.d, the crowdsec hub, a user's default.cred.
func outsideLinks(src, target string) ([]string, error) {
	roots := append([]string{target}, restoreLinkRoots[target]...)
	var bad []string
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		dest, err := os.Readlink(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if live := filepath.Join(target, rel); !linkStaysIn(live, dest, roots) {
			bad = append(bad, live+" -> "+dest)
		}
		return nil
	})
	return bad, err
}

// linkStaysIn reports whether a link at live pointing at dest lands inside
// one of roots. ".." is taken only at the start of a relative dest: after a
// name, the name may itself be a link and ".." would climb from wherever it
// points, which a lexical check can't follow.
func linkStaysIn(live, dest string, roots []string) bool {
	leading := !filepath.IsAbs(dest)
	for _, c := range strings.Split(dest, "/") {
		switch c {
		case "", ".":
		case "..":
			if !leading {
				return false
			}
		default:
			leading = false
		}
	}
	resolved := dest
	if !filepath.IsAbs(dest) {
		resolved = filepath.Join(filepath.Dir(live), dest)
	}
	resolved = filepath.Clean(resolved)
	for _, r := range roots {
		if resolved == r || strings.HasPrefix(resolved, r+"/") {
			return true
		}
	}
	return false
}

// panelStateDirs are the panel's own files outside /etc/jabali-panel that
// travel in panel_config (GH #2502): the server-wide logos and each
// domain's webmail branding pictures. Rows in panel_db name them, and
// they belong to the panel's service user.
var panelStateDirs = []string{"/var/lib/jabali-panel/branding", "/var/lib/jabali-panel/webmail-branding"}

// panelConfigPaths is what panel_config captures: /etc/jabali-panel and the
// panelStateDirs this host has. A host with no webmail branding has no such
// directory, which is not worth a warning on every backup.
func panelConfigPaths() []string {
	paths := []string{"/etc/jabali-panel"}
	for _, d := range panelStateDirs {
		if _, err := os.Stat(d); err == nil {
			paths = append(paths, d)
		}
	}
	return paths
}

// applyPanelStateDirs puts back the panelStateDirs a panel_config stage
// holds. A backup made before they were captured has none, which is not an
// error.
func applyPanelStateDirs(stageDir string) (applied, warnings []string) {
	for _, d := range panelStateDirs {
		if _, err := os.Lstat(filepath.Join(stageDir, d)); err != nil {
			continue
		}
		if err := swapInPanelStateDir(stageDir, d); err != nil {
			warnings = append(warnings, fmt.Sprintf("panel_config %s: %v", d, err))
			continue
		}
		applied = append(applied, "panel_config → "+d)
	}
	return applied, warnings
}

// swapInPanelStateDir puts the staged d in place of the live one, as the
// backup holds it, owned by the owner of d's parent: the panel's user, which
// install.sh gives /var/lib/jabali-panel.
//
// The panel's user owns that parent, so while a restore runs it can put a
// link where d, or a folder under it, was, and root would write or delete
// wherever the link points. So the restore never writes into the live tree:
// it gives the staged copy, in the staging that only root can enter, to the
// panel's user, and swaps it with the live d in one rename. The old d lands
// in the staging and is removed there.
func swapInPanelStateDir(stageDir, d string) error {
	src, err := stagedSource(stageDir, d)
	if err != nil {
		return err
	}
	parent := filepath.Dir(d)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", parent, err)
	}
	pfd, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	var st unix.Stat_t
	if err := unix.Fstat(pfd, &st); err != nil {
		return err
	}
	// src sits in the staging only root can enter; the walk is still by file
	// descriptor so a link inside the staged tree is changed, never followed.
	if err := fsperm.ChownTree(filepath.Dir(src), src, int(st.Uid), int(st.Gid)); err != nil {
		return fmt.Errorf("give the staged copy to the panel's user: %w", err)
	}
	sfd, err := unix.Open(filepath.Dir(src), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(sfd)
	name := filepath.Base(d)
	err = unix.Renameat2(sfd, name, pfd, name, unix.RENAME_EXCHANGE)
	if errors.Is(err, unix.ENOENT) {
		// No live d to swap with.
		err = unix.Renameat2(sfd, name, pfd, name, unix.RENAME_NOREPLACE)
	}
	if errors.Is(err, unix.EXDEV) {
		return fmt.Errorf("not restored: %s is on another filesystem than the restore's staging", parent)
	}
	if err != nil {
		return err
	}
	if err := os.RemoveAll(src); err != nil {
		return fmt.Errorf("remove the replaced copy from the staging: %w", err)
	}
	return nil
}

// runSystemMultiPathStage is the multi-path variant of runSystemPathStage.
// One restic snapshot covers every existing path in the list. Missing
// paths are recorded as warnings but don't fail the stage. Empty path
// list (every entry missing) → status=skipped.
func runSystemMultiPathStage(ctx context.Context, c *backup.Client, jobID, hostname, scheduleID, stageName string, paths, excludes []string) backup.ManifestStage {
	st := backup.ManifestStage{Name: stageName, Tag: "stage=" + stageName}
	keep := make([]string, 0, len(paths))
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			st.Warnings = append(st.Warnings, fmt.Sprintf("path missing: %s", p))
			continue
		}
		keep = append(keep, p)
	}
	if len(keep) == 0 {
		st.Status = backup.StageStatusSkipped
		return st
	}
	tags := backup.SystemBackupTags(jobID, hostname, scheduleID, stageName)
	excludeArgs := make([]string, 0, len(excludes))
	for _, e := range excludes {
		excludeArgs = append(excludeArgs, e)
	}
	summary, err := c.Backup(ctx, backup.BackupOpts{
		Paths:       keep,
		Tags:        tags,
		ExcludeArgs: excludeArgs,
	})
	if err != nil {
		st.Status = backup.StageStatusFailed
		st.Warnings = append(st.Warnings, err.Error())
		return st
	}
	st.Status = backup.StageStatusOK
	st.SnapshotID = summary.SnapshotID
	st.BytesAdded = summary.DataAdded
	st.BytesTotal = summary.TotalBytesProcessed
	st.Items = keep
	return st
}

// expandServiceConfigPaths returns the concrete /etc paths that exist
// on this host for the service_config stage. Glob-style expansion done
// here so missing trees don't break the stage and so the manifest
// records exactly which paths were captured.
func expandServiceConfigPaths() []string {
	// Only configs jabali itself installs/manages. Distro-shipped trees
	// (/etc/nginx/nginx.conf, /etc/php/*/php.ini, /etc/redis/redis.conf
	// when not jabali-installed, /etc/clamav/clamd.conf when distro-
	// shipped) are owned by the OS image — re-installing jabali on the
	// restore host re-populates them. Capturing them would risk
	// stomping on the destination's distro config when the operator
	// runs the same installer there.
	out := []string{}
	for _, p := range []string{
		"/etc/stalwart",
		"/etc/powerdns",
		"/etc/jabali-bulwark",
	} {
		if _, err := os.Stat(p); err == nil {
			out = append(out, p)
		}
	}
	// nginx: only jabali-generated entries (sites-* are 1-per-domain
	// site files install.sh + reconciler write; nginx.conf + conf.d are
	// distro-shipped + jabali-installer territory, NOT per-deployment
	// state).
	if matches, _ := filepath.Glob("/etc/nginx/sites-*"); len(matches) > 0 {
		out = append(out, matches...)
	}
	// PHP: only jabali pool drop-ins (per-user-slices). The rest of
	// /etc/php/*/fpm is package-shipped + jabali installer territory.
	if matches, _ := filepath.Glob("/etc/php/*/fpm/pool.d/jabali-*"); len(matches) > 0 {
		out = append(out, matches...)
	}
	// systemd: jabali-installed units + drop-ins ONLY. Generic system
	// units belong to the OS image.
	for _, glob := range []string{
		"/etc/systemd/system/jabali-*.service",
		"/etc/systemd/system/jabali-*.service.d",
		"/etc/systemd/system/jabali-*.timer",
	} {
		if matches, _ := filepath.Glob(glob); len(matches) > 0 {
			out = append(out, matches...)
		}
	}
	// jabali-installed cron files. cron.d is otherwise distro
	// territory; jabali-* prefix is what install.sh writes.
	if matches, _ := filepath.Glob("/etc/cron.d/jabali-*"); len(matches) > 0 {
		out = append(out, matches...)
	}
	return out
}

// dataStateClient returns the client for the data_state stage: when the
// stage reads the docker-apps tree (tenant-writable) it runs restic through the
// no-link-follow helper; the other data_state paths are root-owned and not
// tenant-writable, so normal mounts are fine.
func dataStateClient(cfg backup.ResticConfig, c *backup.Client, paths []string) *backup.Client {
	if !slices.Contains(paths, dockerAppDataRoot) {
		return c
	}
	return nosymfollowClient(cfg, dockerAppDataRoot)
}

// expandDataStatePaths returns runtime-data directories that aren't
// part of the panel-plane MariaDB dump but still hold jabali state:
// crowdsec decisions DB (jabali-installed bouncers + scenarios), redis
// AOF (jabali notification queue), ACME webroot. NOT included:
// /var/lib/clamav (~250 MB signatures; freshclam re-fetches on
// restore), /var/log/* (ephemeral).
func expandDataStatePaths() []string {
	out := []string{}
	for _, p := range []string{
		"/var/lib/crowdsec",
		"/var/lib/redis",
		"/var/lib/jabali-panel-acme",
		// Docker-app data (bind mounts + compose under dockerAppDataRoot).
		// Without this a server migration restored only the docker_apps DB
		// rows + re-provisioned EMPTY containers; the actual app volumes never
		// transferred (GH #297). Stat-guarded, so absent on non-docker hosts.
		dockerAppDataRoot,
	} {
		if _, err := os.Stat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// runSystemPanelDBStage dumps each panel-plane database (jabali_panel,
// jabali_kratos, jabali_pdns) via mariadb-dump piped to restic --stdin,
// one snapshot per DB tagged stage=panel_db,db=<name>. Returns one
// ManifestStage per database so the system manifest can record per-DB
// status separately.
func runSystemPanelDBStage(ctx context.Context, c *backup.Client, jobID, hostname, scheduleID string) []backup.ManifestStage {
	if _, err := exec.LookPath("mariadb-dump"); err != nil {
		return []backup.ManifestStage{{
			Name:     backup.StagePanelDB,
			Tag:      "stage=panel_db",
			Status:   backup.StageStatusSkipped,
			Warnings: []string{"mariadb-dump not on PATH"},
		}}
	}
	stages := make([]backup.ManifestStage, 0, len(systemPanelDatabases))
	for _, db := range systemPanelDatabases {
		stages = append(stages, dumpOneSystemDB(ctx, c, jobID, hostname, scheduleID, db))
	}
	return stages
}

// systemDBExists reports whether a MariaDB schema is present. Used to skip
// the dump of an OPTIONAL system database that isn't installed (GH #502):
// jabali_pdns only exists when the DNS module is enabled, so on a
// DNS-less install mariadb-dump would exit 2 ("Unknown database") and mark
// the whole system backup Partial for a database that was never supposed to
// be there. A lookup failure returns true so we still attempt the dump
// (fail loud rather than silently skip a real DB). Overridable for tests.
var systemDBExists = func(ctx context.Context, db string) bool {
	out, err := execCommandContext(ctx, "mariadb", "-N", "-B", "-e",
		fmt.Sprintf("SELECT SCHEMA_NAME FROM information_schema.schemata WHERE SCHEMA_NAME = '%s'", db)).Output()
	if err != nil {
		return true
	}
	return strings.TrimSpace(string(out)) == db
}

func dumpOneSystemDB(ctx context.Context, c *backup.Client, jobID, hostname, scheduleID, db string) backup.ManifestStage {
	st := backup.ManifestStage{
		Name:  backup.StagePanelDB,
		Tag:   fmt.Sprintf("stage=panel_db,db=%s", db),
		Items: []string{db},
	}
	// Skip (not fail) an optional system DB that isn't installed — e.g.
	// jabali_pdns on a server without the DNS module (GH #502). Dumping a
	// non-existent DB exits 2 and would otherwise mark the whole backup
	// Partial on an otherwise-clean fresh server.
	if !systemDBExists(ctx, db) {
		st.Status = backup.StageStatusSkipped
		st.Warnings = []string{fmt.Sprintf("database %s not present — skipped (component not installed)", db)}
		return st
	}
	cmd := execCommandContext(ctx, "mariadb-dump",
		"--single-transaction", "--skip-lock-tables",
		"--routines", "--triggers", "--events",
		"--hex-blob",
		db,
	)
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		st.Status = backup.StageStatusFailed
		st.Warnings = []string{fmt.Sprintf("stdout pipe: %v", err)}
		return st
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		st.Status = backup.StageStatusFailed
		st.Warnings = []string{fmt.Sprintf("start mariadb-dump %s: %v", db, err)}
		return st
	}
	tags := backup.SystemBackupTags(jobID, hostname, scheduleID, backup.StagePanelDB)
	tags = append(tags, backup.MakeTag(backup.TagKeyDB, db))

	pr, pw := io.Pipe()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer pw.Close()
		_, _ = io.Copy(pw, stdoutPipe)
	}()

	summary, backupErr := c.Backup(ctx, backup.BackupOpts{
		Stdin:     pr,
		StdinName: db + ".sql",
		Tags:      tags,
	})
	if backupErr != nil {
		stopDump(cmd, stdoutPipe, pr, backupErr)
	}
	wg.Wait()
	waitErr := cmd.Wait()
	if backupErr != nil {
		st.Status = backup.StageStatusFailed
		st.Warnings = []string{fmt.Sprintf("restic backup --stdin: %v", backupErr)}
		return st
	}
	if waitErr != nil {
		st.Status = backup.StageStatusFailed
		st.Warnings = []string{fmt.Sprintf("mariadb-dump %s: %v: %s", db, waitErr, strings.TrimSpace(stderrBuf.String()))}
		return st
	}
	st.Status = backup.StageStatusOK
	st.SnapshotID = summary.SnapshotID
	st.BytesAdded = summary.DataAdded
	st.BytesTotal = summary.TotalBytesProcessed
	return st
}

// runSystemOSUsersStage parses /etc/passwd, /etc/shadow, /etc/group,
// /etc/gshadow and emits a single os_users.json blob with only the
// hosting-relevant entries: uid >= 1000, OR primary group name in
// systemUsersGroupAllowlist, OR group name itself in the allowlist.
// The blob is piped through restic --stdin tagged stage=os_users.
func runSystemOSUsersStage(ctx context.Context, c *backup.Client, jobID, hostname, scheduleID string) backup.ManifestStage {
	st := backup.ManifestStage{Name: backup.StageOSUsers, Tag: "stage=os_users"}

	users, err := loadFilteredOSUsers()
	if err != nil {
		st.Status = backup.StageStatusFailed
		st.Warnings = []string{err.Error()}
		return st
	}
	body, err := json.MarshalIndent(users, "", "  ")
	if err != nil {
		st.Status = backup.StageStatusFailed
		st.Warnings = []string{fmt.Sprintf("marshal os_users: %v", err)}
		return st
	}
	tags := backup.SystemBackupTags(jobID, hostname, scheduleID, backup.StageOSUsers)
	summary, err := c.Backup(ctx, backup.BackupOpts{
		Stdin:     bytes.NewReader(body),
		StdinName: "os_users.json",
		Tags:      tags,
	})
	if err != nil {
		st.Status = backup.StageStatusFailed
		st.Warnings = []string{err.Error()}
		return st
	}
	st.Status = backup.StageStatusOK
	st.SnapshotID = summary.SnapshotID
	st.BytesAdded = summary.DataAdded
	st.BytesTotal = summary.TotalBytesProcessed
	return st
}

type osUsersBundle struct {
	Passwd  []string `json:"passwd"`
	Shadow  []string `json:"shadow"`
	Group   []string `json:"group"`
	GShadow []string `json:"gshadow"`
}

// loadFilteredOSUsers walks /etc/{passwd,shadow,group,gshadow} keeping
// only entries that match the hosting filter:
//   - passwd/shadow: uid >= 1000 OR primary group in allowlist
//   - group/gshadow: group name in allowlist
//
// Errors reading any single file are reported as warnings but don't
// block the others — partial os_users data still beats no os_users
// snapshot at all.
func loadFilteredOSUsers() (*osUsersBundle, error) {
	keepUsers, primaryGIDs, err := selectOSUsernames("/etc/passwd")
	if err != nil {
		return nil, fmt.Errorf("read /etc/passwd: %w", err)
	}
	bundle := &osUsersBundle{}

	if rows, err := readGroupFile("/etc/group", systemUsersGroupAllowlist, primaryGIDs); err == nil {
		for _, line := range rows {
			bundle.Group = append(bundle.Group, line.line)
		}
	} else {
		return nil, err
	}

	if rows, err := readUsernameKeyedFile("/etc/passwd", keepUsers); err == nil {
		bundle.Passwd = rows
	}
	if rows, err := readUsernameKeyedFile("/etc/shadow", keepUsers); err == nil {
		bundle.Shadow = rows
	}
	if rows, err := readGroupShadowFile("/etc/gshadow", systemUsersGroupAllowlist); err == nil {
		bundle.GShadow = rows
	}
	return bundle, nil
}

// selectOSUsernames returns:
//   - usernames whose uid >= 1000 OR whose primary GID maps to a name in
//     systemUsersGroupAllowlist
//   - the set of primary GIDs referenced by those users (used to also
//     keep matching /etc/group rows that aren't already in the allowlist)
func selectOSUsernames(passwdPath string) (map[string]struct{}, map[int]struct{}, error) {
	groupNameByGID, err := readGroupGIDMap("/etc/group")
	if err != nil {
		return nil, nil, err
	}
	users := map[string]struct{}{}
	gids := map[int]struct{}{}
	f, err := os.Open(passwdPath) //nolint:gosec
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, ":")
		if len(parts) < 4 {
			continue
		}
		username := parts[0]
		uid, _ := strconv.Atoi(parts[2])
		gid, _ := strconv.Atoi(parts[3])
		groupName := groupNameByGID[gid]
		_, allowGroup := systemUsersGroupAllowlist[groupName]
		if uid >= 1000 || allowGroup {
			users[username] = struct{}{}
			gids[gid] = struct{}{}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, nil, err
	}
	return users, gids, nil
}

func readGroupGIDMap(path string) (map[int]string, error) {
	f, err := os.Open(path) //nolint:gosec
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[int]string{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		parts := strings.Split(line, ":")
		if len(parts) < 3 {
			continue
		}
		gid, _ := strconv.Atoi(parts[2])
		out[gid] = parts[0]
	}
	return out, scanner.Err()
}

// readUsernameKeyedFile returns lines whose first colon-separated field
// is in `keep`. Used for /etc/passwd and /etc/shadow.
func readUsernameKeyedFile(path string, keep map[string]struct{}) ([]string, error) {
	f, err := os.Open(path) //nolint:gosec
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		idx := strings.IndexByte(line, ':')
		if idx <= 0 {
			continue
		}
		if _, ok := keep[line[:idx]]; ok {
			out = append(out, line)
		}
	}
	return out, scanner.Err()
}

type groupLine struct {
	name string
	line string
}

// readGroupFile keeps /etc/group rows where (a) the group name is in the
// allowlist or (b) its GID is referenced by a kept primary-group user.
// The full line is preserved so members + group password hash survive
// restore.
func readGroupFile(path string, allowlist map[string]struct{}, primaryGIDs map[int]struct{}) ([]groupLine, error) {
	f, err := os.Open(path) //nolint:gosec
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []groupLine
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, ":")
		if len(parts) < 3 {
			continue
		}
		name := parts[0]
		gid, _ := strconv.Atoi(parts[2])
		_, allow := allowlist[name]
		_, primary := primaryGIDs[gid]
		if allow || primary || gid >= 1000 {
			out = append(out, groupLine{name: name, line: line})
		}
	}
	return out, scanner.Err()
}

// readGroupShadowFile filters /etc/gshadow by group name in allowlist
// (the file's first field is the group name).
func readGroupShadowFile(path string, allowlist map[string]struct{}) ([]string, error) {
	f, err := os.Open(path) //nolint:gosec
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		idx := strings.IndexByte(line, ':')
		if idx <= 0 {
			continue
		}
		if _, ok := allowlist[line[:idx]]; ok {
			out = append(out, line)
		}
	}
	return out, scanner.Err()
}

func init() {
	Default.Register("system.backup", systemBackupHandler)
	Default.Register("system.backup_status", systemBackupStatusHandler)
	Default.Register("system.backup_cancel", systemBackupCancelHandler)
	Default.Register("system.restore", systemRestoreHandler)
	Default.Register("system.restore_list_manifests", systemRestoreListManifestsHandler)
}
