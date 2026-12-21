package api

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"github.com/gin-gonic/gin"
)

type repairPreviewFile struct {
	Path  string `json:"path"`
	Issue string `json:"issue"`
}
type repairPreviewSkipped struct {
	Path   string `json:"path"`
	Issue  string `json:"issue"`
	Reason string `json:"reason"`
}
type repairPreview struct {
	IntegrityRunID     string                 `json:"integrity_run_id"`
	CheckedAt          *time.Time             `json:"checked_at"`
	Version            string                 `json:"version"`
	Locale             string                 `json:"locale"`
	CoreLocaleFallback bool                   `json:"core_locale_fallback"`
	Files              []repairPreviewFile    `json:"files"`
	Skipped            []repairPreviewSkipped `json:"skipped"`
	Truncated          bool                   `json:"truncated"`
	CanRepair          bool                   `json:"can_repair"`
}
type repairResult struct {
	Files  []agentwire.WPRepairFileResult `json:"files"`
	Counts repairCounts                   `json:"counts"`
}
type repairCounts struct {
	Replaced  int `json:"replaced"`
	Created   int `json:"created"`
	AlreadyOK int `json:"already_ok"`
	Refused   int `json:"refused"`
}
type repairView struct {
	ID             string        `json:"id"`
	IntegrityRunID string        `json:"integrity_run_id"`
	State          string        `json:"state"`
	Error          string        `json:"error,omitempty"`
	StartedAt      *time.Time    `json:"started_at,omitempty"`
	FinishedAt     *time.Time    `json:"finished_at,omitempty"`
	FileCount      int           `json:"file_count"`
	Result         *repairResult `json:"result,omitempty"`
}
type repairBody struct {
	IntegrityRunID string `json:"integrity_run_id"`
}

var wpRepairBusy sync.Map

func (h *wordPressHandler) latestRepairableCheck(ctx context.Context, installID string) (*models.WPIntegrityRun, *WPIntegrityResult, error) {
	run, err := h.cfg.WPIntegrityRuns.LatestForInstall(ctx, installID)
	if err != nil {
		return nil, nil, err
	}
	if run.State != models.WPIntegrityStateDone || run.Result == nil {
		return nil, nil, repository.ErrNotFound
	}
	var result WPIntegrityResult
	if err := json.Unmarshal([]byte(*run.Result), &result); err != nil {
		return nil, nil, fmt.Errorf("decode integrity report: %w", err)
	}
	return run, &result, nil
}

func repairAllowedPath(p string, fallback bool) bool {
	if p == "" || strings.IndexByte(p, 0) >= 0 || path.IsAbs(p) || path.Clean(p) != p {
		return false
	}
	parts := strings.Split(p, "/")
	for _, part := range parts {
		if part == "" || part == ".." || strings.HasPrefix(part, ".") {
			return false
		}
	}
	if fallback && p == "wp-includes/version.php" {
		return false
	}
	if p == "wp-config.php" || strings.HasPrefix(p, "wp-content/") {
		return false
	}
	if parts[0] == "wp-admin" || parts[0] == "wp-includes" {
		return true
	}
	if len(parts) != 1 {
		return false
	}
	if !(strings.HasSuffix(p, ".php") || strings.HasSuffix(p, ".txt") || strings.HasSuffix(p, ".html")) {
		return false
	}
	return p != "wp-config.php"
}

func makeRepairPreview(run *models.WPIntegrityRun, result *WPIntegrityResult, caller authz.Caller) repairPreview {
	v := repairPreview{IntegrityRunID: run.ID, CheckedAt: run.FinishedAt, Version: result.Version, Locale: result.Locale, CoreLocaleFallback: result.CoreLocaleFallback, Truncated: result.Truncated, CanRepair: authz.CanRepairSiteFiles(caller), Files: []repairPreviewFile{}, Skipped: []repairPreviewSkipped{}}
	for _, f := range result.Core {
		if f.Issue != agentwire.WPIssueModified && f.Issue != agentwire.WPIssueMissing && f.Issue != agentwire.WPIssueUnexpected && f.Issue != agentwire.WPIssueNotRegular && f.Issue != agentwire.WPIssueTooLarge {
			continue
		}
		if (f.Issue == agentwire.WPIssueModified || f.Issue == agentwire.WPIssueMissing) && repairAllowedPath(f.Path, result.CoreLocaleFallback) {
			v.Files = append(v.Files, repairPreviewFile{Path: f.Path, Issue: f.Issue})
			continue
		}
		reason := "not_core"
		if f.Issue == agentwire.WPIssueUnexpected || f.Issue == agentwire.WPIssueNotRegular || f.Issue == agentwire.WPIssueTooLarge {
			reason = f.Issue
		}
		v.Skipped = append(v.Skipped, repairPreviewSkipped{Path: f.Path, Issue: f.Issue, Reason: reason})
	}
	sort.Slice(v.Files, func(i, j int) bool { return v.Files[i].Path < v.Files[j].Path })
	sort.Slice(v.Skipped, func(i, j int) bool { return v.Skipped[i].Path < v.Skipped[j].Path })
	return v
}

