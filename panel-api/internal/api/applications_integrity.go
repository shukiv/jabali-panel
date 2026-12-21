package api

// WordPress file integrity check: compare an install's files with the
// checksums WordPress.org publishes, without running any of the site's code
// (wp-cli would load wp-config.php and mu-plugins, where malware sits). The
// agent reads the versions and hashes the files; panel-api fetches the
// checksums (the agent never calls out, ADR-0050). A check fetches lists and
// hashes thousands of files, longer than a request may last, so it runs in
// the background and the page asks for the latest run.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"sort"
	"sync"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/textcut"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/wporg"
)

// WPChecksumSource is what the check needs from WordPress.org (wporg.Client).
type WPChecksumSource interface {
	Core(ctx context.Context, version, locale string) (map[string]string, bool, error)
	Plugin(ctx context.Context, slug, version string) (map[string][]string, error)
}

const (
	wpIntegrityTimeout        = 10 * time.Minute
	wpIntegrityKeepRuns       = 5
	wpIntegrityFetchers       = 4
	wpIntegrityParallel       = 2     // checks hashing at once on this server; more wait their turn
	wpIntegrityBatchFiles     = 20000 // plugin files per compare call, well under the agent's 8 MiB request cap
	wpIntegrityMaxPluginFiles = 50000 // a plugin with more files is left unverified
	wpIntegrityMaxReportSz    = 8 << 20
	wpIntegrityMaxCheckBytes  = 2 << 30 // bytes one check may have the agent hash, all calls together
)

// Status of the core or of a plugin in a report.
const (
	wpStatusOK         = "ok"
	wpStatusChanged    = "changed"
	wpStatusUnverified = "unverified"
)

// Why a plugin could not be verified.
const (
	// WordPress.org has no checksums for this slug and version: a paid or
	// custom plugin, or a Version header someone edited.
	wpWhyNotOnWPOrg   = "not_on_wordpress_org"
	wpWhyNoVersion    = "no_version"        // no readable Version header
	wpWhyLookupFailed = "lookup_failed"     // WordPress.org did not answer
	wpWhyNoBundle     = "no_reference_copy" // Jabali's own plugin, but no copy on this server
	wpWhyTooManyFiles = "too_many_files"
)

type WPIntegrityPluginResult struct {
	Slug     string                         `json:"slug"`
	Version  string                         `json:"version,omitempty"`
	Source   string                         `json:"source,omitempty"` // wordpress.org | jabali
	Status   string                         `json:"status"`
	Reason   string                         `json:"reason,omitempty"`
	Checked  int                            `json:"checked"`
	Findings []agentwire.WPIntegrityFinding `json:"findings,omitempty"`
}

// WPIntegrityResult is the stored report of one check.
type WPIntegrityResult struct {
	Version            string                         `json:"version"`
	Locale             string                         `json:"locale,omitempty"`
	CoreStatus         string                         `json:"core_status"`
	CoreLocaleFallback bool                           `json:"core_locale_fallback,omitempty"`
	CoreChecked        int                            `json:"core_checked"`
	Core               []agentwire.WPIntegrityFinding `json:"core"`
	Plugins            []WPIntegrityPluginResult      `json:"plugins"`
	MUPlugins          []string                       `json:"mu_plugins"`
	DropIns            []string                       `json:"drop_ins"`
	PluginFiles        []string                       `json:"plugin_files"`
	Themes             []string                       `json:"themes"`
	Truncated          bool                           `json:"truncated,omitempty"`
}

type wpIntegrityRunView struct {
	ID         string             `json:"id"`
	State      string             `json:"state"`
	Error      string             `json:"error,omitempty"`
	StartedAt  *time.Time         `json:"started_at,omitempty"`
	FinishedAt *time.Time         `json:"finished_at,omitempty"`
	Result     *WPIntegrityResult `json:"result,omitempty"`
}

// wpIntegrityBusy holds the installs with a check running in this process,
// wpIntegrityAccountBusy their owners (one check per account, so no account
// holds every slot); wpIntegritySlots bounds how many hash at once.
var (
	wpIntegrityBusy        sync.Map
	wpIntegrityAccountBusy sync.Map
	wpIntegritySlots       = make(chan struct{}, wpIntegrityParallel)
)

