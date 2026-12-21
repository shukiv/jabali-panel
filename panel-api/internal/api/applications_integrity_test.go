package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/apps"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/wporg"
)

// fakeIntegrityAgent answers the two integrity commands and records every
// compare call.
type fakeIntegrityAgent struct {
	mu      sync.Mutex
	inv     agentwire.WPIntegrityInventory
	report  func(p agentwire.WPIntegrityCompareParams) agentwire.WPIntegrityReport
	invPath string
	calls   []agentwire.WPIntegrityCompareParams
	block   chan struct{}
}

func (a *fakeIntegrityAgent) Call(_ context.Context, cmd string, params any) (json.RawMessage, error) {
	if a.block != nil {
		<-a.block
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch cmd {
	case agentwire.WPIntegrityInventoryCmd:
		p := params.(agentwire.WPIntegrityInventoryParams)
		a.invPath = p.InstallPath + "|" + p.OSUser
		return json.Marshal(a.inv)
	case agentwire.WPIntegrityCompareCmd:
		p := params.(agentwire.WPIntegrityCompareParams)
		a.calls = append(a.calls, p)
		rep := agentwire.WPIntegrityReport{}
		if a.report != nil {
			rep = a.report(p)
		}
		return json.Marshal(rep)
	}
	return nil, fmt.Errorf("unexpected command %s", cmd)
}

type fakeWPSums struct {
	core      map[string]string
	coreErr   error
	fallback  bool
	plugins   map[string]map[string][]string
	pluginErr error // for slugs not in plugins; nil -> ErrNotFound
}

func (s *fakeWPSums) Core(_ context.Context, version, locale string) (map[string]string, bool, error) {
	if s.coreErr != nil {
		return nil, false, s.coreErr
	}
	return s.core, s.fallback, nil
}

func (s *fakeWPSums) Plugin(_ context.Context, slug, version string) (map[string][]string, error) {
	if f, ok := s.plugins[slug+"@"+version]; ok {
		return f, nil
	}
	if s.pluginErr != nil {
		return nil, s.pluginErr
	}
	return nil, wporg.ErrNotFound
}

// fakeIntegrityRuns stores copies, so the handler's goroutine never shares
// memory with a reader; pruned fires when a run is finished.
type fakeIntegrityRuns struct {
	mu     sync.Mutex
	runs   []models.WPIntegrityRun
	pruned chan string
}

func newFakeIntegrityRuns() *fakeIntegrityRuns {
	return &fakeIntegrityRuns{pruned: make(chan string, 4)}
}

func (r *fakeIntegrityRuns) Create(_ context.Context, run *models.WPIntegrityRun) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runs = append(r.runs, *run)
	return nil
}

func (r *fakeIntegrityRuns) Update(_ context.Context, run *models.WPIntegrityRun) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.runs {
		if r.runs[i].ID == run.ID {
			r.runs[i] = *run
		}
	}
	return nil
}

func (r *fakeIntegrityRuns) LatestForInstall(_ context.Context, installID string) (*models.WPIntegrityRun, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.runs) - 1; i >= 0; i-- {
		if r.runs[i].InstallID == installID {
			c := r.runs[i]
			return &c, nil
		}
	}
	return nil, repository.ErrNotFound
}

func (r *fakeIntegrityRuns) Prune(_ context.Context, installID string, _ int) error {
	r.pruned <- installID
	return nil
}

func (r *fakeIntegrityRuns) wait(t *testing.T) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	select {
	case id := <-r.pruned:
		for { // the busy mark goes right after Prune
			if _, busy := wpIntegrityBusy.Load(id); !busy {
				return
			}
			select {
			case <-deadline:
				t.Fatal("the install stayed busy")
			case <-time.After(5 * time.Millisecond):
			}
		}
	case <-deadline:
		t.Fatal("the check did not finish")
	}
}

const integrityInstallID = "01INSTALLINTEGRITY00000AAA"

