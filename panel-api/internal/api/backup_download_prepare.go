// Per-account backup download prep (GH #1408, lxsdevcode).
//
// A per-account download runs a restic materialize (minutes) before the first
// byte streams, so the Download button looked dead the whole time. This adds a
// background prepare-job — mirroring the full-server package flow:
//
//	POST .../download/prepare        → 202, detached materialize, writes a marker
//	GET  .../download/prepare-status → poll { status: preparing|ready|failed }
//	GET  .../download                → streamBackupArtifact reuses the warmed dir
//
// streamBackupArtifact consumes the ready marker itself (consumePreparedDir), so
// the download skips the materialize instead of re-running it. Both the admin
// (/admin/backups/:job_id/…) and tenant (/me/backups/:id/…) surfaces get it.
package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/hostreserve"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/textcut"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/backupwrapperhelpers"
	ginctx "git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

// downloadPrepMarkerDir is a package var (defaults to the panel-writable upload
// staging dir) only so tests can redirect the marker to a tempdir — production
// always uses restoreUploadDir.
var downloadPrepMarkerDir = restoreUploadDir

// panelProcessStart marks this panel process. A prepare recorded before it was
// made by an earlier process, so it is never reused (an update restarts the
// panel, and the download re-materializes under the current checks).
var panelProcessStart = time.Now()

// downloadsRoot is where the agent materializes a job's download, one folder
// per job id. A package var only so tests can redirect it.
var downloadsRoot = "/var/lib/jabali-backups/downloads"

func downloadPrepMarkerPath(jobID string) string {
	return filepath.Join(downloadPrepMarkerDir, "dlprep-"+jobID+".json")
}

type downloadPrepOutcome struct {
	Status string `json:"status"` // preparing | ready | failed
	TS     int64  `json:"ts"`
	Path   string `json:"path,omitempty"`
	Error  string `json:"error,omitempty"`
}

func writeDownloadPrepOutcome(path string, o downloadPrepOutcome) {
	o.TS = time.Now().Unix()
	if len(o.Error) > 600 {
		o.Error = textcut.Bytes(o.Error, 600) + "…"
	}
	b, _ := json.Marshal(o)
	writeOutcomeFile(path, b) // atomic swap, shared with #1323/#1408
}

// consumePreparedDir returns the materialized dir a prepare-job warmed for this
// job (or "" if none / not ready / gone), and removes the marker so a later
// download re-materializes fresh rather than trusting a stale path. Called by
// streamBackupArtifact.
func consumePreparedDir(jobID string) string {
	marker := downloadPrepMarkerPath(jobID)
	b, err := os.ReadFile(marker)
	if err != nil {
		return ""
	}
	var o downloadPrepOutcome
	if json.Unmarshal(b, &o) != nil || o.Status != "ready" || o.Path == "" {
		return ""
	}
	if o.TS < panelProcessStart.Unix() || filepath.Clean(o.Path) != filepath.Join(downloadsRoot, jobID) {
		_ = os.Remove(marker)
		return ""
	}
	fi, serr := os.Stat(o.Path)
	if serr != nil || !fi.IsDir() {
		_ = os.Remove(marker) // dir already reaped — drop the stale marker
		return ""
	}
	_ = os.Remove(marker)
	return o.Path
}

// downloadJobPreparable reports whether a job can be downloaded/prepared (same
// gate as streamBackupArtifact: a real snapshot from a succeeded/partial run).
func downloadJobPreparable(job *models.BackupJob) (int, string) {
	if job.Status != models.BackupJobStatusSucceeded && job.Status != models.BackupJobStatusPartial {
		return http.StatusNotFound, "no_completed_snapshot"
	}
	if job.SnapshotID == "" {
		return http.StatusUnprocessableEntity, "no_snapshot_id"
	}
	if job.DeletePending() {
		return http.StatusConflict, errBackupDeleting
	}
	return 0, ""
}

// A prepare restores a whole backup to disk, so they are few: one per account
// and two on the host at a time, and never two of the same job. In memory, so
// a panel restart starts clean (the agent's own restore ends with its call).
var (
	prepareAccounts = hostreserve.NewKeyedSemaphore(1, 2)
	prepareJobs     = hostreserve.NewKeyedSemaphore(1, 0)
)

// acquirePrepare takes the job's slot and the account's. ok=false means a
// prepare is already running; release frees both.
func acquirePrepare(accountKey, jobID string) (release func(), ok bool) {
	relJob, ok := prepareJobs.TryAcquire(jobID)
	if !ok {
		return nil, false
	}
	relAcct, ok := prepareAccounts.TryAcquire(accountKey)
	if !ok {
		relJob()
		return nil, false
	}
	return func() { relAcct(); relJob() }, true
}

