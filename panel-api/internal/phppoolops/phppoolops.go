// Package phppoolops owns the PHP-FPM pool lifecycle logic that the HTTP
// handlers (internal/api) and the operator CLI (cmd/server) both drive:
// the create-side resource caps + FPM dynamic-mode tuning validation, and the
// agent php.pool.apply reconcile.
//
// JAB-360: before this package the CLI carried a hand-copied reconcile
// (cmd/server reconcilePHPPoolCLI) that had already drifted from the HTTP one —
// it omitted the versioned slug/additive (GH #329), the fuller pm.* set, the
// slowlog timeout, extra extensions and Xdebug. A CLI ini mutation on a
// non-default (per-version) pool therefore applied to the user's DEFAULT
// socket. Making both adapters call one module removes the drift by
// construction, and the caps validator closes the parallel gap where CLI
// `create` wrote pm_max_children with no cap and no dynamic-mode constraint.
package phppoolops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/phpinidirectives"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Resource caps (GH #339 security): pm_max_children + idle timeout are
// tenant-settable, so they MUST be bounded — an unbounded value is a
// resource-exhaustion DoS on the shared host.
const (
	UserMaxChildrenCap  = 100
	AdminMaxChildrenCap = 2000
	MaxIdleTimeoutSec   = 86400
	MaxRequestsCap      = 100000 // worker recycle bound (0 = disabled)
	MaxTerminateSec     = 3600   // request_terminate_timeout ceiling (0 = disabled)

	defaultMaxChildren = 20
	defaultIdleTimeout = 60
)

// ClampToPackageCap bounds pm_max_children (and dependent spare/start servers)
// to a hosting package's fpm_max_children_cap, then re-runs the FPM dynamic
// constraint via ResolvePMTuning. Load-bearing safety for the L1/L2 user tiers
// (GH #339 phase 2): whatever a non-admin produces can never exceed the cap.
// Callers pass models.EffectiveFpmMaxChildrenCap, never the raw column: 0 means no package.
func ClampToPackageCap(cap uint32, mode string, maxChildren, start, minSpare, maxSpare, maxReq, terminate *uint32) (string, bool) {
	if cap > 0 && *maxChildren > cap {
		*maxChildren = cap
	}
	if *start > *maxChildren {
		*start = *maxChildren
	}
	if *maxSpare > *maxChildren {
		*maxSpare = *maxChildren
	}
	return ResolvePMTuning(mode, *maxChildren, start, minSpare, maxSpare, maxReq, terminate)
}

// ResolvePMTuning applies defaults, caps, and the FPM dynamic-mode constraint
// (min_spare <= start <= max_spare <= max_children) to the extended pm.* fields
// (GH #339). It MUTATES the pointed-to values (fills dynamic defaults clamped to
// max_children) and returns a client error + false when invalid. start/spare are
// ignored by FPM outside dynamic mode, so they are only constrained there.
func ResolvePMTuning(mode string, maxChildren uint32, start, minSpare, maxSpare, maxReq, terminate *uint32) (string, bool) {
	if *maxReq > MaxRequestsCap {
		return fmt.Sprintf("pm_max_requests must be <= %d", MaxRequestsCap), false
	}
	if *terminate > MaxTerminateSec {
		return fmt.Sprintf("request_terminate_timeout_seconds must be <= %d", MaxTerminateSec), false
	}
	if mode != "dynamic" {
		return "", true
	}
	if *maxSpare == 0 {
		if maxChildren < 3 {
			*maxSpare = maxChildren
		} else {
			*maxSpare = 3
		}
	}
	if *start == 0 {
		if *maxSpare < 2 {
			*start = *maxSpare
		} else {
			*start = 2
		}
	}
	if *minSpare == 0 {
		*minSpare = 1
		if *minSpare > *start {
			*minSpare = *start
		}
	}
	if !(*minSpare <= *start && *start <= *maxSpare && *maxSpare <= maxChildren) {
		return "dynamic pm requires pm_min_spare_servers <= pm_start_servers <= pm_max_spare_servers <= pm_max_children", false
	}
	return "", true
}

// CreateTuning is the create-side pm.* input/output for one adapter-neutral
// validation pass. Zero fields mean "not provided" (the create convention);
// ResolveCreateTuning fills them with defaults.
type CreateTuning struct {
	PmMode                         string
	PmMaxChildren                  uint32
	ProcessIdleTimeoutSeconds      uint32
	PmStartServers                 uint32
	PmMinSpareServers              uint32
	PmMaxSpareServers              uint32
	PmMaxRequests                  uint32
	RequestTerminateTimeoutSeconds uint32
}

