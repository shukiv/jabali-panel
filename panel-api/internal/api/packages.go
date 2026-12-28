package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/packageops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// PackageReconciler is the narrow surface the update handler needs from
// the reconciler — just the per-user SSH-keys re-run that translates
// the package's ssh_enabled flag into jabali-sftp group membership.
// Defined here so tests can supply a fake without pulling in the full
// reconciler.
type PackageReconciler interface {
	ReconcileSSHKeysForUser(ctx context.Context, userID string) error
	// ReapplyPHPPoolForUser re-renders the user's PHP pool so a package's
	// php_exec_enabled change (GH #402) takes effect without waiting for the
	// periodic sweep.
	ReapplyPHPPoolForUser(ctx context.Context, userID string) error
	// ReconcileWebmailVhosts re-runs the whole webmail vhost sweep so a
	// package's webmail_enabled change (GH #1628) takes effect without waiting
	// for the periodic sweep. Whole-sweep (not per-user) because the pass owns
	// sweep-global side effects — the AppSec webmail allowlist and the
	// jabali-webmail daemon lifecycle.
	ReconcileWebmailVhosts(ctx context.Context)
}

// PackageHandlerConfig plugs the hosting-package CRUD handlers into the router.
type PackageHandlerConfig struct {
	Repo repository.PackageRepository
	// Users + Reconciler enable the post-update fan-out: when an admin
	// flips a package field that affects per-user or per-domain state
	// (ssh_enabled, php_exec_enabled, webmail_enabled today), the handler
	// triggers the matching reconciler so changes apply without waiting up
	// to a minute for the periodic sweep — and without forcing the operator
	// to re-save every user. Both nil-safe.
	Users      repository.UserRepository
	Reconciler PackageReconciler
	Log        *slog.Logger
}

const (
	defaultPackagesPageSize = 20
	maxPackagesPageSize     = 200
)

// RegisterPackageRoutes mounts /packages* under g (admin-only).
func RegisterPackageRoutes(g *gin.RouterGroup, cfg PackageHandlerConfig) {
	h := &packageHandler{cfg: cfg}

	pkgs := g.Group("/packages", middleware.RequireAdmin())
	pkgs.GET("", h.list)
	pkgs.POST("", h.create)
	pkgs.GET("/:id", h.get)
	pkgs.PATCH("/:id", h.update)
	pkgs.DELETE("/:id", h.delete)
}

type packageHandler struct{ cfg PackageHandlerConfig }

// ---- request / response ----

