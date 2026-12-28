package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
)

// OPcache / JIT controls (GH #1332). Per-pool = per (user, PHP version): a
// pool's OPcache SHM is shared by every domain the user runs on that version,
// so these settings are version-scoped, exactly like the Performance tuning.
// The tenant's choices are stored in php_pool_tenant_opcache, apart from the
// administrator's php_pool_ini_overrides (GH #2964): the administrator's value
// is the tenant's ceiling, and a tenant save never deletes an administrator
// value. The agent applies the merged set via php.pool.apply — no new pool columns. The agent renders enable / validate_timestamps /
// revalidate_freq as pool php_admin_value/flag, but memory, max files and JIT
// into the slug's own ini, read at master start (GH #2466): a pool line for
// them is applied per worker, after the master has sized OPcache.
//
// A change to OPcache SHM sizing / JIT only takes effect at FPM MASTER start; a
// graceful USR2 reload (what php.pool.apply does on a same-version change) keeps
// the old SHM. So the PUT chains php.opcache.reset (a master RESTART) after the
// apply, so "Disable OPcache" / a new JIT buffer are observable immediately.

const (
	dirOpcacheEnable        = "opcache.enable"
	dirOpcacheValidateTS    = "opcache.validate_timestamps"
	dirOpcacheMemory        = "opcache.memory_consumption"
	dirOpcacheMaxFiles      = "opcache.max_accelerated_files"
	dirOpcacheRevalFreq     = "opcache.revalidate_freq"
	dirOpcacheJit           = "opcache.jit"
	dirOpcacheJitBufferSize = "opcache.jit_buffer_size"
)

// Clamp bounds — flat caps for v1 (per-package caps a future knob, mirroring
// the FPM clampToPackageCap philosophy). jit_buffer_size + memory_consumption
// allocate real memory per master, so bounding them protects the fleet's small
// (2 GB) boxes (the kswapd-deathspiral class).
const (
	opMemoryMinMB = 8
	opMemoryMaxMB = 512
	opFilesMin    = 100
	opFilesMax    = 1000000
	opRevalMaxSec = 3600
	opJitBufMinMB = 8
	opJitBufMaxMB = 256
	opcacheJitOn  = "tracing" // the only "on" CRTO we expose; tenants never see the integer flags
	opcacheJitOff = "off"
)

// opcacheValues is the curated, nullable view of one layer. A nil field means
// "nothing set in this layer" (the item-5 preset-transparency lesson:
// distinguish set from default).
type opcacheValues struct {
	Enable              *bool   `json:"enable"`
	ValidateTimestamps  *bool   `json:"validate_timestamps"`
	MemoryConsumptionMB *uint32 `json:"memory_consumption_mb"`
	MaxAcceleratedFiles *uint32 `json:"max_accelerated_files"`
	RevalidateFreq      *uint32 `json:"revalidate_freq"`
	JitEnabled          *bool   `json:"jit_enabled"`
	JitBufferSizeMB     *uint32 `json:"jit_buffer_size_mb"`
}

// opcacheSettings is the effective view (the merged layers) plus each layer,
// so the form can show the administrator's value and what the tenant chose.
type opcacheSettings struct {
	PHPVersion string `json:"php_version"`
	opcacheValues
	// FileCache is the administrator's OPcache file cache switch. Read-only
	// here: setOpcacheRequest has no such field.
	FileCache *bool          `json:"file_cache"`
	Admin     *opcacheValues `json:"admin"`
	Tenant    *opcacheValues `json:"tenant"`
}

// getOpcache returns the caller's OPcache/JIT overrides for a PHP version.
func (h *phpUserTuningHandler) getOpcache(c *gin.Context) {
	user, pkg := h.ownerPackage(c)
	if user == nil || pkg == nil {
		c.JSON(http.StatusForbidden, gin.H{"error": "fpm_editing_not_allowed"})
		return
	}
	pool, ok := h.userPool(c, user.ID, c.Query("php_version"))
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "pool_not_found"})
		return
	}
	c.JSON(http.StatusOK, h.readOpcache(c, pool))
}