// ResolveCreateTuning applies the create-side defaults, the admin/user
// pm_max_children cap, the idle-timeout ceiling, and the FPM dynamic-mode
// constraint. It returns the resolved values plus a typed client error — a
// message and a stable field key so HTTP maps it to a 400 error code and the
// CLI to a usage error. isAdmin picks the higher pm_max_children cap (the
// operator CLI `create` is admin-scoped, like an admin HTTP create).
//
// This is the single create-side validator both adapters call, so an operator
// CLI create can no longer produce a pool outside the caps and dynamic-mode
// invariants a tenant-facing create enforces (JAB-360 AC 1).
func ResolveCreateTuning(isAdmin bool, in CreateTuning) (out CreateTuning, errMsg, field string, ok bool) {
	out = in
	if out.PmMode == "" {
		out.PmMode = "ondemand"
	} else if out.PmMode != "static" && out.PmMode != "ondemand" && out.PmMode != "dynamic" {
		return out, "pm_mode must be static, ondemand, or dynamic", "invalid_pm_mode", false
	}

	if out.PmMaxChildren == 0 {
		out.PmMaxChildren = defaultMaxChildren
	}
	cap := uint32(UserMaxChildrenCap)
	if isAdmin {
		cap = AdminMaxChildrenCap
	}
	if out.PmMaxChildren > cap {
		return out, fmt.Sprintf("pm_max_children must be <= %d", cap), "pm_max_children_too_high", false
	}

	if out.ProcessIdleTimeoutSeconds == 0 {
		out.ProcessIdleTimeoutSeconds = defaultIdleTimeout
	}
	if out.ProcessIdleTimeoutSeconds > MaxIdleTimeoutSec {
		return out, fmt.Sprintf("process_idle_timeout_seconds must be <= %d", MaxIdleTimeoutSec), "process_idle_timeout_too_high", false
	}

	if msg, valid := ResolvePMTuning(out.PmMode, out.PmMaxChildren,
		&out.PmStartServers, &out.PmMinSpareServers, &out.PmMaxSpareServers,
		&out.PmMaxRequests, &out.RequestTerminateTimeoutSeconds); !valid {
		return out, msg, "pm_tuning_invalid", false
	}
	return out, "", "", true
}

// ReconcileDeps are the repositories + agent ReconcileViaAgent needs. Adapters
// build it from their own DB handle/agent client.
type ReconcileDeps struct {
	Agent     agent.AgentInterface
	Users     repository.UserRepository
	Overrides repository.PHPPoolIniOverrideRepository
	Pools     repository.PHPPoolRepository
	// Packages resolves the user's hosting package so this reconcile can carry
	// the GH #402 per-package disable_functions opt-out (GH #1422). Optional: a
	// nil repo (or a user with no package / a package without the flag) leaves
	// the key off, so the agent applies its #401 command-exec lockdown default.
	// Fail-closed — a missing wiring can only keep the lockdown, never lift it.
	Packages repository.PackageRepository
	// Domains lists the account's domains, so the apply sends the pool's sites
	// (GH #2680). nil (unwired) leaves the sites out.
	Domains DomainLister
	// LimitOverrides resolves the per-user CPU override with the package, the
	// quota jabali-user-<u>.slice enforces (GH #2680 decision 1). Needed by the
	// dedicated masters; nil (unwired) means their cap cannot be resolved, so
	// they are not applied.
	LimitOverrides repository.UserLimitOverrideRepository
}

// DomainLister is the one domain call a pool apply makes.
type DomainLister interface {
	ListByUserID(ctx context.Context, userID string, opts repository.ListOptions) ([]models.Domain, int64, error)
}

// SiteMaxChildren is the pm.max_children of one site section (GH #2680). It is
// a pure function of the worker budget: the domain override wins, then the
// package value (>0), then the default, half the budget with a floor of 2. The
// result is clamped to 1..budget, since a site cap above the budget means
// nothing. A budget below 1 is treated as 1, so the result is never 0.
func SiteMaxChildren(budget, pkgSiteMax uint32, domainOverride *uint32) uint32 {
	if budget < 1 {
		budget = 1
	}
	var v uint32
	switch {
	case domainOverride != nil:
		v = *domainOverride
	case pkgSiteMax > 0:
		v = pkgSiteMax
	default:
		v = budget / 2
		if v < 2 {
			v = 2
		}
	}
	if v > budget {
		v = budget
	}
	if v < 1 {
		v = 1
	}
	return v
}