type createPackageRequest struct {
	Name        string `json:"name"               binding:"required"`
	DiskQuotaMB uint32 `json:"disk_quota_mb"`
	// M18 resource limits. Zero = unlimited on every field.
	CPUQuotaPercent  uint32 `json:"cpu_quota_percent"`
	MemoryLimitMB    uint32 `json:"memory_limit_mb"`
	IOReadMbps       uint32 `json:"io_read_mbps"`
	IOWriteMbps      uint32 `json:"io_write_mbps"`
	MaxTasks         uint32 `json:"max_tasks"`
	BandwidthQuotaMB uint32 `json:"bandwidth_quota_mb"`
	MaxDomains       uint32 `json:"max_domains"`
	MaxEmailAccounts uint32 `json:"max_email_accounts"`
	MaxDatabases     uint32 `json:"max_databases"`
	MaxDatabaseUsers uint32 `json:"max_database_users"`
	MaxDockerApps    uint32 `json:"max_docker_apps"`
	MaxPythonApps    uint32 `json:"max_python_apps"`
	MaxFTPAccounts   uint32 `json:"max_ftp_accounts"`
	// MaxBackgroundWorkers (GH #2878) is a pointer: an omitted field gets
	// the default 10, a sent 0 is kept (no workers). At most 100.
	MaxBackgroundWorkers *uint32 `json:"max_background_workers"`
	// Tenant backup limits (GH #454). 0 = backups not included on this plan.
	MaxBackups uint32 `json:"max_backups"`
	// MaxBackupSchedules, BackupRetentionPolicy, RedisKeysPerCall,
	// FpmMaxChildrenCap, FpmWorkerMemMb and FpmVersionDefaults are pointers: an
	// omitted field gets the new-package default
	// (models.ApplyNewPackageDefaults), a sent 0 or "" is kept as sent.
	MaxBackupSchedules            *uint32 `json:"max_backup_schedules"`
	ScheduledBackupsEnabled       bool    `json:"scheduled_backups_enabled"`
	AllowedBackupDestinationKinds string  `json:"allowed_backup_destination_kinds"`
	// TenantBackupDestinationKinds (GH #2907): CSV of sftp, s3 a tenant may add.
	TenantBackupDestinationKinds string  `json:"tenant_backup_destination_kinds"`
	BackupRetentionPolicy        *string `json:"backup_retention_policy"`
	SSHEnabled                   bool    `json:"ssh_enabled"`
	CGIEnabled                   bool    `json:"cgi_enabled"`
	PHPExecEnabled               bool    `json:"php_exec_enabled"`
	// PHPDisabledFunctions (GH #1701): the package's disable_functions list.
	// nil = the lockdown default (or none, when php_exec_enabled is set). Wins
	// over php_exec_enabled when both are sent.
	PHPDisabledFunctions *string `json:"php_disabled_functions"`
	// Per-package egress allowances (GH #1798). Plain bools default false =
	// DENY. EgressSSHOutCIDRs is a JSON array of CIDRs ('' = anywhere).
	EgressSSHOut      bool   `json:"egress_ssh_out"`
	EgressSSHOutCIDRs string `json:"egress_ssh_out_cidrs"`
	EgressICMP        bool   `json:"egress_icmp"`
	// WebmailEnabled (GH #1628) is a pointer, unlike the plain-bool toggles
	// above, because webmail defaults ON: a nil (field omitted by the client)
	// must mean "use the ON default", which a plain bool can't express.
	WebmailEnabled *bool `json:"webmail_enabled"`
	// WebsiteSendsEmail (GH #2056): a new package starts with it off, so an
	// omitted field means off.
	WebsiteSendsEmail bool `json:"website_sends_email"`
	// ComposerEnabled (GH #2276): off unless asked, like WebsiteSendsEmail.
	ComposerEnabled bool `json:"composer_enabled"`
	// GitDeployEnabled (GH #2277): off unless asked, like ComposerEnabled.
	GitDeployEnabled bool `json:"git_deploy_enabled"`
	// WebmailBrandingEnabled (GH #2502): off unless asked, like GitDeployEnabled.
	WebmailBrandingEnabled bool `json:"webmail_branding_enabled"`
	// RedisKeysPerCall (GH #2165) is a pointer so an omitted field gets the
	// default (500) while an explicit 0 is refused, not taken as "unlimited".
	RedisKeysPerCall  *int    `json:"redis_keys_per_call"`
	FpmMaxChildrenCap *uint32 `json:"fpm_max_children_cap"`
	// FpmSiteMaxChildren (GH #2680): 0 = the default rule, else 1..the cap.
	FpmSiteMaxChildren uint32  `json:"fpm_site_max_children"`
	FpmWorkerMemMb     *uint32 `json:"fpm_worker_mem_mb"`
	FpmUserCanEdit     bool    `json:"fpm_user_can_edit"`
	FpmAdvancedMode    bool    `json:"fpm_advanced_mode"`
	FpmVersionDefaults *string `json:"fpm_version_defaults"`
	DockerAppSlugs     string  `json:"docker_app_slugs"`
	// PHPSettingsPolicy (GH #1701): JSON object of php.ini directive -> level
	// ('' = every directive at its default). See models.PHPSettingCatalog.
	PHPSettingsPolicy string `json:"php_settings_policy"`
	// M13: nspawn image pin (empty = use server default).
	NspawnImageVersion string `json:"nspawn_image_version"`
}

type updatePackageRequest struct {
	Name             *string `json:"name"`
	DiskQuotaMB      *uint32 `json:"disk_quota_mb"`
	CPUQuotaPercent  *uint32 `json:"cpu_quota_percent"`
	MemoryLimitMB    *uint32 `json:"memory_limit_mb"`
	IOReadMbps       *uint32 `json:"io_read_mbps"`
	IOWriteMbps      *uint32 `json:"io_write_mbps"`
	MaxTasks         *uint32 `json:"max_tasks"`
	BandwidthQuotaMB *uint32 `json:"bandwidth_quota_mb"`
	MaxDomains       *uint32 `json:"max_domains"`
	MaxEmailAccounts *uint32 `json:"max_email_accounts"`
	MaxDatabases     *uint32 `json:"max_databases"`
	MaxDatabaseUsers *uint32 `json:"max_database_users"`
	MaxDockerApps    *uint32 `json:"max_docker_apps"`
	MaxPythonApps    *uint32 `json:"max_python_apps"`
	MaxFTPAccounts   *uint32 `json:"max_ftp_accounts"`
	// GH #2878: nil keeps the stored value.
	MaxBackgroundWorkers *uint32 `json:"max_background_workers"`
	// Tenant backup limits (GH #454).
	MaxBackups                    *uint32 `json:"max_backups"`
	MaxBackupSchedules            *uint32 `json:"max_backup_schedules"`
	ScheduledBackupsEnabled       *bool   `json:"scheduled_backups_enabled"`
	AllowedBackupDestinationKinds *string `json:"allowed_backup_destination_kinds"`
	// GH #2907: nil keeps the stored value.
	TenantBackupDestinationKinds *string `json:"tenant_backup_destination_kinds"`
	BackupRetentionPolicy        *string `json:"backup_retention_policy"`
	SSHEnabled                   *bool   `json:"ssh_enabled"`
	CGIEnabled                   *bool   `json:"cgi_enabled"`
	PHPExecEnabled               *bool   `json:"php_exec_enabled"`
	// PHPDisabledFunctions (GH #1701): a string sets the list, null resets it
	// to the lockdown default, and omitting it leaves it unchanged. Raw JSON
	// so null and omitted stay apart. Wins over php_exec_enabled.
	PHPDisabledFunctions json.RawMessage `json:"php_disabled_functions"`
	// Per-package egress allowances (GH #1798).
	EgressSSHOut       *bool   `json:"egress_ssh_out"`
	EgressSSHOutCIDRs  *string `json:"egress_ssh_out_cidrs"`
	EgressICMP         *bool   `json:"egress_icmp"`
	WebmailEnabled     *bool   `json:"webmail_enabled"`     // GH #1628
	WebsiteSendsEmail  *bool   `json:"website_sends_email"` // GH #2056
	ComposerEnabled    *bool   `json:"composer_enabled"`    // GH #2276
	GitDeployEnabled   *bool   `json:"git_deploy_enabled"`  // GH #2277
	RedisKeysPerCall   *int    `json:"redis_keys_per_call"` // GH #2165
	FpmMaxChildrenCap  *uint32 `json:"fpm_max_children_cap"`
	FpmSiteMaxChildren *uint32 `json:"fpm_site_max_children"` // GH #2680
	FpmWorkerMemMb     *uint32 `json:"fpm_worker_mem_mb"`
	FpmUserCanEdit     *bool   `json:"fpm_user_can_edit"`
	FpmAdvancedMode    *bool   `json:"fpm_advanced_mode"`
	FpmVersionDefaults *string `json:"fpm_version_defaults"`
	DockerAppSlugs     *string `json:"docker_app_slugs"`
	PHPSettingsPolicy  *string `json:"php_settings_policy"` // GH #1701
	NspawnImageVersion *string `json:"nspawn_image_version"`

	WebmailBrandingEnabled *bool `json:"webmail_branding_enabled"` // GH #2502
}

