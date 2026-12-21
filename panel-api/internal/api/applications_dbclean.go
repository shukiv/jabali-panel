package api

// applications_dbclean.go: the WordPress database cleanup (contract in
// agentwire/wp_db_clean.go): a plan, an apply of picked items, an undo. The
// panel keeps nothing of it: the plan and the old values stay on the agent's
// side, and the audit log gets ids and counts only.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// wpDBInstall is a WordPress install and its database, as the panel has them
// on record.
type wpDBInstall struct {
	inst        *models.ApplicationInstall
	dom         *models.Domain
	db          *models.Database
	installPath string
	osUser      string
}

// wpDBInstallFor looks an install up for the database scan and cleanup. The
// database is the install's database row, which must belong to the install's
// owner.
func wpDBInstallFor(ctx context.Context, cfg ApplicationHandlerConfig, installID string) (*wpDBInstall, error) {
	if cfg.Agent == nil {
		return nil, errors.New("the agent is not configured")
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
	dom, err := cfg.Domains.FindByID(ctx, inst.DomainID)
	if err != nil || dom == nil {
		return nil, fmt.Errorf("install %s: domain_not_found", installID)
	}
	if inst.DBIDOr() == "" {
		return nil, fmt.Errorf("install %s has no database on record", installID)
	}
	db, err := cfg.Databases.FindByID(ctx, inst.DBIDOr())
	if err != nil || db == nil {
		return nil, fmt.Errorf("install %s: its database record was not found", installID)
	}
	if db.UserID != inst.UserID {
		return nil, fmt.Errorf("install %s: its database record belongs to another account; left alone", installID)
	}
	if db.Engine != "mariadb" {
		return nil, fmt.Errorf("install %s: its database is %s, not MariaDB", installID, db.Engine)
	}
	return &wpDBInstall{inst: inst, dom: dom, db: db, installPath: installPath, osUser: osUser}, nil
}

var wpDBCleanStateRe = regexp.MustCompile(`^[a-z_]{1,32}$`)

// wpDBCleanSiteURL is the address siteurl and home are set to, built from
// the panel's record only: the scheme, the install's host name, its
// subdirectory. The scheme is https when the domain has an active
// certificate (Let's Encrypt or self-signed) and http when TLS is off for the
// domain. In any other certificate state (pending, failed, no record) it is
// not known which one the site answers on: uncertain is then that state, and
// the agent lists siteurl and home without writing them.
func wpDBCleanSiteURL(ctx context.Context, certs repository.SSLCertificateRepository, t *wpDBInstall) (host, siteURL, uncertain string, err error) {
	if certs == nil {
		return "", "", "", errors.New("the certificate records are not available")
	}
	cert, err := certs.FindByDomainID(ctx, t.dom.ID)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return "", "", "", fmt.Errorf("read the certificate record of %s: %w", t.dom.Name, err)
	}
	if err != nil {
		cert = nil
	}
	host = t.dom.Name
	if t.inst.UseWWW {
		host = "www." + host
	}
	siteURL = "https://" + host
	switch state := repository.ComputeSSLState(t.dom, cert); {
	case state == "active_le" || state == "self_signed":
	case state == "off":
		siteURL = "http://" + host
	case wpDBCleanStateRe.MatchString(state):
		uncertain = state
	default:
		uncertain = "unknown"
	}
	if t.inst.Subdirectory != "" {
		siteURL += "/" + t.inst.Subdirectory
	}
	return host, siteURL, uncertain, nil
}

// RunWordPressDBCleanPlan asks for a preview of the cleanup. Nothing in the
// site is changed. certs is where the domain's certificate state comes from.
func RunWordPressDBCleanPlan(ctx context.Context, cfg ApplicationHandlerConfig, certs repository.SSLCertificateRepository, installID string) (*agentwire.WPDBCleanPlan, error) {
	t, err := wpDBInstallFor(ctx, cfg, installID)
	if err != nil {
		return nil, err
	}
	host, siteURL, uncertain, err := wpDBCleanSiteURL(ctx, certs, t)
	if err != nil {
		return nil, err
	}
	raw, err := cfg.Agent.Call(ctx, agentwire.WPDBCleanPlanCmd, agentwire.WPDBCleanPlanParams{
		OSUser: t.osUser, DBName: t.db.Name, InstallPath: t.installPath, InstallID: t.inst.ID, SiteURL: siteURL, Domain: host,
		SiteURLUncertain: uncertain,
	})
	if err != nil {
		return nil, fmt.Errorf("plan the cleanup: %w", err)
	}
	var plan agentwire.WPDBCleanPlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		return nil, fmt.Errorf("read the plan: %w", err)
	}
	return &plan, nil
}