// PoolSites lists the domains that get their own socket in this pool (GH #2680):
// those bound to it, plus those keep reports (a domain whose vhost still renders
// on this pool). A web-off domain has no vhost and is left out. Each site's cap
// comes from SiteMaxChildren. Callers that only need the site IDs (socket
// checks) pass pkgSiteCap 0; the cap does not change which sites are listed.
func PoolSites(pool models.PHPPool, username string, isDefault bool, domains []models.Domain, keep func(domainID string) bool, pkgSiteCap uint32) []map[string]any {
	sites, _ := PoolSitesAlloc(pool, username, isDefault, domains, keep, pkgSiteCap)
	return sites
}

// PoolSitesAlloc is PoolSites with the worker split (GH #2680 phase 2,
// AllocateWorkers). A dedicated domain whose master fits the account floor is
// sent dedicated:true with its master's cap; every other site, rejected
// dedicated ones included, is a section with a cap from the remaining budget.
// The second result is the account's process.max to send with them.
func PoolSitesAlloc(pool models.PHPPool, username string, isDefault bool, domains []models.Domain, keep func(domainID string) bool, pkgSiteCap uint32) ([]map[string]any, uint32) {
	type cand struct {
		d       models.Domain
		wantDed bool
	}
	var cands []cand
	var reqs []SiteReq
	for _, d := range domains {
		bound := d.PHPPoolID != nil && *d.PHPPoolID == pool.ID
		if !bound && (keep == nil || !keep(d.ID)) {
			continue
		}
		if d.WebDisabled || models.PoolSiteSocketPath(username, pool.PHPVersion, isDefault, d.ID) == "" {
			continue
		}
		// Dedicated only on the pool it is bound to: a kept section here is not.
		wantDed := bound && d.PHPDedicated && models.DedicatedSocketPath(username, pool.PHPVersion, isDefault, d.ID) != ""
		cands = append(cands, cand{d: d, wantDed: wantDed})
		reqs = append(reqs, SiteReq{DomainID: d.ID, Dedicated: wantDed, PkgSiteMax: pkgSiteCap, Override: d.PHPMaxChildren})
	}
	alloc := AllocateWorkers(pool.PmMaxChildren, reqs)
	rejected := map[string]bool{}
	for _, id := range alloc.Rejected {
		rejected[id] = true
	}
	sites := []map[string]any{}
	for _, c := range cands {
		dedicated := c.wantDed && !rejected[c.d.ID]
		sites = append(sites, map[string]any{
			"id":           c.d.ID,
			"name":         c.d.Name,
			"max_children": alloc.Caps[c.d.ID],
			"dedicated":    dedicated,
		})
	}
	return sites, alloc.AccountProcessMax
}

// AddPoolSitesAlloc sets the sites and the account's process.max from the
// worker split (PoolSitesAlloc). AddPoolSites is the no-dedicated form.
func AddPoolSitesAlloc(params map[string]any, processMax uint32, sites []map[string]any) {
	params["sites"] = sites
	params["process_max"] = processMax
}

// AddPoolSites sets the pool's sites and process.max (the account's cap, so the
// sites share its total) on a php.pool.apply payload (GH #2680).
func AddPoolSites(params map[string]any, pool models.PHPPool, sites []map[string]any) {
	params["sites"] = sites
	params["process_max"] = pool.PmMaxChildren
}

// ReconcileViaAgent fires php.pool.apply for pool, then writes the resulting
// status back to the DB via SetStatus. It resolves the pool's versioned slug
// (GH #329) so a non-default per-version pool applies to its own socket rather
// than the user's default one, and carries the complete pm.* + slowlog +
// extra-extensions + Xdebug model.
//
// pool is taken BY VALUE on purpose: callers that fire it in a goroutine pass a
// copy, so the fire-and-forget reconcile cannot race the handler that keeps
// mutating its own *pool (the repo-wide `-race` flake this consolidation
// removes). Returns the agent error (nil on success) so the CLI can surface
// "apply failed"; HTTP callers run it in a goroutine and read status back from
// the DB.
// poolPackageError marks a package lookup that failed for a reason other than
// "not found"; ReconcileViaAgent records it on the pool.
type poolPackageError struct{ err error }