// opcacheValuesFrom reads the curated fields out of a layer's rows.
func opcacheValuesFrom(rows []models.PHPPoolIniOverride) (v opcacheValues, fileCache *bool) {
	for i := range rows {
		switch rows[i].Directive {
		case dirOpcacheEnable:
			v.Enable = boolPtr(strings.EqualFold(rows[i].Value, "on"))
		case dirOpcacheValidateTS:
			v.ValidateTimestamps = boolPtr(strings.EqualFold(rows[i].Value, "on"))
		case dirOpcacheMemory:
			// An administrator may have saved it as "<N>M" → report N.
			v.MemoryConsumptionMB = uint32PtrFromStr(strings.TrimRight(rows[i].Value, "Mm"))
		case dirOpcacheMaxFiles:
			v.MaxAcceleratedFiles = uint32PtrFromStr(rows[i].Value)
		case dirOpcacheRevalFreq:
			v.RevalidateFreq = uint32PtrFromStr(rows[i].Value)
		case dirOpcacheJit:
			v.JitEnabled = boolPtr(rows[i].Value != opcacheJitOff && rows[i].Value != "")
		case dirOpcacheJitBufferSize:
			// stored as "<N>M" → report N.
			v.JitBufferSizeMB = uint32PtrFromStr(strings.TrimRight(rows[i].Value, "Mm"))
		case phppoolops.DirectiveOpcacheFileCache:
			fileCache = boolPtr(strings.EqualFold(rows[i].Value, "on"))
		}
	}
	return v, fileCache
}

// layerRows reads the administrator's rows and the tenant's rows of a pool.
func (h *phpUserTuningHandler) layerRows(ctx context.Context, poolID string) (admin, tenant []models.PHPPoolIniOverride, err error) {
	admin, err = h.cfg.PHPPoolIniOverrides.ListByPool(ctx, poolID)
	if err != nil {
		return nil, nil, err
	}
	if h.cfg.PHPPoolTenantOpcache == nil {
		return admin, nil, nil
	}
	rows, err := h.cfg.PHPPoolTenantOpcache.ListByPool(ctx, poolID)
	if err != nil {
		return nil, nil, err
	}
	for i := range rows {
		tenant = append(tenant, rows[i].AsIniOverride())
	}
	return admin, tenant, nil
}

func (h *phpUserTuningHandler) readOpcache(c *gin.Context, pool *models.PHPPool) opcacheSettings {
	s := opcacheSettings{PHPVersion: pool.PHPVersion}
	admin, tenant, err := h.layerRows(c.Request.Context(), pool.ID)
	if err != nil {
		return s
	}
	var fc *bool
	s.opcacheValues, fc = opcacheValuesFrom(phppoolops.EffectiveIniOverrides(admin, tenant))
	s.FileCache = fc
	av, _ := opcacheValuesFrom(admin)
	tv, _ := opcacheValuesFrom(tenant)
	s.Admin, s.Tenant = &av, &tv
	return s
}

type setOpcacheRequest struct {
	PHPVersion          string  `json:"php_version"`
	Enable              *bool   `json:"enable"`
	ValidateTimestamps  *bool   `json:"validate_timestamps"`
	MemoryConsumptionMB *uint32 `json:"memory_consumption_mb"`
	MaxAcceleratedFiles *uint32 `json:"max_accelerated_files"`
	RevalidateFreq      *uint32 `json:"revalidate_freq"`
	JitEnabled          *bool   `json:"jit_enabled"`
	JitBufferSizeMB     *uint32 `json:"jit_buffer_size_mb"`
}