// RunWordPressDBCleanApply applies items of a plan, picked in exactly one
// way: the items named, every item that removes elements on one of hosts, or
// with allFixes the siteurl and home items.
func RunWordPressDBCleanApply(ctx context.Context, cfg ApplicationHandlerConfig, installID, planID string, items, hosts []string, allFixes bool) (*agentwire.WPDBCleanApplyResult, error) {
	if (allFixes && len(items)+len(hosts) > 0) || (!allFixes && (len(items) > 0) == (len(hosts) > 0)) {
		return nil, errors.New("pass --items <id,id,...>, --host <host,host,...> or --all-fixes: one of the three")
	}
	t, err := wpDBInstallFor(ctx, cfg, installID)
	if err != nil {
		return nil, err
	}
	raw, err := cfg.Agent.Call(ctx, agentwire.WPDBCleanApplyCmd, agentwire.WPDBCleanApplyParams{
		OSUser: t.osUser, DBName: t.db.Name, InstallPath: t.installPath, InstallID: t.inst.ID, PlanID: planID, Items: items, Hosts: hosts, AllFixes: allFixes,
	})
	if err != nil {
		return nil, fmt.Errorf("apply the cleanup: %w", err)
	}
	var res agentwire.WPDBCleanApplyResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("read the result: %w", err)
	}
	return &res, nil
}

// RunWordPressDBCleanUndo puts back what one apply changed, where the site
// still holds what that apply wrote.
func RunWordPressDBCleanUndo(ctx context.Context, cfg ApplicationHandlerConfig, installID, runID string) (*agentwire.WPDBCleanUndoResult, error) {
	t, err := wpDBInstallFor(ctx, cfg, installID)
	if err != nil {
		return nil, err
	}
	raw, err := cfg.Agent.Call(ctx, agentwire.WPDBCleanUndoCmd, agentwire.WPDBCleanUndoParams{
		OSUser: t.osUser, DBName: t.db.Name, InstallPath: t.installPath, InstallID: t.inst.ID, RunID: runID,
	})
	if err != nil {
		return nil, fmt.Errorf("undo the cleanup: %w", err)
	}
	var res agentwire.WPDBCleanUndoResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("read the result: %w", err)
	}
	return &res, nil
}

// WPDBCleanCacheStep is one cache step after an apply or undo.
type WPDBCleanCacheStep struct {
	Step   string `json:"step"` // object_cache | page_cache
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// WPDBCleanFlushManually is what a failed object-cache step says: the admin
// has to flush the site's object cache.
const WPDBCleanFlushManually = "object cache present: flush it"

// FlushWordPressCachesAfterDBClean removes what the caches still hold of the
// values a cleanup changed: this install's keys in the object cache, and the
// domain's page cache. dropIn: the agent saw wp-content/object-cache.php.
func FlushWordPressCachesAfterDBClean(ctx context.Context, cfg ApplicationHandlerConfig, installID string, dropIn bool) ([]WPDBCleanCacheStep, error) {
	t, err := wpDBInstallFor(ctx, cfg, installID)
	if err != nil {
		return nil, err
	}
	var steps []WPDBCleanCacheStep
	if step, ok := wpDBCleanFlushObjectCache(ctx, cfg, t.inst, t.osUser, dropIn); ok {
		steps = append(steps, step)
	}
	page := WPDBCleanCacheStep{Step: "page_cache", OK: true, Detail: "purged for " + t.dom.Name}
	if _, err := cfg.Agent.Call(ctx, "nginx.cache.purge", map[string]any{"domain": t.dom.Name}); err != nil {
		page.OK, page.Detail = false, fmt.Sprintf("purge the page cache of %s: %v", t.dom.Name, err)
	}
	return append(steps, page), nil
}

// wpDBCleanFlushObjectCache deletes the install's own object-cache keys:
// everything under jc:<osuser>:<install>: (the prefix the cache cleanup in
// wpcache_gc.go uses), through the install's own Redis account, which can
// reach no other key. The tenant's other keys are never part of it. When the
// site has an object cache this can't flush, the step fails and says so.
// ok is false when the site has no object cache: there is no step.
func wpDBCleanFlushObjectCache(ctx context.Context, cfg ApplicationHandlerConfig, inst *models.ApplicationInstall, osUser string, dropIn bool) (step WPDBCleanCacheStep, ok bool) {
	settings, _ := inst.ParseCacheSettings()
	managed := inst.CacheEnabled && (settings.ObjectCacheEnabled == nil || *settings.ObjectCacheEnabled)
	if !managed && !dropIn {
		return step, false
	}
	step = WPDBCleanCacheStep{Step: "object_cache", Detail: WPDBCleanFlushManually}
	if !managed || cfg.Redis == nil || cfg.CacheTokenSecret == "" || cfg.CacheTokenSalts == nil || osUser == "" || !ulidRe.MatchString(inst.ID) {
		return step, true
	}
	salt, err := cfg.CacheTokenSalts.GetOrCreate(ctx, inst.UserID)
	if err != nil {
		return step, true
	}
	n, err := wpCachePurgeInstall(ctx, cfg.Redis, osUser, inst.ID, cacheInstallToken(cfg.CacheTokenSecret, osUser, inst.ID, salt))
	if err != nil {
		step.Detail = fmt.Sprintf("%s (%d keys removed, then: %v)", WPDBCleanFlushManually, n, err)
		return step, true
	}
	step.OK, step.Detail = true, fmt.Sprintf("removed %d keys of this install", n)
	return step, true
}