func (e *poolPackageError) Error() string { return e.err.Error() }
func (e *poolPackageError) Unwrap() error { return e.err }

// poolApplyBase builds the php.pool.apply payload for pool that ReconcileViaAgent
// and a dedicated master share: identity, pm tuning, slowlog, overrides,
// disable_functions. It also returns the username, whether pool is the user's
// default, and the package's site cap (GH #2680 phase 2).
func poolApplyBase(ctx context.Context, deps ReconcileDeps, pool models.PHPPool) (map[string]any, string, bool, uint32, error) {
	user, err := deps.Users.FindByID(ctx, pool.UserID)
	if err != nil {
		slog.ErrorContext(ctx, "phppoolops.poolApplyBase: load user", "error", err, "pool_id", pool.ID)
		return nil, "", false, 0, err
	}

	overridesList, err := ListEffective(ctx, deps.Overrides, pool.ID)
	if err != nil {
		slog.ErrorContext(ctx, "phppoolops.poolApplyBase: list overrides", "error", err, "pool_id", pool.ID)
		return nil, "", false, 0, err
	}

	adminValues, adminFlags := SplitIniOverrides(overridesList)

	// GH #329: resolve the pool's slug so a versioned pool applies to its own
	// socket/instance rather than the default per-user one. isDefault = the
	// pool is the user's earliest (created_at ASC).
	username := ""
	if user != nil && user.Username != nil {
		username = *user.Username
	}
	isDefault := true
	if list, lerr := deps.Pools.ListByUserID(ctx, pool.UserID); lerr == nil && len(list) > 0 {
		isDefault = list[0].ID == pool.ID
	}
	slug := models.PoolSlug(username, pool.PHPVersion, isDefault)

	params := map[string]any{
		"username":                          username,
		"slug":                              slug,
		"additive":                          !isDefault,
		"php_version":                       pool.PHPVersion,
		"pm_mode":                           pool.PmMode,
		"pm_max_children":                   pool.PmMaxChildren,
		"process_idle_timeout_seconds":      pool.ProcessIdleTimeoutSeconds,
		"pm_start_servers":                  pool.PmStartServers,
		"pm_min_spare_servers":              pool.PmMinSpareServers,
		"pm_max_spare_servers":              pool.PmMaxSpareServers,
		"pm_max_requests":                   pool.PmMaxRequests,
		"request_terminate_timeout_seconds": pool.RequestTerminateTimeoutSeconds,
		"slowlog_timeout_seconds":           pool.SlowlogTimeoutSeconds,
		"admin_values":                      adminValues,
		"admin_flags":                       adminFlags,
		"extra_extensions":                  []string(pool.ExtraExtensions),
		"xdebug_enabled":                    pool.XdebugEnabled,
	}

	// GH #1422: carry the per-package disabled-functions list (GH #402,
	// GH #1701) on this path too. Without it, any pool reconcile driven from
	// here (a PHP settings save, a version assign, an Xdebug/extension/tuning
	// change) re-applied the #401 command-exec lockdown and silently re-broke
	// shell_exec/proc_open for an exec-enabled package. Same helper as
	// reconciler.applyPHPPool. Fail-closed: nil Packages / no package => the
	// agent's default.
	// GH #2680: one package lookup serves both the disable_functions list and
	// the per-site cap. A missing package (ErrNotFound) uses the defaults, as an
	// unassigned user does. Any other DB error fails the apply, so a site cap
	// is never silently replaced by the default.
	var pkgSiteCap uint32
	if deps.Packages != nil && user != nil && user.PackageID != nil && *user.PackageID != "" {
		pkg, perr := deps.Packages.FindByID(ctx, *user.PackageID)
		switch {
		case perr == nil && pkg != nil:
			AddPoolDisableFunctions(params, pkg)
			pkgSiteCap = pkg.FpmSiteMaxChildren
		case perr != nil && !errors.Is(perr, repository.ErrNotFound):
			slog.ErrorContext(ctx, "phppoolops.poolApplyBase: load package", "error", perr, "pool_id", pool.ID)
			return nil, "", false, 0, &poolPackageError{err: perr}
		}
	}
	return params, username, isDefault, pkgSiteCap, nil
}

