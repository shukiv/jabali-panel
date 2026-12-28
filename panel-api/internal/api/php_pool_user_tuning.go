package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	ginctx "git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// installedPHPVersionSet asks the agent which PHP versions are installed
// (php.version.list — the same source /php/versions serves). Returns (set, true)
// on success; (nil, false) on ANY agent error so callers FAIL OPEN (show every
// pool) rather than blank the card on a transient agent hiccup.
func installedPHPVersionSet(ctx context.Context, ag agent.AgentInterface) (map[string]bool, bool) {
	raw, err := ag.Call(ctx, "php.version.list", nil)
	if err != nil {
		return nil, false
	}
	var resp struct {
		Versions []string `json:"versions"`
	}
	if json.Unmarshal(raw, &resp) != nil || len(resp.Versions) == 0 {
		return nil, false
	}
	set := make(map[string]bool, len(resp.Versions))
	for _, v := range resp.Versions {
		set[v] = true
	}
	return set, true
}

// PHPUserTuningHandlerConfig wires the user-facing tiered FPM tuning (GH #339
// phase 2, Steps 5+6). SEPARATE from the admin-only /php-pools routes (PR #34):
// this is user-scoped and every value passes through clampToPackageCap.
type PHPUserTuningHandlerConfig struct {
	Agent               agent.AgentInterface
	Users               repository.UserRepository
	Packages            repository.PackageRepository
	PHPPools            repository.PHPPoolRepository
	PHPPoolIniOverrides repository.PHPPoolIniOverrideRepository
	// PHPPoolTenantOpcache is the tenant layer of the OPcache form (GH #2964).
	PHPPoolTenantOpcache repository.PHPPoolTenantOpcacheRepository
	// LimitOverrides resolves the effective CPU quota of a dedicated PHP master (GH #2680).
	LimitOverrides repository.UserLimitOverrideRepository
	// Domains lists the owner's domains: a pool apply sends their sites (GH #2680).
	Domains repository.DomainRepository
	Modes   repository.PHPPerformanceModeRepository
}

type phpUserTuningHandler struct{ cfg PHPUserTuningHandlerConfig }

// RegisterPHPUserTuningRoutes mounts the user tiers under the (auth-only) group:
//   - GET /me/php-fpm-policy         what the caller is allowed (UI drives off this)
//   - PUT /me/php-performance-mode   L1: pick a preset mode {php_version, mode}
//   - PUT /me/php-pool-tuning        L2: raw pm.* {php_version, ...}, clamped
func RegisterPHPUserTuningRoutes(g *gin.RouterGroup, cfg PHPUserTuningHandlerConfig) {
	h := &phpUserTuningHandler{cfg: cfg}
	g.GET("/me/php-fpm-policy", h.policy)
	g.GET("/me/php-pool-tuning", h.tuning)
	g.PUT("/me/php-performance-mode", h.setMode)
	g.PUT("/me/php-pool-tuning", h.setTuning)
	// GH #1332 item 10: reset a version's OPcache (restarts that pool's master).
	g.POST("/me/php-opcache/reset", h.resetOpcache)
	// GH #1332 OPcache / JIT per-version controls.
	g.GET("/me/php-opcache", h.getOpcache)
	g.PUT("/me/php-opcache", h.setOpcache)
}

// poolTuningRow is one of the caller's PHP pools, with its current per-version
// tuning (GH #1332). The UI drives its version selector + the Advanced form off
// these so switching version shows THAT version's stored values, not defaults.
type poolTuningRow struct {
	PHPVersion                     string `json:"php_version"`
	PmMode                         string `json:"pm_mode"`
	PmMaxChildren                  uint32 `json:"pm_max_children"`
	PmStartServers                 uint32 `json:"pm_start_servers"`
	PmMinSpareServers              uint32 `json:"pm_min_spare_servers"`
	PmMaxSpareServers              uint32 `json:"pm_max_spare_servers"`
	PmMaxRequests                  uint32 `json:"pm_max_requests"`
	RequestTerminateTimeoutSeconds uint32 `json:"request_terminate_timeout_seconds"`
	ProcessIdleTimeoutSeconds      uint32 `json:"process_idle_timeout_seconds"`
	SlowlogTimeoutSeconds          uint32 `json:"slowlog_timeout_seconds"`
	PerformanceMode                string `json:"performance_mode"`
	IsDefault                      bool   `json:"is_default"`
}