// fpmCapErrorCode is the error code for a package fpm_max_children_cap outside
// 1..phpPoolAdminMaxChildrenCap, or "" when it is in range. 0 is refused: the
// tenant pool clamp skips a cap of 0, so 0 would mean no package cap.
func fpmCapErrorCode(v uint32) string {
	switch {
	case v == 0:
		return "fpm_cap_too_low"
	case v > phpPoolAdminMaxChildrenCap:
		return "fpm_cap_too_high"
	}
	return ""
}

// ---- handlers ----

func (h *packageHandler) list(c *gin.Context) {
	page, pageSize, opts := parseListOptions(c, defaultPackagesPageSize, maxPackagesPageSize)

	// Admin packages only. A reseller's own packages are shown read-only on
	// the reseller's card, never in the admin's list or pickers.
	pkgs, total, err := h.cfg.Repo.ListAdmin(c.Request.Context(), opts)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"data":      pkgs,
		"total":     total,
		"page":      page,
		"page_size": pageSize,
	})
}

func badMaxBackgroundWorkers(c *gin.Context) {
	c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_max_background_workers", "detail": fmt.Sprintf("max_background_workers must be 0 to %d", models.MaxBackgroundWorkersLimit)})
}

func (h *packageHandler) create(c *gin.Context) {
	var req createPackageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "validation_failed", "detail": err.Error()})
		return
	}

	now := time.Now().UTC()
	// The six fields with a new-package default: a sent value is kept, 0 and
	// "" included, and an omitted field gets the default.
	var d models.HostingPackage
	set := models.PackageFieldsSet{
		MaxBackupSchedules:    req.MaxBackupSchedules != nil,
		FpmMaxChildrenCap:     req.FpmMaxChildrenCap != nil,
		FpmWorkerMemMb:        req.FpmWorkerMemMb != nil,
		RedisKeysPerCall:      req.RedisKeysPerCall != nil,
		BackupRetentionPolicy: req.BackupRetentionPolicy != nil,
		FpmVersionDefaults:    req.FpmVersionDefaults != nil,
		MaxBackgroundWorkers:  req.MaxBackgroundWorkers != nil,
	}
	if set.MaxBackgroundWorkers {
		if *req.MaxBackgroundWorkers > models.MaxBackgroundWorkersLimit {
			badMaxBackgroundWorkers(c)
			return
		}
		d.MaxBackgroundWorkers = *req.MaxBackgroundWorkers
	}
	if set.MaxBackupSchedules {
		d.MaxBackupSchedules = *req.MaxBackupSchedules
	}
	if set.FpmMaxChildrenCap {
		d.FpmMaxChildrenCap = *req.FpmMaxChildrenCap
	}
	if set.FpmWorkerMemMb {
		d.FpmWorkerMemMb = *req.FpmWorkerMemMb
	}
	if set.RedisKeysPerCall { // GH #2165; packageops.Validate bounds it
		d.RedisKeysPerCall = *req.RedisKeysPerCall
	}
	if set.BackupRetentionPolicy {
		d.BackupRetentionPolicy = *req.BackupRetentionPolicy
	}
	if set.FpmVersionDefaults {
		d.FpmVersionDefaults = *req.FpmVersionDefaults
	}
	models.ApplyNewPackageDefaults(&d, set)
	// GH #339 phase 2: FPM policy validation.
	if code := fpmCapErrorCode(d.FpmMaxChildrenCap); code != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": code, "detail": fmt.Sprintf("fpm_max_children_cap must be 1 to %d", phpPoolAdminMaxChildrenCap)})
		return
	}
	if err := packageops.ValidateFpmSiteMaxChildren(req.FpmSiteMaxChildren, d.FpmMaxChildrenCap); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "fpm_site_max_children_out_of_range", "detail": err.Error()})
		return
	}
	if req.FpmAdvancedMode {
		req.FpmUserCanEdit = true // advanced implies can-edit
	}
	// GH #454: validate + canonicalise the allowed backup destination kinds.
	normKinds, nkErr := models.NormalizeBackupKindsCSV(req.AllowedBackupDestinationKinds)
	if nkErr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_backup_kinds", "detail": nkErr.Error()})
		return
	}
	req.AllowedBackupDestinationKinds = normKinds
	// GH #2907: tenant destination kinds (sftp, s3 only).
	normTenantKinds, tkErr := models.NormalizeTenantBackupKindsCSV(req.TenantBackupDestinationKinds)
	if tkErr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_tenant_backup_kinds", "detail": tkErr.Error()})
		return
	}
	req.TenantBackupDestinationKinds = normTenantKinds
	if !models.IsValidBackupRetentionPolicy(d.BackupRetentionPolicy) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_backup_retention_policy", "detail": "must be reject or prune"})
		return
	}
	// GH #1798: validate + canonicalise the outbound-SSH CIDR scope before it
	// reaches the agent's nft renderer (a malformed CIDR would break the ruleset).
	normEgressCIDRs, egressCIDRErr := models.NormalizeEgressSSHOutCIDRs(req.EgressSSHOutCIDRs)
	if egressCIDRErr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_egress_ssh_out_cidrs", "detail": egressCIDRErr.Error()})
		return
	}
	req.EgressSSHOutCIDRs = normEgressCIDRs
	// GH #1701: validate + canonicalise the PHP settings policy.
	normPHPPolicy, phpPolicyErr := models.NormalizePHPSettingsPolicy(req.PHPSettingsPolicy)
	if phpPolicyErr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_php_settings_policy", "detail": phpPolicyErr.Error()})
		return
	}
	// GH #1701: the disabled-functions list. The legacy php_exec_enabled
	// toggle applies only when no list is sent.
	var disabledFns *string
	if req.PHPDisabledFunctions != nil {
		norm, err := models.NormalizePHPDisabledFunctions(*req.PHPDisabledFunctions)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_php_disabled_functions", "detail": err.Error()})
			return
		}
		disabledFns = models.PHPDisabledFunctionsField(norm)
	} else if req.PHPExecEnabled {
		disabledFns = models.SetPHPExecOnList(models.PHPLockdownFunctions, true)
	}
	pkg := &models.HostingPackage{
		ID:               ids.NewULID(),
		Name:             req.Name,
		DiskQuotaMB:      req.DiskQuotaMB,
		CPUQuotaPercent:  req.CPUQuotaPercent,
		MemoryLimitMB:    req.MemoryLimitMB,
		IOReadMbps:       req.IOReadMbps,
		IOWriteMbps:      req.IOWriteMbps,
		MaxTasks:         req.MaxTasks,
		BandwidthQuotaMB: req.BandwidthQuotaMB,
		MaxDomains:       req.MaxDomains,
		MaxEmailAccounts: req.MaxEmailAccounts,
		MaxDatabases:     req.MaxDatabases,
		MaxDatabaseUsers: req.MaxDatabaseUsers,
		MaxDockerApps:    req.MaxDockerApps,
		MaxPythonApps:    req.MaxPythonApps,
		MaxFTPAccounts:   req.MaxFTPAccounts,

		MaxBackgroundWorkers: d.MaxBackgroundWorkers,

		MaxBackups:                    req.MaxBackups,
		MaxBackupSchedules:            d.MaxBackupSchedules,
		ScheduledBackupsEnabled:       req.ScheduledBackupsEnabled,
		AllowedBackupDestinationKinds: req.AllowedBackupDestinationKinds,
		TenantBackupDestinationKinds:  req.TenantBackupDestinationKinds,
		BackupRetentionPolicy:         d.BackupRetentionPolicy,

		SSHEnabled: req.SSHEnabled,
		CGIEnabled: req.CGIEnabled,
		// GH #1798: per-package egress allowances (default false = DENY).
		EgressSSHOut:      req.EgressSSHOut,
		EgressSSHOutCIDRs: req.EgressSSHOutCIDRs,
		EgressICMP:        req.EgressICMP,
		// GH #1628: webmail defaults ON. nil (omitted) or explicit true -> true;
		// only an explicit false turns it off.
		WebmailEnabled:     req.WebmailEnabled == nil || *req.WebmailEnabled,
		WebsiteSendsEmail:  req.WebsiteSendsEmail, // GH #2056: off unless asked
		ComposerEnabled:    req.ComposerEnabled,   // GH #2276: off unless asked
		GitDeployEnabled:   req.GitDeployEnabled,  // GH #2277: off unless asked
		RedisKeysPerCall:   d.RedisKeysPerCall,
		FpmMaxChildrenCap:  d.FpmMaxChildrenCap,
		FpmSiteMaxChildren: req.FpmSiteMaxChildren,
		FpmWorkerMemMb:     d.FpmWorkerMemMb,
		FpmUserCanEdit:     req.FpmUserCanEdit,
		FpmAdvancedMode:    req.FpmAdvancedMode,
		FpmVersionDefaults: d.FpmVersionDefaults,
		DockerAppSlugs:     req.DockerAppSlugs,
		PHPSettingsPolicy:  normPHPPolicy,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	pkg.SetPHPDisabledFunctions(disabledFns)
	pkg.WebmailBrandingEnabled = req.WebmailBrandingEnabled // GH #2502: off unless asked
	if v := strings.TrimSpace(req.NspawnImageVersion); v != "" {
		if !isImageNamePattern(v) {
			c.JSON(http.StatusBadRequest, gin.H{
				"error":  "invalid_nspawn_image_version",
				"detail": "must match [a-z0-9-]+",
			})
			return
		}
		pkg.NspawnImageVersion = &v
	}

	if err := packageops.Validate(pkg); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "validation_failed", "detail": err.Error()})
		return
	}

	if err := h.cfg.Repo.Create(c.Request.Context(), pkg); err != nil {
		if isConflict(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "already_exists", "detail": "package name taken"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	c.JSON(http.StatusCreated, pkg)
}

func (h *packageHandler) get(c *gin.Context) {
	pkg, err := h.cfg.Repo.FindByID(c.Request.Context(), c.Param("id"))
	if err != nil {
		if isNotFound(err) {
			c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	c.JSON(http.StatusOK, pkg)
}

func (h *packageHandler) update(c *gin.Context) {
	pkg, err := h.cfg.Repo.FindByID(c.Request.Context(), c.Param("id"))
	if err != nil {
		if isNotFound(err) {
			c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	if pkg.OwnerResellerID != nil {
		resellerPackageRefused(c)
		return
	}

	var req updatePackageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "validation_failed", "detail": err.Error()})
		return
	}

	// Snapshot the fields whose change requires a per-user reconcile
	// fan-out, so we can compare to the new values once Update returns
	// successfully. Read BEFORE the field copies overwrite pkg.
	prevSSHEnabled := pkg.SSHEnabled
	// GH #1701: compare the effective disabled list, not the flag, so a list
	// edit re-renders the pools as promptly as the old toggle did.
	prevDisabledFns := strings.Join(models.EffectivePHPDisabledFunctions(pkg), ",")
	prevWebmailEnabled := pkg.WebmailEnabled      // GH #1628
	prevSiteMaxChildren := pkg.FpmSiteMaxChildren // GH #2680

	if req.Name != nil {
		pkg.Name = *req.Name
	}
	if req.DiskQuotaMB != nil {
		pkg.DiskQuotaMB = *req.DiskQuotaMB
	}
	if req.CPUQuotaPercent != nil {
		pkg.CPUQuotaPercent = *req.CPUQuotaPercent
	}
	if req.MemoryLimitMB != nil {
		pkg.MemoryLimitMB = *req.MemoryLimitMB
	}
	if req.IOReadMbps != nil {
		pkg.IOReadMbps = *req.IOReadMbps
	}
	if req.IOWriteMbps != nil {
		pkg.IOWriteMbps = *req.IOWriteMbps
	}
	if req.MaxTasks != nil {
		pkg.MaxTasks = *req.MaxTasks
	}
	if req.BandwidthQuotaMB != nil {
		pkg.BandwidthQuotaMB = *req.BandwidthQuotaMB
	}
	if req.MaxDomains != nil {
		pkg.MaxDomains = *req.MaxDomains
	}
	if req.MaxEmailAccounts != nil {
		pkg.MaxEmailAccounts = *req.MaxEmailAccounts
	}
	if req.MaxDatabases != nil {
		pkg.MaxDatabases = *req.MaxDatabases
	}
	if req.MaxDatabaseUsers != nil {
		pkg.MaxDatabaseUsers = *req.MaxDatabaseUsers
	}
	if req.MaxDockerApps != nil {
		pkg.MaxDockerApps = *req.MaxDockerApps
	}
	if req.MaxPythonApps != nil {
		pkg.MaxPythonApps = *req.MaxPythonApps
	}
	if req.MaxFTPAccounts != nil {
		pkg.MaxFTPAccounts = *req.MaxFTPAccounts
	}
	if req.MaxBackgroundWorkers != nil {
		if *req.MaxBackgroundWorkers > models.MaxBackgroundWorkersLimit {
			badMaxBackgroundWorkers(c)
			return
		}
		pkg.MaxBackgroundWorkers = *req.MaxBackgroundWorkers
	}
	if req.MaxBackups != nil {
		pkg.MaxBackups = *req.MaxBackups
	}
	if req.MaxBackupSchedules != nil {
		// 0 is normalised to 1 (single-schedule) at read time via
		// MaxBackupSchedulesOrDefault; store the admin's value verbatim.
		pkg.MaxBackupSchedules = *req.MaxBackupSchedules
	}
	if req.ScheduledBackupsEnabled != nil {
		pkg.ScheduledBackupsEnabled = *req.ScheduledBackupsEnabled
	}
	if req.AllowedBackupDestinationKinds != nil {
		normKinds, nkErr := models.NormalizeBackupKindsCSV(*req.AllowedBackupDestinationKinds)
		if nkErr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_backup_kinds", "detail": nkErr.Error()})
			return
		}
		pkg.AllowedBackupDestinationKinds = normKinds
	}
	if req.TenantBackupDestinationKinds != nil {
		normTK, tkErr := models.NormalizeTenantBackupKindsCSV(*req.TenantBackupDestinationKinds)
		if tkErr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_tenant_backup_kinds", "detail": tkErr.Error()})
			return
		}
		pkg.TenantBackupDestinationKinds = normTK
	}
	if req.BackupRetentionPolicy != nil {
		if !models.IsValidBackupRetentionPolicy(*req.BackupRetentionPolicy) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_backup_retention_policy", "detail": "must be reject or prune"})
			return
		}
		v := *req.BackupRetentionPolicy
		if v == "" {
			v = models.BackupRetentionReject
		}
		pkg.BackupRetentionPolicy = v
	}
	if req.SSHEnabled != nil {
		pkg.SSHEnabled = *req.SSHEnabled
	}
	if req.CGIEnabled != nil {
		pkg.CGIEnabled = *req.CGIEnabled
	}
	if req.WebmailEnabled != nil { // GH #1628
		pkg.WebmailEnabled = *req.WebmailEnabled
	}
	if req.WebsiteSendsEmail != nil { // GH #2056
		pkg.WebsiteSendsEmail = *req.WebsiteSendsEmail
	}
	if req.ComposerEnabled != nil { // GH #2276
		pkg.ComposerEnabled = *req.ComposerEnabled
	}
	if req.GitDeployEnabled != nil { // GH #2277
		pkg.GitDeployEnabled = *req.GitDeployEnabled
	}
	if req.WebmailBrandingEnabled != nil { // GH #2502
		pkg.WebmailBrandingEnabled = *req.WebmailBrandingEnabled
	}
	if req.RedisKeysPerCall != nil { // GH #2165; packageops.Validate bounds it
		pkg.RedisKeysPerCall = *req.RedisKeysPerCall
	}
	if len(req.PHPDisabledFunctions) > 0 { // GH #1701; wins over php_exec_enabled
		if string(bytes.TrimSpace(req.PHPDisabledFunctions)) == "null" {
			pkg.SetPHPDisabledFunctions(nil)
		} else {
			var raw string
			if err := json.Unmarshal(req.PHPDisabledFunctions, &raw); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_php_disabled_functions", "detail": "must be a string or null"})
				return
			}
			norm, err := models.NormalizePHPDisabledFunctions(raw)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_php_disabled_functions", "detail": err.Error()})
				return
			}
			pkg.SetPHPDisabledFunctions(models.PHPDisabledFunctionsField(norm))
		}
	} else if req.PHPExecEnabled != nil {
		pkg.SetPHPDisabledFunctions(models.SetPHPExecOnList(models.EffectivePHPDisabledFunctions(pkg), *req.PHPExecEnabled))
	}
	// GH #1798: per-package egress allowances.
	if req.EgressSSHOut != nil {
		pkg.EgressSSHOut = *req.EgressSSHOut
	}
	if req.EgressICMP != nil {
		pkg.EgressICMP = *req.EgressICMP
	}
	if req.EgressSSHOutCIDRs != nil {
		normCIDRs, cidrErr := models.NormalizeEgressSSHOutCIDRs(*req.EgressSSHOutCIDRs)
		if cidrErr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_egress_ssh_out_cidrs", "detail": cidrErr.Error()})
			return
		}
		pkg.EgressSSHOutCIDRs = normCIDRs
	}
	if req.FpmMaxChildrenCap != nil {
		if code := fpmCapErrorCode(*req.FpmMaxChildrenCap); code != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": code, "detail": fmt.Sprintf("fpm_max_children_cap must be 1 to %d", phpPoolAdminMaxChildrenCap)})
			return
		}
		pkg.FpmMaxChildrenCap = *req.FpmMaxChildrenCap
	}
	if req.FpmSiteMaxChildren != nil {
		pkg.FpmSiteMaxChildren = *req.FpmSiteMaxChildren
	}
	if req.FpmWorkerMemMb != nil {
		pkg.FpmWorkerMemMb = *req.FpmWorkerMemMb
	}
	if req.FpmUserCanEdit != nil {
		pkg.FpmUserCanEdit = *req.FpmUserCanEdit
	}
	if req.FpmAdvancedMode != nil {
		pkg.FpmAdvancedMode = *req.FpmAdvancedMode
	}
	if req.FpmVersionDefaults != nil {
		pkg.FpmVersionDefaults = *req.FpmVersionDefaults
	}
	if pkg.FpmAdvancedMode {
		pkg.FpmUserCanEdit = true // advanced implies can-edit
	}
	if req.DockerAppSlugs != nil {
		pkg.DockerAppSlugs = *req.DockerAppSlugs
	}
	if req.PHPSettingsPolicy != nil { // GH #1701
		norm, err := models.NormalizePHPSettingsPolicy(*req.PHPSettingsPolicy)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_php_settings_policy", "detail": err.Error()})
			return
		}
		pkg.PHPSettingsPolicy = norm
	}
	if req.NspawnImageVersion != nil {
		v := strings.TrimSpace(*req.NspawnImageVersion)
		if v == "" {
			pkg.NspawnImageVersion = nil
		} else {
			if !isImageNamePattern(v) {
				c.JSON(http.StatusBadRequest, gin.H{
					"error":  "invalid_nspawn_image_version",
					"detail": "must match [a-z0-9-]+",
				})
				return
			}
			pkg.NspawnImageVersion = &v
		}
	}
	pkg.UpdatedAt = time.Now().UTC()
	// GH #2680: checked on the merged package, so a lowered account cap that
	// leaves a site value above it is refused with a 400 and a code.
	if err := packageops.ValidateFpmSiteMaxChildren(pkg.FpmSiteMaxChildren, pkg.FpmMaxChildrenCap); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "fpm_site_max_children_out_of_range", "detail": err.Error()})
		return
	}

	if err := packageops.Validate(pkg); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "validation_failed", "detail": err.Error()})
		return
	}

	// One transaction: the base, then every reseller package derived from it
	// (packageops.Resync). The fan-outs below run after it commits.
	derived, err := packageops.UpdateAdminPackage(c.Request.Context(), h.cfg.Repo, pkg)
	if err != nil {
		if errors.Is(err, repository.ErrResellerPackage) {
			resellerPackageRefused(c)
			return
		}
		if isNotFound(err) {
			c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
			return
		}
		if isConflict(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "already_exists", "detail": "package name taken"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	// The audit row lists each re-synced reseller package by name with its
	// changed columns (names only, never ids).
	if len(derived) > 0 {
		resynced := make([]map[string]any, 0, len(derived))
		for _, d := range derived {
			resynced = append(resynced, map[string]any{"name": d.Name, "changed": d.Columns})
		}
		ginctx.SetAuditMeta(c, map[string]any{"package": pkg.Name, "resynced_reseller_packages": resynced})
	}

	// Fan out to every user on this package whenever ssh_enabled flipped.
	// Done in a detached goroutine + fresh background context so the
	// admin response isn't blocked by per-user agent calls (each user
	// triggers an ssh.user.{join,leave}_sftp_group + authorized_keys
	// rewrite). The 60s reconciler sweep is the safety net; this just
	// makes the change feel immediate.
	if req.SSHEnabled != nil && *req.SSHEnabled != prevSSHEnabled {
		h.fanOutSSHReconcile(pkg.ID)
	}
	// GH #402 / GH #1701: re-render every pool on this package when its
	// effective disabled-functions list changed (the php_exec_enabled toggle
	// or a list edit), so the change applies without waiting for the periodic
	// sweep.
	// GH #2680: the per-site cap is part of every user's pool, so it re-renders
	// them too (one fan-out for both changes).
	if strings.Join(models.EffectivePHPDisabledFunctions(pkg), ",") != prevDisabledFns || pkg.FpmSiteMaxChildren != prevSiteMaxChildren {
		h.fanOutPHPPoolReapply(pkg.ID)
	}
	// GH #1628: re-run the webmail vhost sweep when webmail_enabled flipped, so
	// the entitlement change applies without waiting for the periodic sweep.
	webmailChanged := req.WebmailEnabled != nil && *req.WebmailEnabled != prevWebmailEnabled
	// The same fan-outs for each re-synced reseller package, decided from its
	// changed columns: its users are on its own package id, so the fan-outs
	// above do not reach them.
	for _, d := range derived {
		ssh, phpPools, webmail := packageops.DerivedFanOut(d.Columns)
		if ssh {
			h.fanOutSSHReconcile(d.ID)
		}
		if phpPools {
			h.fanOutPHPPoolReapply(d.ID)
		}
		webmailChanged = webmailChanged || webmail
	}
	// One sweep for the base and its derived packages together.
	if webmailChanged {
		h.kickWebmailReconcile()
	}

	c.JSON(http.StatusOK, pkg)
}

// kickWebmailReconcile runs the whole webmail vhost sweep once in a detached
// goroutine so a package's webmail_enabled flip (GH #1628) applies without
// waiting for the periodic sweep. Unlike fanOutSSHReconcile this is NOT
// per-user: the webmail pass owns sweep-global side effects (the AppSec
// webmail-allowlist file and the jabali-webmail daemon lifecycle) that a
// per-user reconcile can't reproduce. Errors are logged inside the sweep —
// the admin already has their 200 and the periodic sweep is the safety net.
func (h *packageHandler) kickWebmailReconcile() {
	if h.cfg.Reconciler == nil {
		return
	}
	rec := h.cfg.Reconciler
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		rec.ReconcileWebmailVhosts(ctx)
	}()
}