// RepairableCoreFindings splits check findings using the same panel allowlist
// used by the preview and repair endpoints.
func RepairableCoreFindings(result *WPIntegrityResult) (files, skipped []agentwire.WPIntegrityFinding) {
	preview := makeRepairPreview(&models.WPIntegrityRun{}, result, authz.Caller{})
	for _, file := range preview.Files {
		files = append(files, agentwire.WPIntegrityFinding{Path: file.Path, Issue: file.Issue})
	}
	for _, file := range preview.Skipped {
		skipped = append(skipped, agentwire.WPIntegrityFinding{Path: file.Path, Issue: file.Issue})
	}
	return files, skipped
}

func (h *wordPressHandler) previewIntegrityRepair(c *gin.Context) {
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	inst := h.loadOwnedWordPress(c, claims, "integrity_check_only_for_wordpress")
	if inst == nil {
		return
	}
	if h.cfg.WPIntegrityRuns == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "integrity_check_unavailable"})
		return
	}
	run, res, err := h.latestRepairableCheck(c.Request.Context(), inst.ID)
	if errors.Is(err, repository.ErrNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "no_integrity_check"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal_error"})
		return
	}
	c.JSON(http.StatusOK, makeRepairPreview(run, res, authz.FromClaims(claims)))
}

func repairViewOf(run *models.WPRepairRun) repairView {
	v := repairView{ID: run.ID, IntegrityRunID: run.IntegrityRunID, State: run.State, Error: run.ErrorText, StartedAt: run.StartedAt, FinishedAt: run.FinishedAt, FileCount: run.FileCount}
	if run.Result != nil {
		var r repairResult
		if json.Unmarshal([]byte(*run.Result), &r) == nil {
			v.Result = &r
		}
	}
	return v
}

func (h *wordPressHandler) getIntegrityRepair(c *gin.Context) {
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	inst := h.loadOwnedWordPress(c, claims, "integrity_check_only_for_wordpress")
	if inst == nil {
		return
	}
	if h.cfg.WPRepairRuns == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "integrity_repair_unavailable"})
		return
	}
	run, err := h.cfg.WPRepairRuns.LatestForInstall(c.Request.Context(), inst.ID)
	if errors.Is(err, repository.ErrNotFound) {
		c.JSON(http.StatusOK, gin.H{"repair": nil})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal_error"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"repair": repairViewOf(run)})
}

type coreReleaseSource interface {
	CoreFiles(context.Context, string, string, map[string]string) (map[string][]byte, map[string]string, error)
}