// acquirePrepareOnDest is acquirePrepare plus the destination mark (GH #2998):
// the materialize opens the job's repository, so it waits out a delete there.
// It answers 409 itself and returns ok=false; the returned release frees both.
func acquirePrepareOnDest(c *gin.Context, job *models.BackupJob, accountKey string) (func(), bool) {
	relDest, ok := beginRestic(c, job.DestinationID)
	if !ok {
		return nil, false
	}
	rel, ok := acquirePrepare(accountKey, job.ID)
	if !ok {
		relDest()
		c.JSON(http.StatusConflict, gin.H{"error": "prepare_running"})
		return nil, false
	}
	return func() { rel(); relDest() }, true
}

// startDownloadPrepare kicks the detached materialize + records the outcome in
// the job's marker. The caller holds the slots from acquirePrepare; release
// frees them when the materialize ends.
func startDownloadPrepare(ag agent.AgentInterface, dests repository.BackupDestinationRepository, ssoKey *ssokey.Key, job *models.BackupJob, release func()) {
	marker := downloadPrepMarkerPath(job.ID)
	writeDownloadPrepOutcome(marker, downloadPrepOutcome{Status: "preparing"})
	jobID, snapID := job.ID, job.SnapshotID
	go func() {
		defer release()
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
		defer cancel()
		dest, destParams := materializeDest(ctx, dests, job)
		_ = backupwrapperhelpers.WithOptionalDestPassword(ctx, dest, ag, ssoKey, func(passwordFile string) error {
			params := map[string]any{"job_id": jobID, "snapshot_id": snapID}
			for k, v := range destParams {
				params[k] = v
			}
			if passwordFile != "" {
				params["password_file"] = passwordFile
			}
			raw, err := ag.Call(ctx, "backup.materialize", params)
			if err != nil {
				writeDownloadPrepOutcome(marker, downloadPrepOutcome{Status: "failed", Error: firstLineString(err.Error())})
				return nil
			}
			var mat struct {
				Path string `json:"path"`
			}
			if json.Unmarshal(raw, &mat) != nil || mat.Path == "" {
				writeDownloadPrepOutcome(marker, downloadPrepOutcome{Status: "failed", Error: "agent reply parse"})
				return nil
			}
			writeDownloadPrepOutcome(marker, downloadPrepOutcome{Status: "ready", Path: mat.Path})
			return nil
		})
	}()
}

func serveDownloadPrepStatus(c *gin.Context, jobID string, tenant bool) {
	b, err := os.ReadFile(downloadPrepMarkerPath(jobID))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"status": "not_found"})
		return
	}
	if tenant {
		var o downloadPrepOutcome
		if json.Unmarshal(b, &o) == nil {
			o.Error = tenantBackupError(o.Error)
			b, _ = json.Marshal(o)
		}
	}
	c.Data(http.StatusOK, "application/json", b)
}

// --- admin surface ---

func (h *backupHandler) downloadPrepare(c *gin.Context) {
	if h.cfg.Agent == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "agent_unavailable"})
		return
	}
	job, err := h.cfg.Jobs.Get(c.Request.Context(), c.Param("job_id"))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
		return
	}
	if code, msg := downloadJobPreparable(job); code != 0 {
		c.JSON(code, gin.H{"error": msg})
		return
	}
	// No per-account limit for an admin: the job id is the account key.
	release, ok := acquirePrepareOnDest(c, job, job.ID)
	if !ok {
		return
	}
	startDownloadPrepare(h.cfg.Agent, h.cfg.Destinations, h.cfg.SSOKey, job, release)
	c.JSON(http.StatusAccepted, gin.H{"status": "preparing", "job_id": job.ID})
}

func (h *backupHandler) downloadPrepareStatus(c *gin.Context) {
	serveDownloadPrepStatus(c, c.Param("job_id"), false)
}

// --- tenant surface (owner-scoped) ---

func (h *meBackupHandler) downloadPrepare(c *gin.Context) {
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthenticated"})
		return
	}
	if h.cfg.Agent == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "agent_unavailable"})
		return
	}
	job, err := h.cfg.Jobs.Get(c.Request.Context(), c.Param("id"))
	if err != nil || job.UserID != claims.UserID { // cross-user → 404
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
		return
	}
	if code, msg := downloadJobPreparable(job); code != 0 {
		c.JSON(code, gin.H{"error": msg})
		return
	}
	release, ok := acquirePrepareOnDest(c, job, claims.UserID)
	if !ok {
		return
	}
	startDownloadPrepare(h.cfg.Agent, h.cfg.Destinations, h.cfg.SSOKey, job, release)
	c.JSON(http.StatusAccepted, gin.H{"status": "preparing", "job_id": job.ID})
}

func (h *meBackupHandler) downloadPrepareStatus(c *gin.Context) {
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthenticated"})
		return
	}
	job, err := h.cfg.Jobs.Get(c.Request.Context(), c.Param("id"))
	if err != nil || job.UserID != claims.UserID {
		c.JSON(http.StatusNotFound, gin.H{"status": "not_found"})
		return
	}
	serveDownloadPrepStatus(c, job.ID, true)
}