// fanOutSSHReconcile reconciles every user on the given package in a
// detached goroutine. Bounded list size (10k) matches the periodic
// sweep — anyone with > 10k users on a single package has bigger
// problems than this fan-out missing a tail.
//
// Errors are logged, never returned: the admin already got their 200,
// and the periodic sweep will catch any user we couldn't reach.
func (h *packageHandler) fanOutSSHReconcile(packageID string) {
	fanOutSSHReconcileForPackage(h.cfg.Users, h.cfg.Reconciler, h.cfg.Log, packageID)
}

// fanOutSSHReconcileForPackage is the fan-out itself, shared with the
// reseller's own package update. A nil users or rec does nothing.
func fanOutSSHReconcileForPackage(users repository.UserRepository, rec PackageReconciler, log *slog.Logger, packageID string) {
	if users == nil || rec == nil {
		return
	}
	if log == nil {
		log = slog.Default()
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		all, _, err := users.List(ctx, repository.ListOptions{Limit: 10000})
		if err != nil {
			log.Warn("package update: list users for ssh reconcile", "package_id", packageID, "err", err)
			return
		}
		count := 0
		for i := range all {
			u := &all[i]
			if u.PackageID == nil || *u.PackageID != packageID {
				continue
			}
			perCtx, perCancel := context.WithTimeout(ctx, 30*time.Second)
			if err := rec.ReconcileSSHKeysForUser(perCtx, u.ID); err != nil {
				log.Warn("package update: ssh reconcile user", "package_id", packageID, "user_id", u.ID, "err", err)
			} else {
				count++
			}
			perCancel()
		}
		log.Info("package update: ssh reconcile fan-out complete", "package_id", packageID, "users", count)
	}()
}