func integrityRouter(t *testing.T, userID string, appType string, ag *fakeIntegrityAgent, runs *fakeIntegrityRuns, src *fakeWPSums) *gin.Engine {
	t.Helper()
	wpRepo, domRepo, userRepo := wpUserAndDomain()
	if err := wpRepo.Create(context.Background(), &models.WordPressInstall{
		ID: integrityInstallID, UserID: "user1", DomainID: "domain1", AppType: appType, Subdirectory: "blog", Status: "ready",
	}); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1")
	v1.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: userID})
		c.Next()
	})
	cfg := ApplicationHandlerConfig{
		ApplicationInstalls: wpRepo, Domains: domRepo, Users: userRepo,
		Databases: &mockDatabaseRepo{}, DatabaseUsers: &mockDatabaseUserRepo{}, DatabaseGrants: &mockDatabaseGrantRepo{},
		Packages: &mockPackageRepo{}, Apps: apps.New(),
	}
	if ag != nil {
		cfg.Agent = ag
	}
	if runs != nil {
		cfg.WPIntegrityRuns = runs
	}
	if src != nil {
		cfg.WPChecksums = src
	}
	RegisterApplicationRoutes(v1, cfg)
	return r
}

func integrityDo(t *testing.T, r *gin.Engine, method string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, "/api/v1/applications/"+integrityInstallID+"/integrity-check", nil))
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w.Code, body
}

func TestIntegrityCheck_RunsAndReports(t *testing.T) {
	ag := &fakeIntegrityAgent{
		inv: agentwire.WPIntegrityInventory{
			Version: "7.2", Locale: "de_DE",
			Plugins: []agentwire.WPIntegrityPlugin{
				{Slug: "akismet", Version: "5.7.2"},
				{Slug: "jabali-cache", Version: "1.0"},
				{Slug: "paid-thing", Version: "2.0"},
				{Slug: "no-header"},
			},
			MUPlugins: []string{"loader.php"},
		},
		report: func(p agentwire.WPIntegrityCompareParams) agentwire.WPIntegrityReport {
			rep := agentwire.WPIntegrityReport{}
			if p.Core != nil {
				rep.CoreChecked = len(p.Core)
				rep.Core = []agentwire.WPIntegrityFinding{{Path: "wp-includes/load.php", Issue: agentwire.WPIssueModified}}
			}
			for _, s := range p.Bundled {
				rep.Plugins = append(rep.Plugins, agentwire.WPIntegrityPluginReport{Slug: s, Checked: 3})
			}
			for s, f := range p.Plugins {
				rep.Plugins = append(rep.Plugins, agentwire.WPIntegrityPluginReport{Slug: s, Checked: len(f)})
			}
			return rep
		},
	}
	src := &fakeWPSums{
		core:     map[string]string{"index.php": "x", "wp-includes/load.php": "y"},
		fallback: true,
		plugins:  map[string]map[string][]string{"akismet@5.7.2": {"akismet.php": {"s"}}},
	}
	runs := newFakeIntegrityRuns()
	r := integrityRouter(t, "user1", "wordpress", ag, runs, src)

	code, body := integrityDo(t, r, "GET")
	if code != http.StatusOK || body["run"] != nil {
		t.Fatalf("GET before any check = %d %v, want 200 run:null", code, body)
	}
	code, body = integrityDo(t, r, "POST")
	if code != http.StatusAccepted {
		t.Fatalf("POST = %d %v", code, body)
	}
	if run, _ := body["run"].(map[string]any); run["state"] != "running" {
		t.Fatalf("POST run = %v, want state running", body["run"])
	}
	runs.wait(t)

	if ag.invPath != "/home/alice/domains/example.com/public_html/blog|alice" {
		t.Errorf("inventory asked for %q", ag.invPath)
	}
	if len(ag.calls) != 2 {
		t.Fatalf("compare calls = %d, want 2 (core+bundled, then plugins)", len(ag.calls))
	}
	if ag.calls[0].Core == nil || !ag.calls[0].CoreLocaleFallback || strings.Join(ag.calls[0].Bundled, ",") != "jabali-cache" || ag.calls[0].Plugins != nil {
		t.Errorf("first compare = %+v", ag.calls[0])
	}
	if len(ag.calls[1].Plugins) != 1 || ag.calls[1].Plugins["akismet"] == nil || ag.calls[1].Core != nil {
		t.Errorf("second compare = %+v", ag.calls[1])
	}

	code, body = integrityDo(t, r, "GET")
	if code != http.StatusOK {
		t.Fatalf("GET = %d", code)
	}
	raw, _ := json.Marshal(body["run"])
	var view wpIntegrityRunView
	if err := json.Unmarshal(raw, &view); err != nil || view.Result == nil {
		t.Fatalf("run = %s (%v)", raw, err)
	}
	res := view.Result
	if view.State != "done" || res.CoreStatus != wpStatusChanged || res.CoreChecked != 2 || len(res.Core) != 1 || !res.CoreLocaleFallback {
		t.Errorf("core part = state %s %+v", view.State, res)
	}
	want := map[string]string{
		"akismet":      "ok/wordpress.org/",
		"jabali-cache": "ok/jabali/",
		"paid-thing":   "unverified//" + wpWhyNotOnWPOrg,
		"no-header":    "unverified//" + wpWhyNoVersion,
	}
	if len(res.Plugins) != len(want) {
		t.Fatalf("plugins = %+v", res.Plugins)
	}
	for _, p := range res.Plugins {
		if got := p.Status + "/" + p.Source + "/" + p.Reason; got != want[p.Slug] {
			t.Errorf("plugin %s = %s, want %s", p.Slug, got, want[p.Slug])
		}
	}
	if strings.Join(res.MUPlugins, ",") != "loader.php" {
		t.Errorf("mu_plugins = %v", res.MUPlugins)
	}
}

