// Tenant self-service Restore-from-Upload (GH #1408, lxsdevcode). A tenant
// uploads a backup archive of THEIR OWN account and restores it — the mirror of
// the admin /admin/backups/restore-upload flow, but:
//
//   - owner-scoped: the target is ALWAYS the caller (never a chosen username);
//   - the uploaded tar is UNTRUSTED (a lower-privilege actor), so the apply
//     passes the caller's OWNED database names + mail domains as allowlists and
//     the agent skips anything else (mode="tenant"); components are limited to
//     files/db/mail (docker/dns are cut — they write manifest-keyed global state);
//   - FAIL-CLOSED against an old agent: the apply first checks the agent reports
//     `allowlist_supported` (via inspect, no extraction) and refuses to run
//     otherwise, so a pre-feature agent can never apply an unrestricted restore;
//   - no panel-row metadata rebuild (that path recreates domains/db rows from the
//     untrusted bundle — a hijack vector; the caller's own rows already exist).
package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/backupmetadata"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dbops"
	ginctx "git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func restoreUploadTenantTag(userID string) string {
	sum := sha256.Sum256([]byte("jabali-restore-upload-tenant:" + userID))
	return hex.EncodeToString(sum[:])[:16]
}

func restoreUploadTenantPath(userID, uploadID string) string {
	sum := sha256.Sum256([]byte("jabali-restore-upload-tenant-path:" + userID + ":" + uploadID))
	return filepath.Join(restoreUploadDir, "rupt-"+restoreUploadTenantTag(userID)+"-"+hex.EncodeToString(sum[:])+".tar.zst")
}

func restoreUploadTenantOutcomePath(userID, uploadID string) string {
	sum := sha256.Sum256([]byte("jabali-restore-upload-tenant-outcome:" + userID + ":" + uploadID))
	return filepath.Join(restoreUploadDir, "ruot-"+restoreUploadTenantTag(userID)+"-"+hex.EncodeToString(sum[:])+".json")
}

// tenantStagedCap is the most one tenant may keep staged at once: the disk
// quota of their package (0 = none set), never more than one archive may hold.
func tenantStagedCap(pkg *models.HostingPackage) int64 {
	if pkg != nil && pkg.DiskQuotaMB > 0 {
		if q := int64(pkg.DiskQuotaMB) << 20; q < maxRestoreUploadBytes {
			return q
		}
	}
	return maxRestoreUploadBytes
}

// tenantStagedOthers sums the tenant's staged archives other than except.
func tenantStagedOthers(userID, except string) int64 {
	var sum int64
	matches, _ := filepath.Glob(filepath.Join(restoreUploadDir, "rupt-"+restoreUploadTenantTag(userID)+"-*.tar.zst"))
	for _, m := range matches {
		if m == except {
			continue
		}
		if fi, err := os.Lstat(m); err == nil && fi.Mode().IsRegular() {
			sum += fi.Size()
		}
	}
	return sum
}

func evictStaleTenantRestoreUploads(userID string) {
	tag := restoreUploadTenantTag(userID)
	cutoff := time.Now().Add(-restoreUploadTTL)
	for _, pat := range []string{"rupt-" + tag + "-*.tar.zst", "ruot-" + tag + "-*.json"} {
		matches, _ := filepath.Glob(filepath.Join(restoreUploadDir, pat))
		for _, m := range matches {
			if fi, err := os.Stat(m); err == nil && fi.ModTime().Before(cutoff) {
				_ = os.Remove(m)
			}
		}
	}
}

func (cfg MeBackupsHandlerConfig) allUserDomainNames(ctx context.Context, userID string) []string {
	out := []string{} // NEVER nil — an empty (present) list means "enforce, owns none"
	if cfg.Domains == nil {
		return out
	}
	doms, _, err := cfg.Domains.ListByUserID(ctx, userID, repository.ListOptions{Limit: 10000})
	if err != nil {
		return out
	}
	for _, d := range doms {
		out = append(out, d.Name)
	}
	return out
}

func (h *meBackupHandler) restoreUploadUserID(c *gin.Context) (string, bool) {
	claims := ginctx.Claims(c)
	if claims == nil || claims.UserID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return "", false
	}
	return claims.UserID, true
}

