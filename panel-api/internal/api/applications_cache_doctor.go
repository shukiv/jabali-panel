package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"path"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/textcut"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/cacheprobe"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// applications_cache_doctor.go — JAB-11 fleet half. A cache-doctor / repair /
// refresh sweep touches every cache-enabled WordPress install with one agent
// call each, so a synchronous HTTP sweep would exceed the proxy timeout. The
// POST creates a run row and kicks off a background goroutine; the admin GUI
// polls the run (and lists history). Mirrors the JAB-95 warmup async-run shape.

// cacheDoctorInstallCallTimeout bounds each per-install agent call so one hung
// install can't stall the whole sweep.
const cacheDoctorInstallCallTimeout = 90 * time.Second

var cacheDoctorSetApplicationCache = SetApplicationCache

// cacheDoctorSweepTimeout bounds the whole background sweep.
const cacheDoctorSweepTimeout = 30 * time.Minute

// startCacheDoctorRun (POST /admin/cache/doctor-runs) starts a fleet sweep of
// the given kind (doctor|repair|refresh) and returns the run id immediately.
func (h *wordPressHandler) startCacheDoctorRun(c *gin.Context) {
	if h.cfg.CacheDoctorRuns == nil || h.cfg.Agent == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "unavailable"})
		return
	}
	var body struct {
		Kind string `json:"kind"`
	}
	_ = c.ShouldBindJSON(&body)
	kind := body.Kind
	switch kind {
	case models.CacheDoctorKindDoctor, models.CacheDoctorKindRepair, models.CacheDoctorKindRefresh:
	case "":
		kind = models.CacheDoctorKindDoctor
	default:
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "bad_kind", "detail": "kind must be doctor, repair, or refresh"})
		return
	}
	// Repair re-provisions via SetApplicationCache, which needs the full cache
	// wiring (Redis + token secret). Refuse rather than silently no-op.
	if kind == models.CacheDoctorKindRepair && h.cfg.Redis == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "repair_unavailable", "detail": "cache repair needs Redis wiring"})
		return
	}

	// One sweep at a time — a second concurrent fleet pass just doubles agent
	// load and races on the same installs.
	if active, err := h.cfg.CacheDoctorRuns.CountActive(c.Request.Context()); err == nil && active > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "run_in_progress"})
		return
	}

	triggeredBy := ""
	if claims := ginctx.Claims(c); claims != nil {
		triggeredBy = claims.UserID
	}
	run := &models.CacheDoctorRun{
		ID:          ids.NewULID(),
		Kind:        kind,
		State:       models.CacheDoctorStateQueued,
		TriggeredBy: triggeredBy,
	}
	if err := h.cfg.CacheDoctorRuns.Create(c.Request.Context(), run); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "create_run"})
		return
	}

	go h.runCacheDoctorSweep(run.ID, kind, triggeredBy)

	c.JSON(http.StatusAccepted, gin.H{"id": run.ID, "kind": kind, "state": run.State})
}

// listCacheDoctorRuns (GET /admin/cache/doctor-runs) returns recent runs (history).
func (h *wordPressHandler) listCacheDoctorRuns(c *gin.Context) {
	if h.cfg.CacheDoctorRuns == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "unavailable"})
		return
	}
	runs, err := h.cfg.CacheDoctorRuns.ListRecent(c.Request.Context(), 50)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "list_runs"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"runs": runs})
}

// getCacheDoctorRun (GET /admin/cache/doctor-runs/:id) returns one run for polling.
func (h *wordPressHandler) getCacheDoctorRun(c *gin.Context) {
	if h.cfg.CacheDoctorRuns == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "unavailable"})
		return
	}
	run, err := h.cfg.CacheDoctorRuns.Get(c.Request.Context(), c.Param("id"))
	if err != nil {
		if err == repository.ErrNotFound {
			c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "get_run"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"run": run})
}

// runCacheDoctorSweep is the background worker for the HTTP trigger. It owns the
// deadline and delegates to SweepCacheDoctor.
func (h *wordPressHandler) runCacheDoctorSweep(runID, kind, actorUserID string) {
	ctx, cancel := context.WithTimeout(context.Background(), cacheDoctorSweepTimeout)
	defer cancel()

	run, err := h.cfg.CacheDoctorRuns.Get(ctx, runID)
	if err != nil {
		slog.ErrorContext(ctx, "cache-doctor: run vanished before sweep", "run", runID, "err", err)
		return
	}
	_ = SweepCacheDoctor(ctx, h.cfg, run, actorUserID)
}

// cacheDoctorChecks reports whether a sweep checks this install: a ready
// WordPress site with the page cache on.
func cacheDoctorChecks(in *models.ApplicationInstall) bool {
	return in.AppType == "wordpress" && in.CacheEnabled && in.Status == "ready"
}