func (h *wordPressHandler) startIntegrityRepair(c *gin.Context) {
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	inst := h.loadOwnedWordPress(c, claims, "integrity_check_only_for_wordpress")
	if inst == nil {
		return
	}
	if !authz.CanRepairSiteFiles(authz.FromClaims(claims)) {
		c.JSON(http.StatusForbidden, gin.H{"error": "repair_admin_only"})
		return
	}
	var body repairBody
	if err := c.ShouldBindJSON(&body); err != nil || body.IntegrityRunID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	if h.cfg.Agent == nil || h.cfg.WPIntegrityRuns == nil || h.cfg.WPRepairRuns == nil || h.cfg.WPChecksums == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "integrity_repair_unavailable"})
		return
	}
	if _, ok := h.cfg.WPChecksums.(coreReleaseSource); !ok {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "integrity_repair_unavailable"})
		return
	}
	installPath, osUser, missing := wpInstallTarget(c.Request.Context(), h.cfg, inst)
	if missing != "" {
		c.JSON(http.StatusNotFound, gin.H{"error": missing})
		return
	}
	check, result, err := h.latestRepairableCheck(c.Request.Context(), inst.ID)
	if errors.Is(err, repository.ErrNotFound) {
		c.JSON(http.StatusConflict, gin.H{"error": "integrity_run_stale"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal_error"})
		return
	}
	if check.ID != body.IntegrityRunID {
		c.JSON(http.StatusConflict, gin.H{"error": "integrity_run_stale"})
		return
	}
	preview := makeRepairPreview(check, result, authz.Caller{IsAdmin: true})
	if len(preview.Files) == 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "nothing_to_repair"})
		return
	}
	if _, busy := wpRepairBusy.Load(inst.ID); busy {
		c.JSON(http.StatusConflict, gin.H{"error": "integrity_repair_running"})
		return
	}
	if _, busy := wpIntegrityBusy.Load(inst.ID); busy {
		c.JSON(http.StatusConflict, gin.H{"error": "integrity_check_running"})
		return
	}
	if _, busy := wpIntegrityBusy.LoadOrStore(inst.ID, true); busy {
		c.JSON(http.StatusConflict, gin.H{"error": "integrity_check_running"})
		return
	}
	owner := inst.UserID
	if _, busy := wpRepairBusy.LoadOrStore(inst.ID, true); busy {
		wpIntegrityBusy.Delete(inst.ID)
		c.JSON(http.StatusConflict, gin.H{"error": "integrity_repair_running"})
		return
	}
	if _, busy := wpIntegrityAccountBusy.LoadOrStore(owner, true); busy {
		wpRepairBusy.Delete(inst.ID)
		wpIntegrityBusy.Delete(inst.ID)
		c.JSON(http.StatusConflict, gin.H{"error": "integrity_check_account_busy"})
		return
	}
	now := time.Now().UTC()
	run := &models.WPRepairRun{ID: ids.NewULID(), InstallID: inst.ID, IntegrityRunID: check.ID, State: models.WPRepairStateRunning, FileCount: len(preview.Files), RequestedBy: claims.UserID, StartedAt: &now}
	if err := h.cfg.WPRepairRuns.Create(c.Request.Context(), run); err != nil {
		wpRepairBusy.Delete(inst.ID)
		wpIntegrityBusy.Delete(inst.ID)
		wpIntegrityAccountBusy.Delete(owner)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal_error"})
		return
	}
	if src, ok := h.cfg.WPChecksums.(coreReleaseSource); ok {
		runs, ag := h.cfg.WPRepairRuns, h.cfg.Agent
		checkID := check.ID
		go func() {
			defer wpRepairBusy.Delete(inst.ID)
			defer wpIntegrityAccountBusy.Delete(owner)
			defer wpIntegrityBusy.Delete(inst.ID)
			ctx, cancel := context.WithTimeout(context.Background(), wpIntegrityTimeout)
			defer cancel()
			err := runWPIntegrityRepair(ctx, ag, h.cfg.WPChecksums, src, runs, run, checkID, installPath, osUser, result, preview.Files)
			if err != nil {
				finishWPRepair(run, nil, err)
			}
			_ = runs.Update(context.Background(), run)
			_ = runs.Prune(context.Background(), inst.ID, wpIntegrityKeepRuns)
		}()
	} else {
		wpRepairBusy.Delete(inst.ID)
		wpIntegrityBusy.Delete(inst.ID)
		wpIntegrityAccountBusy.Delete(owner)
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "integrity_repair_unavailable"})
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"repair": repairViewOf(run)})
}