// fanOutPHPPoolReapply re-renders every pool on the given package in a
// detached goroutine (GH #402). Same shape + bounds as fanOutSSHReconcile;
// errors logged, never returned. The periodic sweep is the safety net.
func (h *packageHandler) fanOutPHPPoolReapply(packageID string) {
	if h.cfg.Users == nil || h.cfg.Reconciler == nil {
		return
	}
	users := h.cfg.Users
	rec := h.cfg.Reconciler
	log := h.cfg.Log
	if log == nil {
		log = slog.Default()
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		all, _, err := users.List(ctx, repository.ListOptions{Limit: 10000})
		if err != nil {
			log.Warn("package update: list users for php pool reapply", "package_id", packageID, "err", err)
			return
		}
		count := 0
		for i := range all {
			u := &all[i]
			if u.PackageID == nil || *u.PackageID != packageID {
				continue
			}
			perCtx, perCancel := context.WithTimeout(ctx, 30*time.Second)
			if err := rec.ReapplyPHPPoolForUser(perCtx, u.ID); err != nil {
				log.Warn("package update: php pool reapply user", "package_id", packageID, "user_id", u.ID, "err", err)
			} else {
				count++
			}
			perCancel()
		}
		log.Info("package update: php pool reapply fan-out complete", "package_id", packageID, "users", count)
	}()
}