var errWPCheckTooBig = fmt.Errorf("the site has more than %d GiB of files to check", wpIntegrityMaxCheckBytes>>30)

func wpIntegrityView(run *models.WPIntegrityRun) wpIntegrityRunView {
	v := wpIntegrityRunView{ID: run.ID, State: run.State, Error: run.ErrorText, StartedAt: run.StartedAt, FinishedAt: run.FinishedAt}
	// Only this process runs checks: a running row it isn't running was cut
	// off by a restart (an update restarts the panel).
	if _, busy := wpIntegrityBusy.Load(run.InstallID); run.State == models.WPIntegrityStateRunning && !busy {
		v.State, v.Error = models.WPIntegrityStateFailed, "the check was interrupted; run it again"
	}
	if run.Result != nil {
		var r WPIntegrityResult
		if json.Unmarshal([]byte(*run.Result), &r) == nil {
			v.Result = &r
		}
	}
	return v
}

func (h *wordPressHandler) startIntegrityCheck(c *gin.Context) {
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	inst := h.loadOwnedWordPress(c, claims, "integrity_check_only_for_wordpress")
	if inst == nil {
		return
	}
	if h.cfg.Agent == nil || h.cfg.WPIntegrityRuns == nil || h.cfg.WPChecksums == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "integrity_check_unavailable"})
		return
	}
	if _, busy := wpRepairBusy.Load(inst.ID); busy {
		c.JSON(http.StatusConflict, gin.H{"error": "integrity_repair_running"})
		return
	}
	ctx := c.Request.Context()
	installPath, osUser, missing := wpInstallTarget(ctx, h.cfg, inst)
	if missing != "" {
		c.JSON(http.StatusNotFound, gin.H{"error": missing})
		return
	}
	if _, busy := wpIntegrityBusy.LoadOrStore(inst.ID, true); busy {
		c.JSON(http.StatusConflict, gin.H{"error": "integrity_check_running"})
		return
	}
	owner := inst.UserID
	if _, busy := wpIntegrityAccountBusy.LoadOrStore(owner, true); busy {
		wpIntegrityBusy.Delete(inst.ID)
		c.JSON(http.StatusConflict, gin.H{"error": "integrity_check_account_busy"})
		return
	}
	release := func() {
		wpIntegrityAccountBusy.Delete(owner)
		wpIntegrityBusy.Delete(inst.ID)
	}
	now := time.Now().UTC()
	run := &models.WPIntegrityRun{ID: ids.NewULID(), InstallID: inst.ID, State: models.WPIntegrityStateRunning, StartedAt: &now}
	if err := h.cfg.WPIntegrityRuns.Create(ctx, run); err != nil {
		release()
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal_error"})
		return
	}
	view := wpIntegrityView(run) // before the goroutine starts changing run
	runs, ag, src := h.cfg.WPIntegrityRuns, h.cfg.Agent, h.cfg.WPChecksums
	go func() {
		defer release()
		wctx, cancel := context.WithTimeout(context.Background(), wpIntegrityTimeout)
		defer cancel()
		var res *WPIntegrityResult
		var err error
		select {
		case wpIntegritySlots <- struct{}{}:
			res, err = runWPIntegrityCheck(wctx, ag, src, installPath, osUser)
			<-wpIntegritySlots
		case <-wctx.Done():
			err = errors.New("other checks kept the server busy; run it again")
		}
		finishWPIntegrityRun(run, res, err)
		if uerr := runs.Update(context.Background(), run); uerr != nil {
			slog.Warn("wp integrity: save run", "run", run.ID, "err", uerr)
		}
		if perr := runs.Prune(context.Background(), run.InstallID, wpIntegrityKeepRuns); perr != nil {
			slog.Warn("wp integrity: prune runs", "install", run.InstallID, "err", perr)
		}
	}()
	c.JSON(http.StatusAccepted, gin.H{"run": view})
}