// setOpcache validates+clamps, writes the tenant-layer rows (or deletes them when a
// field is unset → the administrator's value, else the server default), re-applies the pool, and restarts its
// master so OPcache/JIT changes take effect immediately.
func (h *phpUserTuningHandler) setOpcache(c *gin.Context) {
	user, pkg := h.ownerPackage(c)
	if user == nil || pkg == nil || !pkg.FpmUserCanEdit {
		c.JSON(http.StatusForbidden, gin.H{"error": "fpm_editing_not_allowed"})
		return
	}
	var req setOpcacheRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_json"})
		return
	}
	pool, ok := h.userPool(c, user.ID, req.PHPVersion)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "pool_not_found"})
		return
	}
	if h.cfg.PHPPoolTenantOpcache == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	adminRows, _, err := h.layerRows(c.Request.Context(), pool.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	adminSet := make(map[string]string, len(adminRows))
	for i := range adminRows {
		adminSet[adminRows[i].Directive] = adminRows[i].Value
	}
	// The administrator's value is the tenant's ceiling (GH #2964): a field the
	// administrator set that is not a size cannot be changed here, and a size
	// can only go lower.
	for _, f := range []struct {
		dir string
		sub bool
	}{
		{dirOpcacheEnable, req.Enable != nil},
		{dirOpcacheValidateTS, req.ValidateTimestamps != nil},
		{dirOpcacheRevalFreq, req.RevalidateFreq != nil},
		{dirOpcacheJit, req.JitEnabled != nil},
	} {
		if _, byAdmin := adminSet[f.dir]; f.sub && byAdmin {
			c.JSON(http.StatusBadRequest, gin.H{"error": "set_by_admin", "detail": f.dir + " is set by your administrator and cannot be changed here."})
			return
		}
	}
	sizes := []struct {
		dir      string
		v        *uint32
		sent     string
		min, max uint32
		bad      string
		detail   string
	}{
		{dirOpcacheMemory, req.MemoryConsumptionMB, u32str(req.MemoryConsumptionMB), opMemoryMinMB, opMemoryMaxMB, "invalid_memory", "opcache.memory_consumption must be 8–512 MB"},
		{dirOpcacheMaxFiles, req.MaxAcceleratedFiles, u32str(req.MaxAcceleratedFiles), opFilesMin, opFilesMax, "invalid_max_files", "opcache.max_accelerated_files must be 100–1000000"},
		{dirOpcacheJitBufferSize, req.JitBufferSizeMB, u32str(req.JitBufferSizeMB) + "M", opJitBufMinMB, opJitBufMaxMB, "invalid_jit_buffer", "opcache.jit_buffer_size must be 8–256 MB"},
	}
	for _, f := range sizes {
		if f.v == nil {
			continue
		}
		limit, byAdmin := adminSet[f.dir]
		if byAdmin {
			have, okSent := phppoolops.IniSizeValue(f.dir, f.sent)
			ceil, okCeil := phppoolops.IniSizeValue(f.dir, limit)
			switch {
			case !okCeil:
				c.JSON(http.StatusBadRequest, gin.H{"error": "set_by_admin", "detail": f.dir + " is set by your administrator and cannot be changed here."})
				return
			case okSent && have > ceil:
				c.JSON(http.StatusBadRequest, gin.H{"error": "above_admin_limit", "detail": f.dir + " cannot be above " + limit + ", the value your administrator set."})
				return
			}
		}
		// The flat maximum is the tenant's own bound; an administrator's value
		// replaces it (the administrator may allow more on this pool).
		if *f.v < f.min || (!byAdmin && *f.v > f.max) {
			c.JSON(http.StatusBadRequest, gin.H{"error": f.bad, "detail": f.detail})
			return
		}
	}
	if req.RevalidateFreq != nil && *req.RevalidateFreq > opRevalMaxSec {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_reval_freq", "detail": "opcache.revalidate_freq must be 0–3600 s"})
		return
	}

	// The agent forces JIT off while the file cache is on; refuse a JIT the
	// pool would never get, before anything is written.
	if req.JitEnabled != nil && *req.JitEnabled {
		on, err := h.fileCacheOn(c, pool.ID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
			return
		}
		if on {
			c.JSON(http.StatusBadRequest, gin.H{
				"error":  "jit_conflicts_with_file_cache",
				"detail": "Your administrator turned on the OPcache file cache for this PHP version; JIT stays off while it is on.",
			})
			return
		}
	}

	// Map struct → directive rows (upsert on set, delete on unset).
	// JIT: two controls, three directives. Enabled → opcache.jit=tracing (+
	// buffer); disabled → opcache.jit=off and the buffer override is dropped.
	jit := opcacheJitOff
	if req.JitEnabled != nil && *req.JitEnabled {
		jit = opcacheJitOn
	}
	type opcacheRow struct {
		dir         string
		set         bool
		value, kind string
	}
	rows := []opcacheRow{
		{dirOpcacheEnable, req.Enable != nil, onOff(req.Enable), "flag"},
		{dirOpcacheValidateTS, req.ValidateTimestamps != nil, onOff(req.ValidateTimestamps), "flag"},
		{dirOpcacheMemory, req.MemoryConsumptionMB != nil, u32str(req.MemoryConsumptionMB), "value"},
		{dirOpcacheMaxFiles, req.MaxAcceleratedFiles != nil, u32str(req.MaxAcceleratedFiles), "value"},
		{dirOpcacheRevalFreq, req.RevalidateFreq != nil, u32str(req.RevalidateFreq), "value"},
		{dirOpcacheJit, req.JitEnabled != nil, jit, "value"},
		{dirOpcacheJitBufferSize, req.JitBufferSizeMB != nil, u32str(req.JitBufferSizeMB) + "M", "value"},
	}
	// The agent's checks, before anything is written (GH #2698): a refused
	// row must not leave the others half saved.
	for i := range rows {
		if !rows[i].set {
			continue
		}
		kind, value, problem := phppoolops.ValidIniOverride(rows[i].dir, rows[i].kind, rows[i].value)
		if problem != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_value", "detail": problem})
			return
		}
		rows[i].kind, rows[i].value = kind, value
	}
	// Only the tenant layer is written: a field not sent drops the tenant's own
	// row, never an administrator row (GH #2964).
	ctx := c.Request.Context()
	okAll := true
	for _, row := range rows {
		if row.set {
			okAll = h.cfg.PHPPoolTenantOpcache.Upsert(ctx, pool.ID, row.dir, row.value, row.kind) == nil && okAll
		} else {
			okAll = h.cfg.PHPPoolTenantOpcache.Delete(ctx, pool.ID, row.dir) == nil && okAll
		}
	}
	if !okAll {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "override_write_failed"})
		return
	}

	// Apply the pool (renders the overrides + reloads) SYNCHRONOUSLY so the
	// conf is on disk before the restart below re-reads it.
	pool.Status = "pending"
	_ = h.cfg.PHPPools.Update(c.Request.Context(), pool)
	reconcilePHPPoolViaAgent(h.cfg.Agent, h.cfg.Users, h.cfg.PHPPoolIniOverrides, h.cfg.LimitOverrides, h.cfg.PHPPools, h.cfg.Packages, h.cfg.Domains, *pool)
	if fresh, err := h.cfg.PHPPools.FindByID(c.Request.Context(), pool.ID); err == nil && fresh != nil && fresh.Status == "error" {
		detail := ""
		if fresh.LastError != nil {
			detail = *fresh.LastError
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "pool_apply_failed", "detail": detail})
		return
	}

	// Restart the master so OPcache SHM / JIT changes take effect (a graceful
	// reload would keep the old SHM). Reuses the item-10 reset verb.
	username := ""
	if user.Username != nil {
		username = *user.Username
	}
	isDefault := true
	if list, err := h.cfg.PHPPools.ListByUserID(c.Request.Context(), user.ID); err == nil && len(list) > 0 {
		isDefault = list[0].ID == pool.ID
	}
	slug := models.PoolSlug(username, pool.PHPVersion, isDefault)
	c.Set("audit_target", "php_opcache:"+slug)
	if _, err := h.cfg.Agent.Call(c.Request.Context(), "php.opcache.reset", map[string]any{
		"username": username, "slug": slug,
	}); err != nil {
		respondAgentErr(c, "opcache_restart_failed", err)
		return
	}
	c.JSON(http.StatusOK, h.readOpcache(c, pool))
}

// fileCacheOn reports whether an admin turned on the pool's OPcache file cache.
func (h *phpUserTuningHandler) fileCacheOn(c *gin.Context, poolID string) (bool, error) {
	rows, err := h.cfg.PHPPoolIniOverrides.ListByPool(c.Request.Context(), poolID)
	if err != nil {
		return false, err
	}
	for i := range rows {
		if rows[i].Directive == phppoolops.DirectiveOpcacheFileCache && strings.EqualFold(rows[i].Value, "on") {
			return true, nil
		}
	}
	return false, nil
}

func boolPtr(b bool) *bool { return &b }

// onOff renders a php_admin_flag value. The agent requires lowercase
// "on"/"off" (php_pool_apply.go rejects anything else).
func onOff(b *bool) string {
	if b != nil && *b {
		return "on"
	}
	return "off"
}
func u32str(v *uint32) string {
	if v == nil {
		return "0"
	}
	return strconv.FormatUint(uint64(*v), 10)
}
func uint32PtrFromStr(s string) *uint32 {
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return nil
	}
	v := uint32(n)
	return &v
}