// tuning returns the caller's package policy plus their per-version pools'
// current tuning (GH #1332). Each PHP version a user's domains run has its own
// pool (GH #329); this lets the Performance card load and display each version's
// own pm_* + performance_mode instead of static defaults.
func (h *phpUserTuningHandler) tuning(c *gin.Context) {
	user, pkg := h.ownerPackage(c)
	canEdit, advanced := false, false
	var childCap, mem uint32
	if pkg != nil {
		canEdit, advanced = pkg.FpmUserCanEdit, pkg.FpmAdvancedMode
		childCap, mem = models.EffectiveFpmMaxChildrenCap(pkg), pkg.FpmWorkerMemMb
	}
	modes, _ := h.cfg.Modes.GetAll(c.Request.Context())
	rows := []poolTuningRow{}
	if user != nil {
		if pools, err := h.cfg.PHPPools.ListByUserID(c.Request.Context(), user.ID); err == nil {
			// GH #1332: a pool row survives its PHP version being uninstalled, but
			// the Performance/Xdebug/Extensions cards drive their version dropdown
			// off these rows — so an orphaned version would keep showing (and be
			// configurable). Hide pools whose version is no longer installed.
			// Filter BEFORE the is_default loop so the earliest INSTALLED pool
			// carries is_default; fail-open (agent unreachable → unfiltered).
			if installed, ok := installedPHPVersionSet(c.Request.Context(), h.cfg.Agent); ok {
				kept := make([]models.PHPPool, 0, len(pools))
				for _, p := range pools {
					if installed[p.PHPVersion] {
						kept = append(kept, p)
					}
				}
				pools = kept
			}
			// ListByUserID orders the default pool (earliest created) first.
			for i := range pools {
				p := &pools[i]
				rows = append(rows, poolTuningRow{
					PHPVersion:                     p.PHPVersion,
					PmMode:                         p.PmMode,
					PmMaxChildren:                  p.PmMaxChildren,
					PmStartServers:                 p.PmStartServers,
					PmMinSpareServers:              p.PmMinSpareServers,
					PmMaxSpareServers:              p.PmMaxSpareServers,
					PmMaxRequests:                  p.PmMaxRequests,
					RequestTerminateTimeoutSeconds: p.RequestTerminateTimeoutSeconds,
					ProcessIdleTimeoutSeconds:      p.ProcessIdleTimeoutSeconds,
					SlowlogTimeoutSeconds:          p.SlowlogTimeoutSeconds,
					PerformanceMode:                p.PerformanceMode,
					IsDefault:                      i == 0,
				})
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"can_edit": canEdit, "advanced": advanced,
		"max_children_cap": childCap, "worker_mem_mb": mem, "modes": modes,
		"pools": rows,
	})
}

// ownerPackage resolves the caller's hosting package. Returns nil pkg (not an
// error) when the account has none — treated as "no access".
func (h *phpUserTuningHandler) ownerPackage(c *gin.Context) (*models.User, *models.HostingPackage) {
	claims := ginctx.Claims(c)
	if claims == nil {
		return nil, nil
	}
	user, err := h.cfg.Users.FindByID(c.Request.Context(), claims.UserID)
	if err != nil || user == nil || user.PackageID == nil {
		return user, nil
	}
	pkg, err := h.cfg.Packages.FindByID(c.Request.Context(), *user.PackageID)
	if err != nil {
		return user, nil
	}
	return user, pkg
}

func (h *phpUserTuningHandler) policy(c *gin.Context) {
	_, pkg := h.ownerPackage(c)
	canEdit, advanced := false, false
	var cap, mem uint32
	if pkg != nil {
		canEdit, advanced = pkg.FpmUserCanEdit, pkg.FpmAdvancedMode
		cap, mem = models.EffectiveFpmMaxChildrenCap(pkg), pkg.FpmWorkerMemMb
	}
	modes, _ := h.cfg.Modes.GetAll(c.Request.Context())
	c.JSON(http.StatusOK, gin.H{
		"can_edit": canEdit, "advanced": advanced,
		"max_children_cap": cap, "worker_mem_mb": mem, "modes": modes,
	})
}

// userPool loads the caller's pool for a version (own only). GH #1332: when a
// version is given it resolves EXACTLY that (user, version) pool and never falls
// back to a different-version pool — the old fallback wrote e.g. 8.5's tuning
// onto the 8.4 default pool (cross-version bleed). A missing version pool is a
// clean not-found; the UI only offers versions the user actually has pools for.
func (h *phpUserTuningHandler) userPool(c *gin.Context, userID, version string) (*models.PHPPool, bool) {
	ctx := c.Request.Context()
	if version != "" {
		if p, err := h.cfg.PHPPools.FindByUserAndVersion(ctx, userID, version); err == nil && p != nil {
			return p, true
		}
		return nil, false
	}
	if p, err := h.cfg.PHPPools.FindByUserID(ctx, userID); err == nil && p != nil {
		return p, true
	}
	return nil, false
}

type setModeRequest struct {
	PHPVersion string `json:"php_version"`
	Mode       string `json:"mode"`
}

func (h *phpUserTuningHandler) setMode(c *gin.Context) {
	user, pkg := h.ownerPackage(c)
	if user == nil || pkg == nil || !pkg.FpmUserCanEdit {
		c.JSON(http.StatusForbidden, gin.H{"error": "fpm_editing_not_allowed"})
		return
	}
	var req setModeRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.Mode == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_body"})
		return
	}
	preset, err := h.cfg.Modes.Get(c.Request.Context(), req.Mode)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "unknown_mode"})
		return
	}
	pool, ok := h.userPool(c, user.ID, req.PHPVersion)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "pool_not_found"})
		return
	}
	// Preset -> pool, clamped to the package cap.
	mc, st, mn, mx := preset.PmMaxChildren, preset.PmStartServers, preset.PmMinSpareServers, preset.PmMaxSpareServers
	mr, tt := preset.PmMaxRequests, preset.RequestTerminateTimeoutSeconds
	if msg, valid := clampToPackageCap(models.EffectiveFpmMaxChildrenCap(pkg), preset.PmMode, &mc, &st, &mn, &mx, &mr, &tt); !valid {
		c.JSON(http.StatusBadRequest, gin.H{"error": "pm_tuning_invalid", "detail": msg})
		return
	}
	h.applyToPool(c, pool, preset.PmMode, mc, st, mn, mx, mr, tt, preset.ProcessIdleTimeoutSeconds, req.Mode)
}