// resellerPackageRefused answers an admin write on a reseller's own package:
// the reseller's routes are its one write path.
func resellerPackageRefused(c *gin.Context) {
	c.JSON(http.StatusConflict, gin.H{"error": "reseller_package", "detail": "this package belongs to a reseller; the admin cannot change or delete it here"})
}

func (h *packageHandler) delete(c *gin.Context) {
	if err := h.cfg.Repo.Delete(c.Request.Context(), c.Param("id")); err != nil {
		if isNotFound(err) {
			c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
			return
		}
		if errors.Is(err, repository.ErrResellerPackage) {
			resellerPackageRefused(c)
			return
		}
		var hasDerived *repository.PackageHasDerivedError
		if errors.As(err, &hasDerived) {
			c.JSON(http.StatusConflict, gin.H{"error": "package_has_derived", "detail": hasDerived.Error()})
			return
		}
		var inUse *repository.PackageInUseError
		if errors.As(err, &inUse) {
			c.JSON(http.StatusConflict, gin.H{"error": "package_in_use", "detail": inUse.Error(), "users": inUse.Users})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	c.Status(http.StatusNoContent)
}

func isConflict(err error) bool {
	return errors.Is(err, repository.ErrConflict)
}

func isNotFound(err error) bool {
	return errors.Is(err, repository.ErrNotFound)
}