// restoreUploadChunk: POST /me/backups/restore-upload?upload_id=&offset=[&final=1].
// Owner-scoped mirror of the admin chunk reassembly; body-limit exempt.
func (h *meBackupHandler) restoreUploadChunk(c *gin.Context) {
	userID, ok := h.restoreUploadUserID(c)
	if !ok {
		return
	}
	_, pkg, ok := h.meBackupsGate(c)
	if !ok {
		return
	}
	uploadID := c.Query("upload_id")
	if !uploadIDRE.MatchString(uploadID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_upload_id"})
		return
	}
	offset, err := strconv.ParseInt(c.Query("offset"), 10, 64)
	if err != nil || offset < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_offset"})
		return
	}
	if err := os.MkdirAll(restoreUploadDir, 0o750); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "staging_unavailable"})
		return
	}
	evictStaleTenantRestoreUploads(userID)

	path := restoreUploadTenantPath(userID, uploadID)
	if offset == 0 {
		if _, statErr := os.Stat(path); statErr != nil {
			matches, _ := filepath.Glob(filepath.Join(restoreUploadDir, "rupt-"+restoreUploadTenantTag(userID)+"-*.tar.zst"))
			if len(matches) >= maxInFlightRestoreTar {
				c.JSON(http.StatusTooManyRequests, gin.H{"error": "too_many_uploads", "detail": "finish or wait for an in-flight restore upload"})
				return
			}
		}
	}
	// The tenant's staged archives together stay inside their disk quota.
	limit := tenantStagedCap(pkg) - tenantStagedOthers(userID, path)
	if offset >= limit {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "archive_too_large"})
		return
	}

	written, status, errBody := appendRestoreChunk(path, offset, limit, c.Request.ContentLength, c.Request.Body)
	if status != 0 {
		c.JSON(status, errBody)
		return
	}
	if c.Query("final") == "1" {
		c.JSON(http.StatusOK, gin.H{"upload_id": uploadID, "size": offset + written})
		return
	}
	c.JSON(http.StatusOK, gin.H{"upload_id": uploadID, "written": written, "offset": offset + written})
}

// restoreUploadInspect returns the backup's user + restorable components (the UI
// filters to files/db/mail on the tenant side).
func (h *meBackupHandler) restoreUploadInspect(c *gin.Context) {
	userID, ok := h.restoreUploadUserID(c)
	if !ok {
		return
	}
	if _, _, ok := h.meBackupsGate(c); !ok {
		return
	}
	var req restoreUploadInspectRequest
	if err := c.ShouldBindJSON(&req); err != nil || !uploadIDRE.MatchString(req.UploadID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	path := restoreUploadTenantPath(userID, req.UploadID)
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		c.JSON(http.StatusNotFound, gin.H{"error": "upload_not_found"})
		return
	}
	if h.cfg.Agent == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "agent_unavailable"})
		return
	}
	extendWriteDeadline(c, inspectWriteBudget)
	raw, err := h.cfg.Agent.Call(c.Request.Context(), "backup.inspect_uploaded_tar", map[string]string{"tar_path": path})
	if err != nil {
		respondAgentError(c, err)
		return
	}
	c.Data(http.StatusOK, "application/json", raw)
}

type tenantRestoreUploadApplyRequest struct {
	UploadID   string   `json:"upload_id"`
	Components []string `json:"components,omitempty"`
	// Overwrite replaces the account's files and databases with the
	// backup's; off (the default), the restore adds only what is missing
	// (GH #1993).
	Overwrite bool `json:"overwrite,omitempty"`
}