type setTuningRequest struct {
	PHPVersion                     string `json:"php_version"`
	PmMode                         string `json:"pm_mode"`
	PmMaxChildren                  uint32 `json:"pm_max_children"`
	PmStartServers                 uint32 `json:"pm_start_servers"`
	PmMinSpareServers              uint32 `json:"pm_min_spare_servers"`
	PmMaxSpareServers              uint32 `json:"pm_max_spare_servers"`
	PmMaxRequests                  uint32 `json:"pm_max_requests"`
	RequestTerminateTimeoutSeconds uint32 `json:"request_terminate_timeout_seconds"`
	ProcessIdleTimeoutSeconds      uint32 `json:"process_idle_timeout_seconds"`
	SlowlogTimeoutSeconds          uint32 `json:"slowlog_timeout_seconds"`
}

func (h *phpUserTuningHandler) setTuning(c *gin.Context) {
	user, pkg := h.ownerPackage(c)
	if user == nil || pkg == nil || !pkg.FpmAdvancedMode {
		c.JSON(http.StatusForbidden, gin.H{"error": "advanced_mode_not_allowed"})
		return
	}
	var req setTuningRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_body"})
		return
	}
	pool, ok := h.userPool(c, user.ID, req.PHPVersion)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "pool_not_found"})
		return
	}
	mc, st, mn, mx := req.PmMaxChildren, req.PmStartServers, req.PmMinSpareServers, req.PmMaxSpareServers
	mr, tt := req.PmMaxRequests, req.RequestTerminateTimeoutSeconds
	if mc == 0 {
		mc = 20
	}
	if msg, valid := clampToPackageCap(models.EffectiveFpmMaxChildrenCap(pkg), req.PmMode, &mc, &st, &mn, &mx, &mr, &tt); !valid {
		c.JSON(http.StatusBadRequest, gin.H{"error": "pm_tuning_invalid", "detail": msg})
		return
	}
	idle := req.ProcessIdleTimeoutSeconds
	if idle == 0 {
		idle = 60
	}
	// GH #1332 item 12: slow-log threshold. 0 = off; otherwise 1..600s. Set on
	// the pool before applyToPool persists it — the preset path (setMode) leaves
	// this field untouched, so a slow-log opt-in survives a preset change.
	if req.SlowlogTimeoutSeconds > 600 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "slowlog_timeout_invalid", "detail": "slow log timeout must be 0 (off) or between 1 and 600 seconds"})
		return
	}
	pool.SlowlogTimeoutSeconds = req.SlowlogTimeoutSeconds
	h.applyToPool(c, pool, req.PmMode, mc, st, mn, mx, mr, tt, idle, "custom")
}