// CacheDoctorHasWork reports whether a sweep would check any install. The
// hourly timer skips the sweep without one, so a server with no cache-enabled
// WordPress site records nothing (GH #2261).
func CacheDoctorHasWork(ctx context.Context, installs repository.ApplicationInstallRepository) (bool, error) {
	rows, _, err := installs.List(ctx, repository.ListOptions{Limit: 100000})
	if err != nil {
		return false, err
	}
	for i := range rows {
		if cacheDoctorChecks(&rows[i]) {
			return true, nil
		}
	}
	return false, nil
}

// SweepCacheDoctor runs a fleet cache-maintenance sweep synchronously against
// cfg, updating the (already-Created) run row as it progresses. Exported so the
// hourly CLI timer (`jabali app cache-doctor-run`) runs the exact same executor
// as the HTTP trigger — no second sweep implementation to drift. The caller owns
// the context deadline.
func SweepCacheDoctor(ctx context.Context, cfg ApplicationHandlerConfig, run *models.CacheDoctorRun, actorUserID string) error {
	h := &wordPressHandler{cfg: cfg}
	kind := run.Kind
	now := time.Now().UTC()
	run.State = models.CacheDoctorStateRunning
	run.StartedAt = &now
	_ = cfg.CacheDoctorRuns.Update(ctx, run)

	installs, _, lErr := cfg.ApplicationInstalls.List(ctx, repository.ListOptions{Limit: 100000})
	if lErr != nil {
		h.failCacheDoctorRun(ctx, run, "list installs: "+lErr.Error())
		return lErr
	}

	items := make([]models.CacheDoctorItem, 0)
	for i := range installs {
		if !cacheDoctorChecks(&installs[i]) {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		item := h.doctorOneInstall(ctx, &installs[i], kind, actorUserID)
		items = append(items, item)
		if item.Skipped {
			if raw, mErr := json.Marshal(items); mErr == nil {
				run.Results = raw
			}
			_ = cfg.CacheDoctorRuns.Update(ctx, run)
			continue
		}
		run.Total++

		run.Checked++
		if item.Drifted {
			run.Drifted++
		}
		if item.Repaired {
			run.Repaired++
		}
		if item.Refreshed {
			run.Refreshed++
		}
		if item.Error != "" {
			run.Failed++
			if run.FirstError == "" {
				run.FirstError = truncateDoctorErr(item.InstallID + ": " + item.Error)
			}
		}
		if raw, mErr := json.Marshal(items); mErr == nil {
			run.Results = raw
		}
		_ = cfg.CacheDoctorRuns.Update(ctx, run)
	}

	fin := time.Now().UTC()
	run.FinishedAt = &fin
	run.State = models.CacheDoctorStateDone
	_ = cfg.CacheDoctorRuns.Update(ctx, run)
	return nil
}

// doctorOneInstall health-checks one install and, per kind, repairs drift or
// refreshes the plugin. Never returns an error — every outcome is recorded on
// the item so one bad install doesn't abort the sweep.
func (h *wordPressHandler) doctorOneInstall(ctx context.Context, in *models.ApplicationInstall, kind, actorUserID string) models.CacheDoctorItem {
	item := models.CacheDoctorItem{InstallID: in.ID, StaleOptionNames: []string{}}

	dom, dErr := h.cfg.Domains.FindByID(ctx, in.DomainID)
	if dErr != nil || dom == nil {
		item.Skipped = true
		item.SkipReason = "domain lookup failed"
		return item
	}
	if !dom.CacheEnabled {
		item.Skipped = true
		item.SkipReason = "domain page cache is off"
		return item
	}
	if dom.DocRoot == "" {
		item.Error = "domain/docroot unresolved"
		return item
	}
	item.Host = dom.Name
	osUser := ""
	if u, uErr := h.cfg.Users.FindByID(ctx, in.UserID); uErr == nil && u != nil && u.Username != nil {
		osUser = *u.Username
	}
	if osUser == "" {
		item.Error = "no linux account for owner"
		return item
	}
	installPath := dom.DocRoot
	if in.Subdirectory != "" {
		installPath = path.Join(dom.DocRoot, in.Subdirectory)
	}
	item.Path = installPath

	// Refresh is independent of health — it updates the plugin regardless.
	if kind == models.CacheDoctorKindRefresh {
		callCtx, cancel := context.WithTimeout(ctx, cacheDoctorInstallCallTimeout)
		_, rErr := h.cfg.Agent.Call(callCtx, "wordpress.cache_plugin_refresh", map[string]any{
			"os_user": osUser, "install_path": installPath,
		})
		cancel()
		if rErr != nil {
			item.Error = rErr.Error()
			return item
		}
		item.Refreshed = true
		return item
	}

	// doctor + repair both start with a health check.
	callCtx, cancel := context.WithTimeout(ctx, cacheDoctorInstallCallTimeout)
	raw, hErr := h.cfg.Agent.Call(callCtx, "wordpress.cache_health", map[string]any{
		"os_user": osUser, "install_path": installPath, "host": dom.Name,
	})
	cancel()
	if hErr != nil {
		item.Error = hErr.Error()
	}
	var health struct {
		Healthy bool   `json:"healthy"`
		Detail  string `json:"detail"`
	}
	if hErr == nil {
		_ = json.Unmarshal(raw, &health)
		item.Healthy = health.Healthy
		item.Drifted = in.CacheEnabled && !health.Healthy
	}

	// JAB-201: configuration being right and caching working are different
	// claims. The health check above verifies the first — plugin active, drop-in
	// and constants present, Redis reachable — and reported green on a site whose
	// page cache had never stored a single entry: maintenance mode emitted
	// nocache_headers() on every response, so the fail-closed gate correctly
	// refused to store anything, forever. Only MISS and BYPASS ever appeared in
	// the jcache log.
	//
	// So when the configuration looks healthy, ask nginx whether caching is
	// actually happening, and if it is not, say WHY — the cause is what the
	// operator can act on.
	if in.CacheEnabled && hErr == nil && health.Healthy {
		probeCtx, pcancel := context.WithTimeout(ctx, cacheDoctorInstallCallTimeout)
		res, perr := cacheprobe.Probe(probeCtx, dom.Name)
		pcancel()
		switch {
		case perr != nil:
			// Could not probe — site down, TLS refused, no vhost on this box.
			// That is NOT evidence of a cache fault, and surfacing it as an item
			// error would turn "could not check" into "failed" for every install
			// in an environment without a reachable vhost. Stay silent: this
			// probe only ever ADDS a verdict, it never invents one.
		case res.Verdict == cacheprobe.VerdictNotCaching:
			item.Drifted = true
			item.Healthy = false
			item.Error = "configuration is correct but nothing is being cached — " + res.Reason
		}
	}
	healthDrift := item.Drifted

	staleCtx, staleCancel := context.WithTimeout(ctx, cacheDoctorInstallCallTimeout)
	staleRaw, staleErr := h.cfg.Agent.Call(staleCtx, "wordpress.cache_stale_options", map[string]any{
		"os_user": osUser, "install_path": installPath, "repair": kind == models.CacheDoctorKindRepair,
	})
	staleCancel()
	if staleErr != nil {
		item.Error = appendDoctorItemError(item.Error, "stale-options check failed: "+staleErr.Error())
	} else {
		var stale struct {
			Checked  bool     `json:"checked"`
			Stale    int      `json:"stale"`
			Names    []string `json:"names"`
			Repaired bool     `json:"repaired"`
			Detail   string   `json:"detail"`
		}
		if err := json.Unmarshal(staleRaw, &stale); err != nil {
			item.Error = appendDoctorItemError(item.Error, "stale-options response was invalid")
		} else {
			item.StaleOptionsChecked = stale.Checked
			item.StaleOptions = stale.Stale
			item.StaleOptionNames = stale.Names
			if item.StaleOptionNames == nil {
				item.StaleOptionNames = []string{}
			}
			item.StaleRepaired = stale.Repaired
			if !stale.Checked && stale.Detail != "" {
				item.Error = appendDoctorItemError(item.Error, "stale-options check failed: "+stale.Detail)
			}
			if stale.Stale > 0 {
				item.Drifted = true
				item.Healthy = false
				msg := "wp stale options found"
				if stale.Repaired {
					msg = "wp stale options repaired"
				}
				attrs := []any{"install_id", item.InstallID}
				if item.Host != "" {
					attrs = append(attrs, "host", item.Host)
				}
				attrs = append(attrs, "stale", stale.Stale, "names", item.StaleOptionNames, "repaired", stale.Repaired)
				slog.InfoContext(ctx, msg, attrs...)
			}
		}
	}

	if !item.Drifted {
		return item
	}
	if healthDrift && health.Detail != "" {
		item.Error = health.Detail
	}

	if kind == models.CacheDoctorKindRepair {
		if !healthDrift {
			item.Repaired = item.StaleRepaired
			if item.Repaired {
				item.Error = ""
			}
			return item
		}
		// Re-run the idempotent enable path — re-stamps constants, re-provisions
		// the ACL, re-verifies. Same call the CLI cache-doctor --repair makes.
		if rErr := cacheDoctorSetApplicationCache(ctx, h.cfg, in.ID, true, true, actorUserID); rErr != nil {
			item.Error = "repair failed: " + rErr.Error()
			return item
		}
		item.Repaired = true
		item.Error = "" // repaired — clear the drift detail
	}
	return item
}

func appendDoctorItemError(current, next string) string {
	if current == "" {
		return next
	}
	return current + "; " + next
}

func (h *wordPressHandler) failCacheDoctorRun(ctx context.Context, run *models.CacheDoctorRun, msg string) {
	fin := time.Now().UTC()
	run.FinishedAt = &fin
	run.State = models.CacheDoctorStateFailed
	run.FirstError = truncateDoctorErr(msg)
	_ = h.cfg.CacheDoctorRuns.Update(ctx, run)
}

func truncateDoctorErr(s string) string {
	const max = 1024
	if len(s) > max {
		return textcut.Bytes(s, max)
	}
	return s
}
