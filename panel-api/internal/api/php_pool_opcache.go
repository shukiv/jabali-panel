package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
)

// OPcache / JIT controls (GH #1332). Per-pool = per (user, PHP version): a
// pool's OPcache SHM is shared by every domain the user runs on that version,
// so these settings are version-scoped, exactly like the Performance tuning.
// Stored as php_pool_ini_overrides, which the agent applies via php.pool.apply
// — no new pool columns. The agent renders enable / validate_timestamps /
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

// opcacheSettings is the curated, nullable view. A nil field means "no
// override — use the server default"; the UI shows the default as a placeholder
// (the item-5 preset-transparency lesson: distinguish set from default).
type opcacheSettings struct {
	PHPVersion          string  `json:"php_version"`
	Enable              *bool   `json:"enable"`
	ValidateTimestamps  *bool   `json:"validate_timestamps"`
	MemoryConsumptionMB *uint32 `json:"memory_consumption_mb"`
	MaxAcceleratedFiles *uint32 `json:"max_accelerated_files"`
	RevalidateFreq      *uint32 `json:"revalidate_freq"`
	JitEnabled          *bool   `json:"jit_enabled"`
	JitBufferSizeMB     *uint32 `json:"jit_buffer_size_mb"`
	// FileCache is the administrator's OPcache file cache switch. Read-only
	// here: setOpcacheRequest has no such field.
	FileCache *bool `json:"file_cache"`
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

func (h *phpUserTuningHandler) readOpcache(c *gin.Context, pool *models.PHPPool) opcacheSettings {
	s := opcacheSettings{PHPVersion: pool.PHPVersion}
	rows, err := h.cfg.PHPPoolIniOverrides.ListByPool(c.Request.Context(), pool.ID)
	if err != nil {
		return s
	}
	for i := range rows {
		switch rows[i].Directive {
		case dirOpcacheEnable:
			s.Enable = boolPtr(strings.EqualFold(rows[i].Value, "on"))
		case dirOpcacheValidateTS:
			s.ValidateTimestamps = boolPtr(strings.EqualFold(rows[i].Value, "on"))
		case dirOpcacheMemory:
			// An administrator may have saved it as "<N>M" → report N.
			s.MemoryConsumptionMB = uint32PtrFromStr(strings.TrimRight(rows[i].Value, "Mm"))
		case dirOpcacheMaxFiles:
			s.MaxAcceleratedFiles = uint32PtrFromStr(rows[i].Value)
		case dirOpcacheRevalFreq:
			s.RevalidateFreq = uint32PtrFromStr(rows[i].Value)
		case dirOpcacheJit:
			s.JitEnabled = boolPtr(rows[i].Value != opcacheJitOff && rows[i].Value != "")
		case dirOpcacheJitBufferSize:
			// stored as "<N>M" → report N.
			v := rows[i].Value
			if len(v) > 0 && (v[len(v)-1] == 'M' || v[len(v)-1] == 'm') {
				v = v[:len(v)-1]
			}
			s.JitBufferSizeMB = uint32PtrFromStr(v)
		case phppoolops.DirectiveOpcacheFileCache:
			s.FileCache = boolPtr(strings.EqualFold(rows[i].Value, "on"))
		}
	}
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

// setOpcache validates+clamps, writes the override rows (or deletes them when a
// field is unset → server default), re-applies the pool, and restarts its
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
	if req.MemoryConsumptionMB != nil && (*req.MemoryConsumptionMB < opMemoryMinMB || *req.MemoryConsumptionMB > opMemoryMaxMB) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_memory", "detail": "opcache.memory_consumption must be 8–512 MB"})
		return
	}
	if req.MaxAcceleratedFiles != nil && (*req.MaxAcceleratedFiles < opFilesMin || *req.MaxAcceleratedFiles > opFilesMax) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_max_files", "detail": "opcache.max_accelerated_files must be 100–1000000"})
		return
	}
	if req.RevalidateFreq != nil && *req.RevalidateFreq > opRevalMaxSec {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_reval_freq", "detail": "opcache.revalidate_freq must be 0–3600 s"})
		return
	}
	if req.JitBufferSizeMB != nil && (*req.JitBufferSizeMB < opJitBufMinMB || *req.JitBufferSizeMB > opJitBufMaxMB) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_jit_buffer", "detail": "opcache.jit_buffer_size must be 8–256 MB"})
		return
	}

	pool, ok := h.userPool(c, user.ID, req.PHPVersion)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "pool_not_found"})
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
	okAll := true
	for _, row := range rows {
		if row.set {
			okAll = h.upsertOverride(c, pool.ID, row.dir, row.value, row.kind) == nil && okAll
		} else {
			okAll = h.deleteOverride(c, pool.ID, row.dir) == nil && okAll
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

// upsertOverride writes (or replaces) one directive override on a pool.
func (h *phpUserTuningHandler) upsertOverride(c *gin.Context, poolID, directive, value, kind string) error {
	ctx := c.Request.Context()
	rows, err := h.cfg.PHPPoolIniOverrides.ListByPool(ctx, poolID)
	if err != nil {
		return err
	}
	for i := range rows {
		if rows[i].Directive == directive {
			rows[i].Value = value
			rows[i].Kind = kind
			return h.cfg.PHPPoolIniOverrides.Update(ctx, &rows[i])
		}
	}
	return h.cfg.PHPPoolIniOverrides.Create(ctx, &models.PHPPoolIniOverride{
		ID: ids.NewULID(), PoolID: poolID, Directive: directive, Value: value, Kind: kind,
	})
}

// deleteOverride removes a directive override (→ server default). No-op if absent.
func (h *phpUserTuningHandler) deleteOverride(c *gin.Context, poolID, directive string) error {
	ctx := c.Request.Context()
	rows, err := h.cfg.PHPPoolIniOverrides.ListByPool(ctx, poolID)
	if err != nil {
		return err
	}
	for i := range rows {
		if rows[i].Directive == directive {
			return h.cfg.PHPPoolIniOverrides.Delete(ctx, rows[i].ID)
		}
	}
	return nil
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
