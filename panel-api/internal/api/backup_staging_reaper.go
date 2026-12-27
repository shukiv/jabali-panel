package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// How long a prepared download waits to be fetched before it is removed, and
// how often the reaper looks.
const (
	downloadPrepareTTL = 6 * time.Hour
	stagingReapEvery   = 30 * time.Minute
)

// reapRestoreUploads removes the tenant restore archives and their outcome
// markers in dir that were last written before now-ttl, whoever staged them.
// Only plain files with the staging names are touched. It returns how many it
// removed.
func reapRestoreUploads(dir string, ttl time.Duration, now time.Time) int {
	removed := 0
	cutoff := now.Add(-ttl)
	for _, pat := range []string{"rupt-*.tar.zst", "ruot-*.json"} {
		matches, _ := filepath.Glob(filepath.Join(dir, pat))
		for _, m := range matches {
			fi, err := os.Lstat(m)
			if err != nil || !fi.Mode().IsRegular() || !fi.ModTime().Before(cutoff) {
				continue
			}
			if os.Remove(m) == nil {
				removed++
			}
		}
	}
	return removed
}

// materializeListReply is the agent's backup.materialize_list reply. The agent
// test panel-agent backup_materialize_list_test.go decodes the same fixture.
type materializeListReply struct {
	Trees []struct {
		JobID    string `json:"job_id"`
		Modified int64  `json:"modified"` // unix seconds the folder last changed
	} `json:"trees"`
}

// reapPreparedDownloads removes the prepared downloads that were not fetched
// within ttl, and those whose backup no longer exists, and marks their prepare
// marker expired so the page offers to prepare again. The agent lists and
// removes (the panel cannot write there). A job being prepared is skipped. It
// returns how many it removed.
func reapPreparedDownloads(ctx context.Context, ag agent.AgentInterface, jobs repository.BackupJobRepository, ttl time.Duration, now time.Time, log *slog.Logger) int {
	raw, err := ag.Call(ctx, "backup.materialize_list", map[string]string{})
	if err != nil {
		log.Warn("prepared downloads: list failed", "err", err)
		return 0
	}
	var list materializeListReply
	if json.Unmarshal(raw, &list) != nil {
		log.Warn("prepared downloads: unreadable list")
		return 0
	}
	removed := 0
	for _, t := range list.Trees {
		// Holding the job's slot keeps a prepare from starting on the tree
		// being removed, and shows one that has already started.
		release, ok := prepareJobs.TryAcquire(t.JobID)
		if !ok {
			continue
		}
		if reapPreparedTree(ctx, ag, jobs, t.JobID, time.Unix(t.Modified, 0), ttl, now, log) {
			removed++
		}
		release()
	}
	return removed
}

func reapPreparedTree(ctx context.Context, ag agent.AgentInterface, jobs repository.BackupJobRepository, jobID string, modified time.Time, ttl time.Duration, now time.Time, log *slog.Logger) bool {
	if now.Sub(modified) <= ttl {
		// Fresh: only a backup that is gone for certain frees it early. A
		// database error must not remove anything.
		if _, err := jobs.Get(ctx, jobID); !errors.Is(err, repository.ErrNotFound) {
			return false
		}
	}
	if _, err := ag.Call(ctx, "backup.materialize_cleanup", map[string]string{"job_id": jobID}); err != nil {
		log.Warn("prepared downloads: remove failed", "job_id", jobID, "err", err)
		return false
	}
	// The slot is held, so no prepare is writing this marker.
	marker := downloadPrepMarkerPath(jobID)
	if _, err := os.Stat(marker); err == nil {
		writeDownloadPrepOutcome(marker, downloadPrepOutcome{Status: "expired"})
	}
	return true
}

// StartBackupStagingReaper runs until ctx ends. Every stagingReapEvery it
// removes stale tenant restore uploads and unfetched prepared downloads.
func StartBackupStagingReaper(ctx context.Context, ag agent.AgentInterface, jobs repository.BackupJobRepository, log *slog.Logger) {
	pass := func() {
		if n := reapRestoreUploads(restoreUploadDir, restoreUploadTTL, time.Now()); n > 0 {
			log.Info("removed stale restore uploads", "count", n)
		}
		if ag != nil && jobs != nil {
			cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			defer cancel()
			if n := reapPreparedDownloads(cctx, ag, jobs, downloadPrepareTTL, time.Now(), log); n > 0 {
				log.Info("removed expired prepared downloads", "count", n)
			}
		}
	}
	pass()
	t := time.NewTicker(stagingReapEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pass()
		}
	}
}