func TestIntegrityCheck_OwnerScopeAndType(t *testing.T) {
	ag := &fakeIntegrityAgent{}
	runs := newFakeIntegrityRuns()
	r := integrityRouter(t, "intruder", "wordpress", ag, runs, &fakeWPSums{})
	for _, m := range []string{"POST", "GET"} {
		if code, body := integrityDo(t, r, m); code != http.StatusNotFound || body["error"] != "install_not_found" {
			t.Errorf("%s by another tenant = %d %v, want 404 install_not_found", m, code, body)
		}
	}
	if ag.invPath != "" || len(runs.runs) != 0 {
		t.Error("another tenant's request reached the agent or stored a run")
	}

	r = integrityRouter(t, "user1", "joomla", ag, runs, &fakeWPSums{})
	if code, body := integrityDo(t, r, "POST"); code != http.StatusBadRequest || body["error"] != "integrity_check_only_for_wordpress" {
		t.Errorf("POST on joomla = %d %v", code, body)
	}

	r = integrityRouter(t, "user1", "wordpress", ag, nil, nil)
	if code, _ := integrityDo(t, r, "POST"); code != http.StatusServiceUnavailable {
		t.Errorf("POST without a run store = %d, want 503", code)
	}
}

func TestIntegrityCheck_OneAtATime(t *testing.T) {
	ag := &fakeIntegrityAgent{block: make(chan struct{}), inv: agentwire.WPIntegrityInventory{Version: "7.2"}}
	runs := newFakeIntegrityRuns()
	r := integrityRouter(t, "user1", "wordpress", ag, runs, &fakeWPSums{core: map[string]string{"index.php": "x"}})
	if code, _ := integrityDo(t, r, "POST"); code != http.StatusAccepted {
		t.Fatalf("first POST = %d", code)
	}
	if code, body := integrityDo(t, r, "POST"); code != http.StatusConflict || body["error"] != "integrity_check_running" {
		t.Errorf("second POST while running = %d %v, want 409", code, body)
	}
	close(ag.block)
	runs.wait(t)
	if code, _ := integrityDo(t, r, "POST"); code != http.StatusAccepted {
		t.Errorf("POST after the first finished = %d, want 202", code)
	}
	runs.wait(t)
}