func runWPIntegrityRepair(ctx context.Context, ag interface {
	Call(context.Context, string, any) (json.RawMessage, error)
}, checks WPChecksumSource, releases coreReleaseSource, runs repository.WPRepairRunRepository, run *models.WPRepairRun, checkID, installPath, osUser string, prior *WPIntegrityResult, files []repairPreviewFile) error {
	raw, err := ag.Call(ctx, agentwire.WPIntegrityInventoryCmd, agentwire.WPIntegrityInventoryParams{InstallPath: installPath, OSUser: osUser})
	if err != nil {
		return fmt.Errorf("read the install: %w", err)
	}
	var inv agentwire.WPIntegrityInventory
	if err = json.Unmarshal(raw, &inv); err != nil {
		return fmt.Errorf("read the install: %w", err)
	}
	if inv.Version != prior.Version || inv.Locale != prior.Locale {
		return errors.New("The site's WordPress version changed since the check. Run the check again.")
	}
	sums, _, err := checks.Core(ctx, inv.Version, inv.Locale)
	if err != nil {
		return fmt.Errorf("fetch WordPress checksums: %w", err)
	}
	want := map[string]string{}
	issue := map[string]string{}
	for _, f := range files {
		if md5, ok := sums[f.Path]; ok {
			want[f.Path] = md5
			issue[f.Path] = f.Issue
		} else {
			issue[f.Path] = f.Issue
		}
	}
	got, skips, err := releases.CoreFiles(ctx, inv.Version, inv.Locale, want)
	if err != nil {
		return fmt.Errorf("download WordPress release: %w", err)
	}
	all := []agentwire.WPRepairFileResult{}
	for p := range issue {
		if _, ok := want[p]; !ok {
			all = append(all, agentwire.WPRepairFileResult{Path: p, Outcome: agentwire.WPRepairRefused, Reason: "not_in_checksums"})
			continue
		}
		if _, ok := got[p]; !ok {
			reason := skips[p]
			if reason == "" {
				reason = "not_in_release"
			}
			all = append(all, agentwire.WPRepairFileResult{Path: p, Outcome: agentwire.WPRepairRefused, Reason: reason})
		}
	}
	for p, b := range got {
		if len(b) > 4<<20 {
			delete(got, p)
			all = append(all, agentwire.WPRepairFileResult{Path: p, Outcome: agentwire.WPRepairRefused, Reason: "too_large"})
		}
	}
	paths := make([]string, 0, len(got))
	for p := range got {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for start := 0; start < len(paths); {
		batch := []agentwire.WPRepairFile{}
		size := 0
		for start < len(paths) && len(batch) < 2000 {
			p := paths[start]
			content := got[p]
			if len(batch) > 0 && size+len(content) > 4<<20 {
				break
			}
			h := md5.Sum(content)
			batch = append(batch, agentwire.WPRepairFile{Path: p, MD5: hex.EncodeToString(h[:]), Expect: issue[p], Content: content})
			size += len(content)
			start++
		}
		raw, err := ag.Call(ctx, agentwire.WPIntegrityRepairCmd, agentwire.WPIntegrityRepairParams{InstallPath: installPath, OSUser: osUser, RepairID: run.ID, Version: inv.Version, Locale: inv.Locale, CoreLocaleFallback: prior.CoreLocaleFallback, Files: batch})
		if err != nil {
			return fmt.Errorf("repair core files: %w", err)
		}
		var rep agentwire.WPIntegrityRepairReport
		if err = json.Unmarshal(raw, &rep); err != nil {
			return fmt.Errorf("decode repair report: %w", err)
		}
		all = append(all, rep.Files...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Path < all[j].Path })
	result := repairResult{Files: all}
	for _, f := range all {
		switch f.Outcome {
		case agentwire.WPRepairReplaced:
			result.Counts.Replaced++
		case agentwire.WPRepairCreated:
			result.Counts.Created++
		case agentwire.WPRepairAlreadyOK:
			result.Counts.AlreadyOK++
		case agentwire.WPRepairRefused:
			result.Counts.Refused++
		}
	}
	finishWPRepair(run, &result, nil)
	_ = checkID
	_ = runs
	return nil
}

// RunWordPressIntegrityRepair runs the same repair pipeline synchronously for
// the operator CLI. It does not create a wp_repair_runs database row.
func RunWordPressIntegrityRepair(ctx context.Context, cfg ApplicationHandlerConfig, installID string, prior *WPIntegrityResult) (*repairResult, error) {
	if cfg.Agent == nil || cfg.WPChecksums == nil {
		return nil, errors.New("the agent or the WordPress.org client is not configured")
	}
	releases, ok := cfg.WPChecksums.(coreReleaseSource)
	if !ok {
		return nil, errors.New("the WordPress.org release client is not configured")
	}
	inst, err := cfg.ApplicationInstalls.FindByID(ctx, installID)
	if err != nil || inst == nil {
		return nil, fmt.Errorf("install %s not found", installID)
	}
	if inst.AppType != "wordpress" {
		return nil, fmt.Errorf("install %s is %s, not WordPress", installID, inst.AppType)
	}
	installPath, osUser, missing := wpInstallTarget(ctx, cfg, inst)
	if missing != "" {
		return nil, fmt.Errorf("install %s: %s", installID, missing)
	}
	check := &models.WPIntegrityRun{ID: ids.NewULID()}
	preview := makeRepairPreview(check, prior, authz.Caller{IsAdmin: true})
	if len(preview.Files) == 0 {
		return nil, errors.New("nothing to repair")
	}
	run := &models.WPRepairRun{ID: ids.NewULID()}
	if err := runWPIntegrityRepair(ctx, cfg.Agent, cfg.WPChecksums, releases, nil, run, check.ID, installPath, osUser, prior, preview.Files); err != nil {
		return nil, err
	}
	if run.Result == nil {
		return nil, errors.New(run.ErrorText)
	}
	var result repairResult
	if err := json.Unmarshal([]byte(*run.Result), &result); err != nil {
		return nil, fmt.Errorf("decode repair report: %w", err)
	}
	return &result, nil
}

func finishWPRepair(run *models.WPRepairRun, result *repairResult, err error) {
	now := time.Now().UTC()
	run.FinishedAt = &now
	if err != nil {
		run.State = models.WPRepairStateFailed
		var b strings.Builder
		for _, r := range err.Error() {
			if unicode.IsPrint(r) {
				b.WriteRune(r)
			}
		}
		msg := b.String()
		if len(msg) > 1024 {
			msg = msg[:1024]
		}
		run.ErrorText = msg
		return
	}
	b, err := json.Marshal(result)
	if err != nil {
		run.State = models.WPRepairStateFailed
		run.ErrorText = "could not store repair report"
		return
	}
	s := string(b)
	run.Result = &s
	run.State = models.WPRepairStateDone
}