func ReconcileViaAgent(deps ReconcileDeps, pool models.PHPPool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	params, username, isDefault, pkgSiteCap, err := poolApplyBase(ctx, deps, pool)
	if err != nil {
		var pkgErr *poolPackageError
		if errors.As(err, &pkgErr) {
			msg := fmt.Sprintf("load package: %v", pkgErr.err)
			pool.Status = "error"
			pool.LastError = &msg
			_ = deps.Pools.Update(ctx, &pool)
		}
		return err
	}

	if deps.Domains != nil {
		domains, _, derr := deps.Domains.ListByUserID(ctx, pool.UserID, repository.ListOptions{OmitHeavyColumns: true})
		if derr != nil {
			// Fail closed: an apply without the list would drop the sites' sections.
			msg := fmt.Sprintf("list domains: %v", derr)
			slog.ErrorContext(ctx, "phppoolops.ReconcileViaAgent: list domains", "error", derr, "pool_id", pool.ID)
			pool.Status = "error"
			pool.LastError = &msg
			_ = deps.Pools.Update(ctx, &pool)
			return derr
		}
		sites, processMax := PoolSitesAlloc(pool, username, isDefault, domains, nil, pkgSiteCap)
		AddPoolSitesAlloc(params, processMax, sites)
	}

	_, aerr := deps.Agent.Call(ctx, "php.pool.apply", params)
	if aerr != nil {
		pool.Status = "error"
		msg := fmt.Sprintf("agent failed: %v", aerr)
		pool.LastError = &msg
		_ = deps.Pools.Update(ctx, &pool)
		return aerr
	}
	pool.Status = "ready"
	pool.LastError = nil
	_ = deps.Pools.Update(ctx, &pool)
	// GH #2680: the pool's dedicated masters follow the pool. A failure is
	// logged; the pool stays ready and the sweep retries the masters.
	socketUp := func(p string) bool {
		fi, serr := os.Stat(p)
		return serr == nil && fi.Mode()&os.ModeSocket != 0
	}
	if derr := ApplyDedicatedForPool(ctx, deps, pool, socketUp); derr != nil {
		slog.ErrorContext(ctx, "phppoolops.ReconcileViaAgent: dedicated PHP masters", "error", derr, "pool_id", pool.ID)
	}
	return nil
}

// SplitIniOverrides partitions a pool's tenant ini overrides into the agent
// php.pool.apply admin_values / admin_flags param shape ({name,value} maps),
// keyed by Kind ("flag" -> admin_flags, everything else -> admin_values). Both
// reconcile paths build the params from this one helper — ReconcileViaAgent
// (the settings/version-save path) and reconciler.applyPHPPool (the periodic
// sweep, GH #1550) — so a sweep re-apply can no longer drop the overrides the
// save path carries. Returns non-nil empty slices for an empty input.
//
// The agent refuses the whole apply for one row it does not accept, so each
// row goes through ValidIniOverride first (GH #2698): a row is sent with the
// kind and value it would be saved with today (opcache.enable "On" saved as a
// value goes as the flag "on"), and a row it refuses is left out and logged.
// Nothing is written back.
func SplitIniOverrides(overrides []models.PHPPoolIniOverride) (adminValues, adminFlags []map[string]string) {
	adminValues = []map[string]string{}
	adminFlags = []map[string]string{}
	for _, override := range overrides {
		kind := override.Kind
		if kind != "flag" {
			kind = "value"
		}
		kind, value, problem := ValidIniOverride(override.Directive, kind, override.Value)
		if problem != "" {
			slog.Warn("phppoolops: ini override left out of the pool apply",
				"pool_id", override.PoolID, "override_id", override.ID,
				"directive", override.Directive, "problem", problem)
			continue
		}
		kv := map[string]string{"name": override.Directive, "value": value}
		if kind == "flag" {
			adminFlags = append(adminFlags, kv)
		} else {
			adminValues = append(adminValues, kv)
		}
	}
	return adminValues, adminFlags
}

// ValidIniOverrideValue checks a pool ini override value and returns it
// normalised, or a problem to show the caller. Both doors that write overrides
// (the /php-pools API and `jabali php pool ini`) use it. A flag is "on" or
// "off": the agent renders php_admin_flag and refuses anything else, which
// would fail the whole pool apply later. Every value is written raw into the
// pool conf, so a control character is refused (a newline would start a line
// past the agent's directive allowlist), and it must fit the 255-character
// column.
func ValidIniOverrideValue(kind, value string) (string, string) {
	if kind == "flag" {
		v := strings.ToLower(strings.TrimSpace(value))
		if v != "on" && v != "off" {
			return "", "a flag value must be 'on' or 'off'"
		}
		return v, ""
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] == 0x7f {
			return "", "value must not contain control characters"
		}
	}
	if utf8.RuneCountInString(value) > 255 {
		return "", "value must be at most 255 characters"
	}
	return value, ""
}