func (h *wordPressHandler) getIntegrityCheck(c *gin.Context) {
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
	run, err := h.cfg.WPIntegrityRuns.LatestForInstall(c.Request.Context(), inst.ID)
	if errors.Is(err, repository.ErrNotFound) {
		c.JSON(http.StatusOK, gin.H{"run": nil})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal_error"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"run": wpIntegrityView(run)})
}

// wpInstallTarget resolves the install's directory and the account owning
// its files; missing names what could not be found.
func wpInstallTarget(ctx context.Context, cfg ApplicationHandlerConfig, inst *models.ApplicationInstall) (installPath, osUser, missing string) {
	dom, err := cfg.Domains.FindByID(ctx, inst.DomainID)
	if err != nil || dom == nil {
		return "", "", "domain_not_found"
	}
	u, err := cfg.Users.FindByID(ctx, inst.UserID)
	if err != nil || u == nil || u.Username == nil {
		return "", "", "user_not_found"
	}
	installPath = dom.DocRoot
	if inst.Subdirectory != "" {
		installPath = path.Join(dom.DocRoot, inst.Subdirectory)
	}
	return installPath, *u.Username, ""
}

// RunWordPressIntegrityCheck checks one install now and waits for the
// report: the CLI path (jabali app integrity-check). Nothing is stored.
func RunWordPressIntegrityCheck(ctx context.Context, cfg ApplicationHandlerConfig, installID string) (*WPIntegrityResult, error) {
	if cfg.Agent == nil || cfg.WPChecksums == nil {
		return nil, errors.New("the agent or the WordPress.org client is not configured")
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
	return runWPIntegrityCheck(ctx, cfg.Agent, cfg.WPChecksums, installPath, osUser)
}

func finishWPIntegrityRun(run *models.WPIntegrityRun, res *WPIntegrityResult, err error) {
	now := time.Now().UTC()
	run.FinishedAt = &now
	run.State = models.WPIntegrityStateFailed
	if err != nil {
		msg := err.Error()
		if len(msg) > 1000 {
			msg = textcut.Bytes(msg, 1000)
		}
		run.ErrorText = msg
		return
	}
	b, err := json.Marshal(res)
	if err != nil || len(b) > wpIntegrityMaxReportSz {
		run.ErrorText = "the report is too large to store"
		return
	}
	s := string(b)
	run.State, run.Result = models.WPIntegrityStateDone, &s
}

// runWPIntegrityCheck reads the install, fetches the checksums and has the
// agent compare. WordPress.org not answering for the core fails the check;
// for a plugin it only leaves that plugin unverified.
func runWPIntegrityCheck(ctx context.Context, ag agent.AgentInterface, src WPChecksumSource, installPath, osUser string) (*WPIntegrityResult, error) {
	raw, err := ag.Call(ctx, agentwire.WPIntegrityInventoryCmd, agentwire.WPIntegrityInventoryParams{InstallPath: installPath, OSUser: osUser})
	if err != nil {
		return nil, fmt.Errorf("read the install: %w", err)
	}
	var inv agentwire.WPIntegrityInventory
	if err := json.Unmarshal(raw, &inv); err != nil {
		return nil, fmt.Errorf("read the install: %w", err)
	}
	res := &WPIntegrityResult{
		Version: inv.Version, Locale: inv.Locale, CoreStatus: wpStatusUnverified,
		Core: []agentwire.WPIntegrityFinding{}, Plugins: []WPIntegrityPluginResult{},
		MUPlugins: inv.MUPlugins, DropIns: inv.DropIns, PluginFiles: inv.PluginFiles, Themes: inv.Themes,
	}

	// An unreadable version or a locale wporg refuses leaves the core unverified.
	var core map[string]string
	if wporg.ValidVersion(inv.Version) && (inv.Locale == "" || wporg.ValidLocale(inv.Locale)) {
		core, res.CoreLocaleFallback, err = src.Core(ctx, inv.Version, inv.Locale)
		if err != nil && !errors.Is(err, wporg.ErrNotFound) {
			return nil, fmt.Errorf("fetch the WordPress checksums from WordPress.org: %w", err)
		}
	}

	plugins := make([]WPIntegrityPluginResult, len(inv.Plugins))
	sums := map[string]map[string][]string{}
	var bundled []string
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, wpIntegrityFetchers)
	for i, p := range inv.Plugins {
		r := &plugins[i]
		r.Slug, r.Version, r.Status = p.Slug, p.Version, wpStatusUnverified
		switch {
		case p.Slug == "jabali-cache":
			r.Source = "jabali"
			bundled = append(bundled, p.Slug)
			continue
		case !wporg.ValidSlug(p.Slug):
			r.Reason = wpWhyNotOnWPOrg
			continue
		case !wporg.ValidVersion(p.Version):
			r.Reason = wpWhyNoVersion
			continue
		}
		wg.Add(1)
		go func(r *WPIntegrityPluginResult) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			files, err := src.Plugin(ctx, r.Slug, r.Version)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, wporg.ErrNotFound):
				r.Reason = wpWhyNotOnWPOrg
			case err != nil:
				r.Reason = wpWhyLookupFailed
			default:
				r.Source = "wordpress.org"
				sums[r.Slug] = files
			}
		}(r)
	}
	wg.Wait()

	reports := map[string]agentwire.WPIntegrityPluginReport{}
	budget := int64(wpIntegrityMaxCheckBytes)
	compare := func(p agentwire.WPIntegrityCompareParams) error {
		if budget <= 0 {
			return errWPCheckTooBig
		}
		p.InstallPath, p.OSUser, p.MaxBytes = installPath, osUser, budget
		raw, err := ag.Call(ctx, agentwire.WPIntegrityCompareCmd, p)
		if err != nil {
			return fmt.Errorf("compare the files: %w", err)
		}
		var rep agentwire.WPIntegrityReport
		if err := json.Unmarshal(raw, &rep); err != nil {
			return fmt.Errorf("compare the files: %w", err)
		}
		if p.Core != nil {
			res.CoreChecked = rep.CoreChecked
			res.Core = append(res.Core, rep.Core...)
		}
		for _, pr := range rep.Plugins {
			reports[pr.Slug] = pr
		}
		res.Truncated = res.Truncated || rep.Truncated
		budget -= rep.Hashed
		return nil
	}
	if core != nil || len(bundled) > 0 {
		if err := compare(agentwire.WPIntegrityCompareParams{Core: core, CoreLocaleFallback: res.CoreLocaleFallback, Bundled: bundled}); err != nil {
			return nil, err
		}
	}
	slugs := make([]string, 0, len(sums))
	for s := range sums {
		slugs = append(slugs, s)
	}
	sort.Strings(slugs)
	tooBig := map[string]bool{}
	batch, files := map[string]map[string][]string{}, 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		err := compare(agentwire.WPIntegrityCompareParams{Plugins: batch})
		batch, files = map[string]map[string][]string{}, 0
		return err
	}
	for _, s := range slugs {
		n := len(sums[s])
		if n > wpIntegrityMaxPluginFiles {
			tooBig[s] = true
			continue
		}
		if files+n > wpIntegrityBatchFiles { // send what fits first
			if err := flush(); err != nil {
				return nil, err
			}
		}
		batch[s] = sums[s]
		files += n
	}
	if err := flush(); err != nil {
		return nil, err
	}

	if core != nil {
		res.CoreStatus = wpStatusOK
		if len(res.Core) > 0 {
			res.CoreStatus = wpStatusChanged
		}
	}
	for i := range plugins {
		r := &plugins[i]
		if r.Source == "" {
			continue
		}
		pr, ok := reports[r.Slug]
		if !ok {
			r.Source, r.Reason = "", wpWhyNoBundle // the bundled plugin: no copy on this server
			if tooBig[r.Slug] {
				r.Reason = wpWhyTooManyFiles
			}
			continue
		}
		r.Checked, r.Findings, r.Status = pr.Checked, pr.Findings, wpStatusOK
		if len(pr.Findings) > 0 {
			r.Status = wpStatusChanged
		}
	}
	res.Plugins = plugins
	return res, nil
}