// restoreUploadApply restores the uploaded archive into the CALLER's own account.
// Detached (minutes-long) + 202 + status poll, like the admin path. Fails closed
// on an agent that doesn't advertise allowlist support (checked before applying).
func (h *meBackupHandler) restoreUploadApply(c *gin.Context) {
	userID, ok := h.restoreUploadUserID(c)
	if !ok {
		return
	}
	if _, _, ok := h.meBackupsGate(c); !ok {
		return
	}
	ctx := c.Request.Context()
	u, uerr := h.cfg.Users.FindByID(ctx, userID)
	if uerr != nil || u == nil || u.Username == nil || *u.Username == "" {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "user_lookup_failed"})
		return
	}
	username := *u.Username

	var req tenantRestoreUploadApplyRequest
	if err := c.ShouldBindJSON(&req); err != nil || !uploadIDRE.MatchString(req.UploadID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	path := restoreUploadTenantPath(userID, req.UploadID)
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		c.JSON(http.StatusNotFound, gin.H{"error": "upload_not_found"})
		return
	}
	if h.cfg.Agent == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "agent_unavailable"})
		return
	}

	// FAIL-CLOSED capability gate: confirm the agent enforces the ownership
	// allowlists BEFORE we let it touch the live system. inspect reads only the
	// manifest and metadata (no extraction), so an old agent is refused with
	// zero live change.
	extendWriteDeadline(c, inspectWriteBudget)
	iraw, ierr := h.cfg.Agent.Call(ctx, "backup.inspect_uploaded_tar", map[string]string{"tar_path": path})
	if ierr != nil {
		respondAgentError(c, ierr)
		return
	}
	var insp struct {
		AllowlistSupported bool `json:"allowlist_supported"`
	}
	if json.Unmarshal(iraw, &insp) != nil || !insp.AllowlistSupported {
		c.JSON(http.StatusConflict, gin.H{
			"error":  "agent_update_required",
			"detail": "the server agent must be updated before self-service restore can run safely",
		})
		return
	}
	if keepExistingRefused(c, h.cfg.Agent, req.Overwrite) {
		return
	}

	// Owned resources → allowlists (ALWAYS non-nil; an empty present list means
	// "enforce, owns none" — the agent skips every db/mail stage). The DB
	// allowlist reuses the shared backup content selection (JAB-324): a lookup
	// failure leaves the allowlist empty (fail-closed — the restore rejects the
	// DB components) and is logged, never silently swallowed.
	sel, warns := backupmetadata.SelectAll(ctx, h.cfg.metadataDeps(), userID, false)
	backupmetadata.LogWarnings(h.cfg.Log, warns)
	allowedDBs := append([]string{}, sel.MariaDB...)
	allowedDBs = append(allowedDBs, sel.Postgres...)
	allowedDomains := h.cfg.allUserDomainNames(ctx, userID)
	components := intersectRestoreComponents(req.Components, []string{"home", "db", "mail"})

	// One restore into an account at a time, a snapshot restore included.
	done, ok := claimUploadRestore(c, h.cfg.Jobs, h.cfg.logErr, userID, "a restore into your account is already queued or running")
	if !ok {
		return
	}
	c.Set("audit_target", username)
	c.Set("audit_target_type", "user")
	evictStaleTenantRestoreUploads(userID)

	outcomePath := restoreUploadTenantOutcomePath(userID, req.UploadID)
	writeRestoreUploadOutcome(outcomePath, "restoring", nil, nil, "")
	args := tenantUploadRestoreArgs{
		path:           path,
		outcomePath:    outcomePath,
		userID:         userID,
		username:       username,
		components:     components,
		allowedDBs:     allowedDBs,
		allowedDomains: allowedDomains,
		overwrite:      req.Overwrite,
	}
	go func() {
		defer done()
		h.runTenantUploadRestore(args)
	}()
	c.JSON(http.StatusAccepted, gin.H{"status": "restoring", "upload_id": req.UploadID})
}

type tenantUploadRestoreArgs struct {
	path           string
	outcomePath    string
	userID         string
	username       string
	components     []string
	allowedDBs     []string
	allowedDomains []string
	overwrite      bool
}