// DirectiveOpcacheFileCache turns a pool's OPcache file cache on or off. Only
// an admin sets it: the folder belongs to the account, and a file put there
// runs in place of the matching PHP script. The agent renders the path itself.
const DirectiveOpcacheFileCache = phpinidirectives.OpcacheFileCache

// ValidIniOverride checks a pool ini override and returns its kind and value
// normalised, or a problem to show the caller. Every door that saves an
// override uses it, and so does the apply path (SplitIniOverrides).
//
// The directive must be one the agent accepts (internal/phpinidirectives):
// the agent refuses the whole pool apply for any other. An on/off flag
// directive given as kind value with a boolean word (on/off, 1/0, true/false,
// yes/no, any case) becomes the flag. A value is ValidIniOverrideValue's, and
// an OPcache startup value must also match its pattern. opcache.file_cache is
// kind value and on or off (stored lowercase), never a path, and never a flag.
func ValidIniOverride(directive, kind, value string) (string, string, string) {
	if directive == DirectiveOpcacheFileCache {
		if kind != "value" {
			return "", "", "opcache.file_cache takes kind 'value'"
		}
		v := strings.ToLower(strings.TrimSpace(value))
		if v != "on" && v != "off" {
			return "", "", "opcache.file_cache must be 'on' or 'off'"
		}
		return kind, v, ""
	}
	if phpinidirectives.Forbidden[directive] {
		return "", "", fmt.Sprintf("%q can never be set in a pool", directive)
	}
	if !phpinidirectives.Allowed(directive) {
		return "", "", fmt.Sprintf("%q is not a directive a pool may set", directive)
	}
	if kind != "value" && kind != "flag" {
		return "", "", "kind must be 'value' or 'flag'"
	}
	isFlag := phpinidirectives.AdminFlags[directive]
	if kind == "value" && isFlag {
		v, ok := iniBoolWord(value)
		if !ok {
			return "", "", fmt.Sprintf("%s is an on/off flag: give 'on' or 'off'", directive)
		}
		return "flag", v, ""
	}
	if kind == "flag" && !isFlag {
		return "", "", fmt.Sprintf("%s takes kind 'value', not 'flag'", directive)
	}
	v, problem := ValidIniOverrideValue(kind, value)
	if problem != "" {
		return "", "", problem
	}
	if !phpinidirectives.ValidStartupValue(directive, v) {
		if directive == "opcache.memory_consumption" {
			return "", "", fmt.Sprintf("%s: %q is not a valid value: give a number of megabytes, like 512", directive, v)
		}
		return "", "", fmt.Sprintf("%s: %q is not a valid value", directive, v)
	}
	return kind, v, ""
}

// iniBoolWord reads a boolean word (on/off, 1/0, true/false, yes/no, any case)
// as "on" or "off".
func iniBoolWord(value string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "on", "1", "true", "yes":
		return "on", true
	case "off", "0", "false", "no":
		return "off", true
	}
	return "", false
}

// AddPoolDisableFunctions puts a package's disable_functions list into
// php.pool.apply params (GH #1701). The key is left out for the lockdown
// default, so the agent applies its own safe default. The agent derives the
// PHP Defense lift from this list.
func AddPoolDisableFunctions(params map[string]any, pkg *models.HostingPackage) {
	if disable := models.PoolDisableFunctions(pkg); disable != nil {
		params["disable_functions"] = *disable
	}
}

// ErrNoUserPool: the user has no PHP pool yet. The reconciler creates every
// user's default pool, and a versioned pool is based on it.
var ErrNoUserPool = errors.New("user has no PHP pool yet")

var ErrPHPVersionsUnavailable = errors.New("php versions unavailable")
var ErrPHPVersionNotInstalled = errors.New("php version not installed")

// PHPVersionNotInstalledError reports a requested version and the versions the
// agent says are installed.
type PHPVersionNotInstalledError struct {
	Version   string
	Available []string
}

func (e *PHPVersionNotInstalledError) Error() string {
	return fmt.Sprintf("PHP %s is not installed", e.Version)
}