func TestRunWPIntegrityCheck_CoreLookup(t *testing.T) {
	ctx := context.Background()
	inv := agentwire.WPIntegrityInventory{Version: "7.2"}

	// WordPress.org down for the core: the check fails, nothing is compared.
	ag := &fakeIntegrityAgent{inv: inv}
	if _, err := runWPIntegrityCheck(ctx, ag, &fakeWPSums{coreErr: errors.New("dial tcp: timeout")}, "/p", "u"); err == nil || !strings.Contains(err.Error(), "WordPress.org") {
		t.Errorf("core lookup failure = %v, want an error naming WordPress.org", err)
	}
	if len(ag.calls) != 0 {
		t.Errorf("compared %d times after a failed lookup", len(ag.calls))
	}

	// A version WordPress.org has no list for: core unverified, still a report.
	ag = &fakeIntegrityAgent{inv: inv}
	res, err := runWPIntegrityCheck(ctx, ag, &fakeWPSums{coreErr: wporg.ErrNotFound}, "/p", "u")
	if err != nil || res.CoreStatus != wpStatusUnverified || len(ag.calls) != 0 {
		t.Errorf("unknown version = %+v %v, calls %d", res, err, len(ag.calls))
	}

	// A version string that can't go in a URL is never looked up.
	ag = &fakeIntegrityAgent{inv: agentwire.WPIntegrityInventory{Version: "7.2&x=1"}}
	res, err = runWPIntegrityCheck(ctx, ag, &fakeWPSums{coreErr: errors.New("must not be called")}, "/p", "u")
	if err != nil || res.CoreStatus != wpStatusUnverified {
		t.Errorf("bad version = %+v %v", res, err)
	}

	// A clean core is ok.
	ag = &fakeIntegrityAgent{inv: inv, report: func(p agentwire.WPIntegrityCompareParams) agentwire.WPIntegrityReport {
		return agentwire.WPIntegrityReport{CoreChecked: len(p.Core)}
	}}
	res, err = runWPIntegrityCheck(ctx, ag, &fakeWPSums{core: map[string]string{"index.php": "x"}}, "/p", "u")
	if err != nil || res.CoreStatus != wpStatusOK || res.CoreChecked != 1 {
		t.Errorf("clean core = %+v %v", res, err)
	}
}

func TestRunWPIntegrityCheck_PluginsBatchedAndLookupFailure(t *testing.T) {
	big := func(n int) map[string][]string {
		m := make(map[string][]string, n)
		for i := 0; i < n; i++ {
			m[fmt.Sprintf("f%d.php", i)] = []string{"s"}
		}
		return m
	}
	ag := &fakeIntegrityAgent{
		inv: agentwire.WPIntegrityInventory{Version: "7.2", Plugins: []agentwire.WPIntegrityPlugin{
			{Slug: "a", Version: "1"}, {Slug: "b", Version: "1"}, {Slug: "c", Version: "1"}, {Slug: "down", Version: "1"},
			{Slug: "jabali-cache", Version: "1"}, {Slug: "huge", Version: "1"},
		}},
		report: func(p agentwire.WPIntegrityCompareParams) agentwire.WPIntegrityReport {
			rep := agentwire.WPIntegrityReport{}
			for s, f := range p.Plugins {
				rep.Plugins = append(rep.Plugins, agentwire.WPIntegrityPluginReport{Slug: s, Checked: len(f),
					Findings: []agentwire.WPIntegrityFinding{{Path: "x.php", Issue: agentwire.WPIssueUnexpected}}})
			}
			return rep // no bundle on this host: jabali-cache gets no report
		},
	}
	src := &fakeWPSums{
		coreErr:   wporg.ErrNotFound,
		pluginErr: errors.New("connection reset"),
		plugins: map[string]map[string][]string{
			"a@1": big(wpIntegrityBatchFiles - 10), "b@1": big(15), "c@1": big(5),
			"huge@1": big(wpIntegrityMaxPluginFiles + 1),
		},
	}
	res, err := runWPIntegrityCheck(context.Background(), ag, src, "/p", "u")
	if err != nil {
		t.Fatal(err)
	}
	// core+bundled, then [a] (b would cross the line), then [b c]; huge never sent.
	if len(ag.calls) != 3 || len(ag.calls[1].Plugins) != 1 || ag.calls[1].Plugins["a"] == nil ||
		len(ag.calls[2].Plugins) != 2 || ag.calls[2].Plugins["c"] == nil {
		t.Fatalf("compare calls = %d", len(ag.calls))
	}
	for i, c := range ag.calls {
		n := 0
		for _, f := range c.Plugins {
			n += len(f)
		}
		if n > wpIntegrityBatchFiles || c.Plugins["huge"] != nil {
			t.Errorf("call %d sends %d plugin files (huge: %v)", i, n, c.Plugins["huge"] != nil)
		}
	}
	got := map[string]string{}
	for _, p := range res.Plugins {
		got[p.Slug] = p.Status + "/" + p.Reason
	}
	want := map[string]string{"a": "changed/", "b": "changed/", "c": "changed/",
		"down": "unverified/" + wpWhyLookupFailed, "jabali-cache": "unverified/" + wpWhyNoBundle,
		"huge": "unverified/" + wpWhyTooManyFiles}
	for s, w := range want {
		if got[s] != w {
			t.Errorf("plugin %s = %s, want %s", s, got[s], w)
		}
	}
}