type opcacheResetRequest struct {
	PHPVersion string `json:"php_version"`
}

// resetOpcache restarts the master of the caller's pool for a given PHP version,
// dropping (and so resetting) its OPcache SHM (GH #1332 item 10). Version-scoped
// because OPcache is per-pool (per-user, per-version): the reset affects every
// site the caller runs on that version, which the UI states plainly.
func (h *phpUserTuningHandler) resetOpcache(c *gin.Context) {
	user, pkg := h.ownerPackage(c)
	if user == nil || pkg == nil || !pkg.FpmUserCanEdit {
		c.JSON(http.StatusForbidden, gin.H{"error": "fpm_editing_not_allowed"})
		return
	}
	var req opcacheResetRequest
	_ = c.ShouldBindJSON(&req) // php_version optional; empty => default pool
	pool, ok := h.userPool(c, user.ID, req.PHPVersion)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "pool_not_found"})
		return
	}
	if !resetPoolOpcache(c, h.cfg.Agent, h.cfg.PHPPools, user, pool) {
		return
	}
	c.JSON(http.StatusOK, gin.H{"restarted": true, "php_version": pool.PHPVersion})
}

// resetPoolOpcache restarts the FPM master of pool (owned by user) through
// php.opcache.reset, which drops that master's OPcache. Shared by the
// per-version reset on the OPcache & JIT tab and the per-domain reset on a
// domain's PHP Settings (GH #1701). It writes the error response and returns
// false on failure.
func resetPoolOpcache(c *gin.Context, ag agent.AgentInterface, pools repository.PHPPoolRepository, user *models.User, pool *models.PHPPool) bool {
	// Resolve the slug exactly as reconcilePHPPoolViaAgent does: the earliest
	// pool (ListByUserID[0]) is the default, whose slug == username.
	isDefault := true
	if list, err := pools.ListByUserID(c.Request.Context(), user.ID); err == nil && len(list) > 0 {
		isDefault = list[0].ID == pool.ID
	}
	username := ""
	if user.Username != nil {
		username = *user.Username
	}
	slug := models.PoolSlug(username, pool.PHPVersion, isDefault)
	c.Set("audit_target", "php_opcache:"+slug)
	if _, err := ag.Call(c.Request.Context(), "php.opcache.reset", map[string]any{
		"username": username,
		"slug":     slug,
	}); err != nil {
		respondAgentErr(c, "opcache_reset_failed", err)
		return false
	}
	return true
}

func (h *phpUserTuningHandler) applyToPool(c *gin.Context, pool *models.PHPPool, pmMode string, mc, st, mn, mx, mr, tt, idle uint32, mode string) {
	pool.PmMode = pmMode
	pool.PmMaxChildren = mc
	pool.PmStartServers = st
	pool.PmMinSpareServers = mn
	pool.PmMaxSpareServers = mx
	pool.PmMaxRequests = mr
	pool.RequestTerminateTimeoutSeconds = tt
	pool.ProcessIdleTimeoutSeconds = idle
	pool.PerformanceMode = mode
	pool.Status = "pending"
	if err := h.cfg.PHPPools.Update(c.Request.Context(), pool); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	go reconcilePHPPoolViaAgent(h.cfg.Agent, h.cfg.Users, h.cfg.PHPPoolIniOverrides, h.cfg.LimitOverrides, h.cfg.PHPPools, h.cfg.Packages, h.cfg.Domains, *pool)
	c.JSON(http.StatusOK, gin.H{"data": pool})
}