func (e *PHPVersionNotInstalledError) Unwrap() error { return ErrPHPVersionNotInstalled }

// CheckInstalledVersion is the fail-closed write-path check shared by every
// adapter that can bind a domain to a non-default pool version. Reads may use
// installedPHPVersionSet's fail-open behavior instead.
func CheckInstalledVersion(ctx context.Context, ag agent.AgentInterface, version string) ([]string, error) {
	if ag == nil {
		return nil, ErrPHPVersionsUnavailable
	}
	raw, err := ag.Call(ctx, "php.version.list", nil)
	if err != nil {
		return nil, fmt.Errorf("%w: list installed PHP versions: %w", ErrPHPVersionsUnavailable, err)
	}
	var response struct {
		Versions []string `json:"versions"`
	}
	if err := json.Unmarshal(raw, &response); err != nil || len(response.Versions) == 0 {
		return nil, ErrPHPVersionsUnavailable
	}
	for _, installed := range response.Versions {
		if installed == version {
			return response.Versions, nil
		}
	}
	return response.Versions, &PHPVersionNotInstalledError{Version: version, Available: response.Versions}
}

type phpPoolStore interface {
	ListByUserID(ctx context.Context, userID string) ([]models.PHPPool, error)
	FindByUserAndVersion(ctx context.Context, userID, phpVersion string) (*models.PHPPool, error)
	Create(ctx context.Context, p *models.PHPPool) error
}

// PoolForVersion is userID's pool for phpVersion without consulting the agent.
// It is used by reconciliation, which must be able to move a domain out of
// another account's pool even when the installed-version check is unavailable.
func PoolForVersion(ctx context.Context, pools phpPoolStore, userID, phpVersion string) (*models.PHPPool, bool, error) {
	return poolForVersion(ctx, pools, userID, phpVersion, nil)
}

// PoolForInstalledVersion validates non-default PHP versions with the agent
// before looking up or creating a versioned pool. The default pool needs no
// agent call because its version is already represented by the user's pool.
func PoolForInstalledVersion(ctx context.Context, ag agent.AgentInterface, pools phpPoolStore, userID, phpVersion string) (*models.PHPPool, bool, error) {
	return poolForVersion(ctx, pools, userID, phpVersion, func(ctx context.Context, version string) error {
		_, err := CheckInstalledVersion(ctx, ag, version)
		return err
	})
}

func poolForVersion(ctx context.Context, pools phpPoolStore, userID, phpVersion string, check func(context.Context, string) error) (pool *models.PHPPool, created bool, err error) {
	list, err := pools.ListByUserID(ctx, userID)
	if err != nil {
		return nil, false, fmt.Errorf("list pools: %w", err)
	}
	if len(list) == 0 {
		return nil, false, ErrNoUserPool
	}
	def := &list[0]
	if phpVersion == def.PHPVersion {
		return def, false, nil
	}
	if check != nil {
		if err := check(ctx, phpVersion); err != nil {
			return nil, false, err
		}
	}
	existing, err := pools.FindByUserAndVersion(ctx, userID, phpVersion)
	if err == nil {
		return existing, false, nil
	}
	if !errors.Is(err, repository.ErrNotFound) {
		return nil, false, fmt.Errorf("lookup pool: %w", err)
	}
	pool = models.NewVersionedPHPPool(ids.NewULID(), phpVersion, def)
	if err := pools.Create(ctx, pool); err != nil {
		return nil, false, fmt.Errorf("create pool: %w", err)
	}
	return pool, true, nil
}

// RemoveSlug is the agent slug of pool, one of username's pools: the user's
// earliest pool is the default and keeps slug == username, any other is
// <username>-php<X.Y> (GH #329). php.pool.remove without a slug removes the
// default pool, so a caller deleting a pool resolves this first, while the
// pool's row still exists (the earliest pool is picked among the rows there
// are). An error leaves the slug unknown: the caller must not guess.
func RemoveSlug(ctx context.Context, pools interface {
	ListByUserID(ctx context.Context, userID string) ([]models.PHPPool, error)
}, username string, pool *models.PHPPool) (string, error) {
	list, err := pools.ListByUserID(ctx, pool.UserID)
	if err != nil {
		return "", fmt.Errorf("list the pools of %s: %w", username, err)
	}
	if len(list) == 0 {
		return "", fmt.Errorf("%s has no pools", username)
	}
	return models.PoolSlug(username, pool.PHPVersion, list[0].ID == pool.ID), nil
}