func TestWPIntegrityRunViewAndFinish(t *testing.T) {
	now := time.Now()
	run := &models.WPIntegrityRun{ID: "r", InstallID: "view-test", State: models.WPIntegrityStateRunning, StartedAt: &now}
	wpIntegrityBusy.Store("view-test", true)
	if v := wpIntegrityView(run); v.State != models.WPIntegrityStateRunning {
		t.Errorf("a run this process is running shows %s", v.State)
	}
	wpIntegrityBusy.Delete("view-test")
	if v := wpIntegrityView(run); v.State != models.WPIntegrityStateFailed || v.Error == "" {
		t.Errorf("a running row no process runs (cut off by a restart) shows %s %q, want failed", v.State, v.Error)
	}

	finishWPIntegrityRun(run, nil, errors.New(strings.Repeat("e", 5000)))
	if run.State != models.WPIntegrityStateFailed || len(run.ErrorText) != 1000 || run.FinishedAt == nil {
		t.Errorf("failed finish = %s len %d", run.State, len(run.ErrorText))
	}

	huge := &WPIntegrityResult{MUPlugins: []string{strings.Repeat("m", wpIntegrityMaxReportSz)}}
	run = &models.WPIntegrityRun{}
	finishWPIntegrityRun(run, huge, nil)
	if run.State != models.WPIntegrityStateFailed || run.Result != nil {
		t.Errorf("oversized report stored: state %s", run.State)
	}

	run = &models.WPIntegrityRun{}
	finishWPIntegrityRun(run, &WPIntegrityResult{Version: "7.2", CoreStatus: wpStatusOK}, nil)
	if run.State != models.WPIntegrityStateDone || run.Result == nil || !strings.Contains(*run.Result, `"version":"7.2"`) {
		t.Errorf("done finish = %s %v", run.State, run.Result)
	}
}

func TestMakeRepairPreviewAllowlistAndCapability(t *testing.T) {
	now := time.Now().UTC()
	check := &models.WPIntegrityRun{ID: "check", FinishedAt: &now}
	result := &WPIntegrityResult{Version: "6.8", CoreLocaleFallback: true, Core: []agentwire.WPIntegrityFinding{
		{Path: "wp-includes/a.php", Issue: agentwire.WPIssueModified},
		{Path: "wp-config.php", Issue: agentwire.WPIssueModified},
		{Path: "wp-content/plugins/x.php", Issue: agentwire.WPIssueModified},
		{Path: ".htaccess", Issue: agentwire.WPIssueModified},
		{Path: "wp-includes/version.php", Issue: agentwire.WPIssueModified},
		{Path: "wp-admin/x.php", Issue: agentwire.WPIssueMissing},
	}}
	v := makeRepairPreview(check, result, authz.Caller{IsAdmin: true})
	if !v.CanRepair || len(v.Files) != 2 || len(v.Skipped) != 4 {
		t.Fatalf("preview=%+v", v)
	}
	if v.Files[0].Path != "wp-admin/x.php" || v.Files[1].Path != "wp-includes/a.php" {
		t.Fatalf("files=%+v", v.Files)
	}
	if v.Skipped[0].Path != ".htaccess" || v.Skipped[3].Path != "wp-includes/version.php" {
		t.Fatalf("skipped=%+v", v.Skipped)
	}
	if makeRepairPreview(check, result, authz.Caller{UserID: "owner"}).CanRepair {
		t.Fatal("owner can repair")
	}
}