func (h *meBackupHandler) runTenantUploadRestore(a tenantUploadRestoreArgs) {
	ctx, cancel := context.WithTimeout(context.Background(), restoreJobTimeout)
	defer cancel()

	// Guarantee non-nil so the wire carries [] (enforce) not null (unrestricted);
	// the agent's mode=tenant guard also rejects a nil list as belt-and-suspenders.
	if a.allowedDBs == nil {
		a.allowedDBs = []string{}
	}
	if a.allowedDomains == nil {
		a.allowedDomains = []string{}
	}
	// GH #1993: the status poll shows what the restore is doing.
	report, done := progressReporter(a.outcomePath)
	defer done()
	jobID := ids.NewULID()
	var (
		raw json.RawMessage
		err error
	)
	withAgentRestoreProgress(ctx, h.cfg.Agent, jobID, restoreProgress{Step: 1, Steps: 1, Label: restoreStepOwnLabel}, report, func() {
		raw, err = h.cfg.Agent.Call(ctx, "backup.restore_from_tar", map[string]any{
			"job_id":               jobID,
			"tar_path":             a.path,
			"target_username":      a.username,
			"components":           a.components,
			"mode":                 "tenant",
			"allowed_db_names":     a.allowedDBs,
			"allowed_mail_domains": a.allowedDomains,
			"keep_existing":        !a.overwrite,
		})
	})
	if err != nil {
		writeRestoreUploadOutcome(a.outcomePath, "failed", nil, nil, restoreFailureDetail(err))
		_ = os.Remove(a.path)
		return
	}
	var result struct {
		Applied               []string `json:"applied"`
		Warnings              []string `json:"warnings"`
		DBAllowlistEnforced   bool     `json:"db_allowlist_enforced"`
		MailAllowlistEnforced bool     `json:"mail_allowlist_enforced"`
		RestoredPostgresDBs   []string `json:"restored_postgres_databases"`
	}
	_ = json.Unmarshal(raw, &result)
	// Belt-and-suspenders: the pre-apply inspect gate should have caught an old
	// agent, but if the applied restore didn't report enforcement, treat it as a
	// failure rather than trust an unrestricted run.
	if !result.DBAllowlistEnforced || !result.MailAllowlistEnforced {
		writeRestoreUploadOutcome(a.outcomePath, "failed", result.Applied, result.Warnings,
			"restore did not confirm ownership enforcement — aborted")
		_ = os.Remove(a.path)
		return
	}

	// v1 deliberately does NOT rebuild panel metadata rows from the untrusted
	// bundle (that path recreates domains/db rows from manifest data = a hijack
	// vector). The caller's own rows already exist; the data restore is what a
	// self-service restore needs.
	//
	// GH #1993: the restored PostgreSQL databases' users get their access
	// again, and the first takes over the restored objects.
	if h.cfg.Agent != nil {
		pgErrs, pgNotes := dbops.RegrantRestoredPostgres(ctx, h.cfg.Agent, h.cfg.Databases, h.cfg.DatabaseGrants, h.cfg.DatabaseUsers, a.userID, result.RestoredPostgresDBs)
		result.Warnings = append(append(result.Warnings, pgErrs...), pgNotes...)
	}
	_ = os.Remove(a.path)
	writeRestoreUploadOutcome(a.outcomePath, "done", result.Applied, result.Warnings, "")
}

func (h *meBackupHandler) restoreUploadStatus(c *gin.Context) {
	userID, ok := h.restoreUploadUserID(c)
	if !ok {
		return
	}
	uploadID := c.Query("upload_id")
	if !uploadIDRE.MatchString(uploadID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_upload_id"})
		return
	}
	path := restoreUploadTenantOutcomePath(userID, uploadID)
	o, err := readRestoreUploadOutcome(path)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
		return
	}
	if o.Status == "restoring" {
		o.Progress = uploadRestoreProgressFor(path)
	}
	c.JSON(http.StatusOK, o)
}

// intersectRestoreComponents restricts a requested component set to the allowed
// set; an empty request ("all") becomes the allowed set (never empty → can't
// fall through to an unrestricted apply).
func intersectRestoreComponents(requested, allowed []string) []string {
	if len(requested) == 0 {
		return allowed
	}
	allow := make(map[string]bool, len(allowed))
	for _, a := range allowed {
		allow[a] = true
	}
	out := make([]string, 0, len(requested))
	for _, r := range requested {
		if allow[r] {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return []string{"__none__"} // matches no stage — apply nothing
	}
	return out
}