func TestIntegrityCheck_WaitsForAFreeSlot(t *testing.T) {
	for i := 0; i < wpIntegrityParallel; i++ {
		wpIntegritySlots <- struct{}{} // other checks hold every slot
	}
	ag := &fakeIntegrityAgent{inv: agentwire.WPIntegrityInventory{Version: "7.2"}}
	runs := newFakeIntegrityRuns()
	r := integrityRouter(t, "user1", "wordpress", ag, runs, &fakeWPSums{coreErr: wporg.ErrNotFound})
	if code, _ := integrityDo(t, r, "POST"); code != http.StatusAccepted {
		t.Fatalf("POST = %d", code)
	}
	time.Sleep(50 * time.Millisecond)
	ag.mu.Lock()
	early := ag.invPath
	ag.mu.Unlock()
	if early != "" {
		t.Fatal("the check ran while every slot was taken")
	}
	for i := 0; i < wpIntegrityParallel; i++ {
		<-wpIntegritySlots
	}
	runs.wait(t)
	if ag.invPath == "" {
		t.Error("the check never ran after a slot freed")
	}
}

func TestIntegrityCheck_OneCheckPerAccount(t *testing.T) {
	wpIntegrityAccountBusy.Store("user1", true) // a check of another of user1's sites
	ag := &fakeIntegrityAgent{inv: agentwire.WPIntegrityInventory{Version: "7.2"}}
	runs := newFakeIntegrityRuns()
	r := integrityRouter(t, "user1", "wordpress", ag, runs, &fakeWPSums{coreErr: wporg.ErrNotFound})
	if code, body := integrityDo(t, r, "POST"); code != http.StatusConflict || body["error"] != "integrity_check_account_busy" {
		t.Errorf("POST while the account has a check running = %d %v, want 409 integrity_check_account_busy", code, body)
	}
	if _, busy := wpIntegrityBusy.Load(integrityInstallID); busy {
		t.Error("a refused POST left the install marked busy")
	}
	wpIntegrityAccountBusy.Delete("user1")
	if code, _ := integrityDo(t, r, "POST"); code != http.StatusAccepted {
		t.Fatalf("POST after the other check = %d", code)
	}
	runs.wait(t)
	if _, busy := wpIntegrityAccountBusy.Load("user1"); busy {
		t.Error("the account stayed busy after its check")
	}
}

// The hashing budget spans the whole check: each call gets what is left,
// and a check that has used it all stops.
func TestRunWPIntegrityCheck_ByteBudgetSpansCalls(t *testing.T) {
	ag := &fakeIntegrityAgent{
		inv: agentwire.WPIntegrityInventory{Version: "7.2", Plugins: []agentwire.WPIntegrityPlugin{
			{Slug: "a", Version: "1"}, {Slug: "b", Version: "1"},
		}},
		report: func(p agentwire.WPIntegrityCompareParams) agentwire.WPIntegrityReport {
			return agentwire.WPIntegrityReport{Hashed: 1 << 30}
		},
	}
	big := map[string][]string{}
	for i := 0; i < wpIntegrityBatchFiles; i++ {
		big[fmt.Sprintf("f%d.php", i)] = []string{"s"}
	}
	src := &fakeWPSums{core: map[string]string{"index.php": "x"}, plugins: map[string]map[string][]string{"a@1": big, "b@1": big}}
	_, err := runWPIntegrityCheck(context.Background(), ag, src, "/p", "u")
	if !errors.Is(err, errWPCheckTooBig) {
		t.Fatalf("err = %v, want errWPCheckTooBig", err)
	}
	if len(ag.calls) != 2 || ag.calls[0].MaxBytes != wpIntegrityMaxCheckBytes || ag.calls[1].MaxBytes != 1<<30 {
		t.Errorf("calls = %d, max_bytes %v", len(ag.calls), func() (m []int64) {
			for _, c := range ag.calls {
				m = append(m, c.MaxBytes)
			}
			return
		}())
	}
}
