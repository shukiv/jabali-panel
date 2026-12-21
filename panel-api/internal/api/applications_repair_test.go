package api

import (
	"archive/zip"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/apps"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/wporg"
	"github.com/gin-gonic/gin"
)

type fakeRepairRuns struct {
	mu      sync.Mutex
	runs    []models.WPRepairRun
	updated chan models.WPRepairRun
}

func newFakeRepairRuns() *fakeRepairRuns {
	return &fakeRepairRuns{updated: make(chan models.WPRepairRun, 8)}
}
func (r *fakeRepairRuns) Create(_ context.Context, run *models.WPRepairRun) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runs = append(r.runs, *run)
	return nil
}
func (r *fakeRepairRuns) Update(_ context.Context, run *models.WPRepairRun) error {
	r.mu.Lock()
	for i := range r.runs {
		if r.runs[i].ID == run.ID {
			r.runs[i] = *run
		}
	}
	r.mu.Unlock()
	r.updated <- *run
	return nil
}
func (r *fakeRepairRuns) LatestForInstall(_ context.Context, id string) (*models.WPRepairRun, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.runs) - 1; i >= 0; i-- {
		if r.runs[i].InstallID == id {
			v := r.runs[i]
			return &v, nil
		}
	}
	return nil, repository.ErrNotFound
}
func (r *fakeRepairRuns) Prune(context.Context, string, int) error { return nil }

type repairTestChecks struct {
	sums            map[string]string
	fallback        bool
	coreErr         error
	release         *wporg.Client
	files           map[string][]byte
	skips           map[string]string
	requestedLocale chan string
}

func (s *repairTestChecks) Core(context.Context, string, string) (map[string]string, bool, error) {
	return s.sums, s.fallback, s.coreErr
}
func (*repairTestChecks) Plugin(context.Context, string, string) (map[string][]string, error) {
	return nil, wporg.ErrNotFound
}
func (s *repairTestChecks) CoreFiles(ctx context.Context, v, l string, w map[string]string) (map[string][]byte, map[string]string, error) {
	if s.release != nil {
		if s.requestedLocale != nil {
			s.requestedLocale <- l
		}
		return s.release.CoreFiles(ctx, v, l, w)
	}
	got := map[string][]byte{}
	skips := map[string]string{}
	for p := range w {
		if b, ok := s.files[p]; ok {
			got[p] = b
		} else if why := s.skips[p]; why != "" {
			skips[p] = why
		} else {
			skips[p] = "not_in_release"
		}
	}
	return got, skips, nil
}

type fakeRepairAgent struct {
	mu          sync.Mutex
	inv         agentwire.WPIntegrityInventory
	reports     map[string]agentwire.WPRepairFileResult
	calls       []agentwire.WPIntegrityRepairParams
	pause       <-chan struct{}
	started     chan struct{}
	repairErr   error
	failCall    int
	repairCount int
}

func (a *fakeRepairAgent) Call(ctx context.Context, cmd string, p any) (json.RawMessage, error) {
	if a.pause != nil {
		if a.started != nil {
			select {
			case a.started <- struct{}{}:
			default:
			}
		}
		select {
		case <-a.pause:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch cmd {
	case agentwire.WPIntegrityInventoryCmd:
		return json.Marshal(a.inv)
	case agentwire.WPIntegrityRepairCmd:
		rp := p.(agentwire.WPIntegrityRepairParams)
		a.calls = append(a.calls, rp)
		a.repairCount++
		if a.repairErr != nil && (a.failCall == 0 || a.repairCount == a.failCall) {
			return nil, a.repairErr
		}
		out := agentwire.WPIntegrityRepairReport{}
		for _, f := range rp.Files {
			if r, ok := a.reports[f.Path]; ok {
				out.Files = append(out.Files, r)
			} else {
				out.Files = append(out.Files, agentwire.WPRepairFileResult{Path: f.Path, Outcome: agentwire.WPRepairReplaced})
			}
		}
		return json.Marshal(out)
	default:
		return nil, fmt.Errorf("unexpected command %s", cmd)
	}
}

func repairHTTPRouter(t *testing.T, claims *auth.AccessClaims, checks repository.WPIntegrityRunRepository, repairs repository.WPRepairRunRepository, ag *fakeRepairAgent, source WPChecksumSource) *gin.Engine {
	t.Helper()
	wpRepo, domRepo, userRepo := wpUserAndDomain()
	if err := wpRepo.Create(context.Background(), &models.WordPressInstall{ID: integrityInstallID, UserID: "user1", DomainID: "domain1", AppType: "wordpress", Subdirectory: "blog", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1")
	v1.Use(func(c *gin.Context) { ginctx.SetClaims(c, claims); c.Next() })
	cfg := ApplicationHandlerConfig{ApplicationInstalls: wpRepo, Domains: domRepo, Users: userRepo, Databases: &mockDatabaseRepo{}, DatabaseUsers: &mockDatabaseUserRepo{}, DatabaseGrants: &mockDatabaseGrantRepo{}, Packages: &mockPackageRepo{}, Apps: apps.New(), WPIntegrityRuns: checks, WPRepairRuns: repairs, WPChecksums: source, Agent: ag}
	RegisterApplicationRoutes(v1, cfg)
	return r
}
func seedRepairCheck(r *fakeIntegrityRuns, core []agentwire.WPIntegrityFinding, fallback bool) string {
	data, _ := json.Marshal(WPIntegrityResult{Version: "6.8", Locale: "de_DE", CoreLocaleFallback: fallback, Core: core})
	s := string(data)
	at := time.Now().UTC()
	run := models.WPIntegrityRun{ID: "01CHECK00000000000000000000", InstallID: integrityInstallID, State: models.WPIntegrityStateDone, Result: &s, FinishedAt: &at}
	r.runs = append(r.runs, run)
	return run.ID
}
func repairRequest(t *testing.T, r *gin.Engine, method, suffix, body string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, "/api/v1/applications/"+integrityInstallID+suffix, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}
func basicRepairSource() *repairTestChecks {
	return &repairTestChecks{sums: map[string]string{"wp-includes/a.php": strings.Repeat("a", 32)}, files: map[string][]byte{"wp-includes/a.php": []byte("official")}}
}

func TestRepairPreviewEndpointNoDoneRunAndCapabilities(t *testing.T) {
	checks := newFakeIntegrityRuns()
	repairs := newFakeRepairRuns()
	src := basicRepairSource()
	findings := []agentwire.WPIntegrityFinding{{Path: "wp-includes/a.php", Issue: agentwire.WPIssueModified}}
	claims := &auth.AccessClaims{UserID: "user1"}
	r := repairHTTPRouter(t, claims, checks, repairs, &fakeRepairAgent{}, src)
	if code, b := repairRequest(t, r, "GET", "/integrity-repair/preview", ""); code != http.StatusNotFound || b["error"] != "no_integrity_check" {
		t.Fatalf("no check = %d %v", code, b)
	}
	seedRepairCheck(checks, findings, false)
	for _, tc := range []struct {
		name   string
		claims *auth.AccessClaims
		want   bool
	}{{"admin acting as customer", &auth.AccessClaims{UserID: "user1", ImpersonatedBy: "admin", ImpersonatorIsAdmin: true}, true}, {"reseller acting as customer", &auth.AccessClaims{UserID: "user1", IsReseller: true, ImpersonatedBy: "reseller"}, false}} {
		t.Run(tc.name, func(t *testing.T) {
			r := repairHTTPRouter(t, tc.claims, checks, repairs, &fakeRepairAgent{}, src)
			code, b := repairRequest(t, r, "GET", "/integrity-repair/preview", "")
			if code != 200 || b["can_repair"] != tc.want {
				t.Fatalf("preview=%d %v", code, b)
			}
		})
	}
}

func TestRepairPostAuthorizationAndValidation(t *testing.T) {
	findings := []agentwire.WPIntegrityFinding{{Path: "wp-includes/a.php", Issue: agentwire.WPIssueModified}}
	tests := []struct {
		name   string
		claims *auth.AccessClaims
		body   string
		want   int
		err    string
	}{
		{"owner", &auth.AccessClaims{UserID: "user1"}, `{"integrity_run_id":"01CHECK00000000000000000000"}`, 403, "repair_admin_only"},
		{"reseller acting as customer", &auth.AccessClaims{UserID: "user1", ImpersonatedBy: "reseller", IsReseller: true}, `{"integrity_run_id":"01CHECK00000000000000000000"}`, 403, "repair_admin_only"},
		{"bad body", &auth.AccessClaims{UserID: "admin", IsAdmin: true}, `{`, 400, "invalid_request"},
		{"stale id", &auth.AccessClaims{UserID: "admin", IsAdmin: true}, `{"integrity_run_id":"stale"}`, 409, "integrity_run_stale"},
		{"nothing to repair", &auth.AccessClaims{UserID: "admin", IsAdmin: true}, `{"integrity_run_id":"01CHECK00000000000000000000"}`, 409, "nothing_to_repair"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			checks := newFakeIntegrityRuns()
			if tc.name != "nothing to repair" {
				seedRepairCheck(checks, findings, false)
			} else {
				seedRepairCheck(checks, nil, false)
			}
			r := repairHTTPRouter(t, tc.claims, checks, newFakeRepairRuns(), &fakeRepairAgent{}, basicRepairSource())
			code, b := repairRequest(t, r, "POST", "/integrity-repair", tc.body)
			if code != tc.want || b["error"] != tc.err {
				t.Errorf("%s = %d %v", tc.name, code, b)
			}
		})
	}
	checks := newFakeIntegrityRuns()
	seedRepairCheck(checks, findings, false)
	runs := newFakeRepairRuns()
	admin := &auth.AccessClaims{UserID: "admin", IsAdmin: true}
	src := basicRepairSource()
	r := repairHTTPRouter(t, admin, checks, runs, &fakeRepairAgent{}, src)
	wpIntegrityBusy.Store(integrityInstallID, true)
	code, b := repairRequest(t, r, "POST", "/integrity-repair", `{"integrity_run_id":"01CHECK00000000000000000000"}`)
	wpIntegrityBusy.Delete(integrityInstallID)
	if code != 409 || b["error"] != "integrity_check_running" {
		t.Fatalf("check busy = %d %v", code, b)
	}
	gate := make(chan struct{})
	started := make(chan struct{}, 4)
	ag := &fakeRepairAgent{inv: agentwire.WPIntegrityInventory{Version: "6.8", Locale: "de_DE"}, pause: gate, started: started}
	actingAdmin := &auth.AccessClaims{UserID: "user1", ImpersonatedBy: "admin", ImpersonatorIsAdmin: true}
	r = repairHTTPRouter(t, actingAdmin, checks, runs, ag, src)
	code, b = repairRequest(t, r, "POST", "/integrity-repair", `{"integrity_run_id":"01CHECK00000000000000000000"}`)
	if code != 202 {
		t.Fatalf("admin = %d %v", code, b)
	}
	runs.mu.Lock()
	requestedBy := runs.runs[0].RequestedBy
	runs.mu.Unlock()
	if requestedBy != "admin" {
		t.Fatalf("requested_by=%q, want impersonating admin", requestedBy)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("repair job did not start")
	}
	if code, b = integrityDo(t, r, "POST"); code != 409 || b["error"] != "integrity_repair_running" {
		t.Fatalf("check during repair = %d %v", code, b)
	}
	close(gate)
	select {
	case <-runs.updated:
	case <-time.After(2 * time.Second):
		t.Fatal("repair did not finish")
	}
}

func makeReleaseArchive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var b strings.Builder
	zw := zip.NewWriter(&b)
	for name, data := range files {
		w, e := zw.Create(name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = w.Write(data); e != nil {
			t.Fatal(e)
		}
	}
	if e := zw.Close(); e != nil {
		t.Fatal(e)
	}
	return []byte(b.String())
}
func md5String(b []byte) string { h := md5.Sum(b); return hex.EncodeToString(h[:]) }
func newReleaseClient(t *testing.T, files map[string][]byte) *wporg.Client {
	t.Helper()
	archive := makeReleaseArchive(t, files)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".zip") {
			_, _ = w.Write(archive)
			return
		}
		_, _ = io.WriteString(w, `{"checksums":{}}`)
	}))
	t.Cleanup(srv.Close)
	c := wporg.New()
	c.HTTP = srv.Client()
	c.ReleaseBase = srv.URL + "/release/"
	return c
}

func TestRunWPIntegrityRepairVersionChangedAndFallback(t *testing.T) {
	checks := &repairTestChecks{sums: map[string]string{"wp-includes/a.php": md5String([]byte("a"))}}
	run := &models.WPRepairRun{ID: "repair"}
	prior := &WPIntegrityResult{Version: "6.8", Locale: "de_DE"}
	ag := &fakeRepairAgent{inv: agentwire.WPIntegrityInventory{Version: "6.9", Locale: "de_DE"}}
	err := runWPIntegrityRepair(context.Background(), ag, checks, checks, run, "/p", "u", prior, []repairPreviewFile{{Path: "wp-includes/a.php", Issue: agentwire.WPIssueModified}})
	finishWPRepair(run, nil, err)
	if run.State != "failed" || run.ErrorText != "The site's WordPress version changed since the check. Run the check again." {
		t.Fatalf("run=%+v", run)
	}
	content := []byte("official")
	archiveClient := newReleaseClient(t, map[string][]byte{"wordpress/wp-includes/a.php": content})
	requested := make(chan string, 1)
	checks = &repairTestChecks{sums: map[string]string{"wp-includes/a.php": md5String(content)}, fallback: true, release: archiveClient, requestedLocale: requested}
	prior = &WPIntegrityResult{Version: "6.8", Locale: "de_DE", CoreLocaleFallback: true}
	ag = &fakeRepairAgent{inv: agentwire.WPIntegrityInventory{Version: "6.8", Locale: "de_DE"}}
	run = &models.WPRepairRun{ID: "repair"}
	if err := runWPIntegrityRepair(context.Background(), ag, checks, checks, run, "/p", "u", prior, []repairPreviewFile{{Path: "wp-includes/a.php", Issue: agentwire.WPIssueModified}}); err != nil {
		t.Fatal(err)
	}
	if got := <-requested; got != "en_US" {
		t.Fatalf("release locale=%q", got)
	}
	changedFallback := &repairTestChecks{sums: checks.sums, fallback: false, files: checks.files}
	run = &models.WPRepairRun{ID: "repair"}
	err = runWPIntegrityRepair(context.Background(), ag, changedFallback, changedFallback, run, "/p", "u", prior, []repairPreviewFile{{Path: "wp-includes/a.php", Issue: agentwire.WPIssueModified}})
	finishWPRepair(run, nil, err)
	if run.State != "failed" || run.ErrorText != "The WordPress.org checksums changed since the check. Run the check again." {
		t.Fatalf("fallback change run=%+v", run)
	}
}

func TestRunWPIntegrityRepairChunksMergesAndSanitizes(t *testing.T) {
	content := []byte(strings.Repeat("z", 3<<20))
	sums := map[string]string{}
	files := map[string][]byte{}
	findings := make([]repairPreviewFile, 3)
	for i := range findings {
		p := fmt.Sprintf("wp-includes/%d.php", i)
		sums[p] = md5String(content)
		files[p] = content
		findings[i] = repairPreviewFile{Path: p, Issue: agentwire.WPIssueModified}
	}
	src := &repairTestChecks{sums: sums, files: files}
	ag := &fakeRepairAgent{inv: agentwire.WPIntegrityInventory{Version: "6.8"}}
	run := &models.WPRepairRun{ID: "same-repair-id"}
	prior := &WPIntegrityResult{Version: "6.8"}
	if err := runWPIntegrityRepair(context.Background(), ag, src, src, run, "/p", "u", prior, findings); err != nil {
		t.Fatal(err)
	}
	if len(ag.calls) != 3 {
		t.Fatalf("repair calls=%d, want 3", len(ag.calls))
	}
	for _, call := range ag.calls {
		if call.RepairID != run.ID || len(call.Files) != 1 || len(call.Files[0].Content) > 4<<20 || call.Files[0].Expect != agentwire.WPIssueModified {
			t.Fatalf("bad chunk: %+v", call)
		}
	}

	bad := &fakeRepairAgent{inv: agentwire.WPIntegrityInventory{Version: "6.8"}, repairErr: errors.New("failure" + strings.Repeat("x", 1300) + "\x00\x1b")}
	run = &models.WPRepairRun{ID: "error"}
	err := runWPIntegrityRepair(context.Background(), bad, src, src, run, "/p", "u", prior, findings)
	finishWPRepair(run, nil, err)
	if run.State != "failed" || strings.ContainsAny(run.ErrorText, "\x00\x1b") || len(run.ErrorText) != 1024 {
		t.Fatalf("sanitized run=%+v", run)
	}
}

func TestRepairPanelSkipsMergeSortedCountedAndBusySlot(t *testing.T) {
	b := []byte("b")
	c := []byte("c")
	paths := []repairPreviewFile{{Path: "wp-includes/a.php", Issue: agentwire.WPIssueModified}, {Path: "wp-includes/b.php", Issue: agentwire.WPIssueModified}, {Path: "wp-includes/c.php", Issue: agentwire.WPIssueMissing}}
	sums := map[string]string{paths[1].Path: md5String(b), paths[2].Path: md5String(c)}
	src := &repairTestChecks{sums: sums, files: map[string][]byte{paths[2].Path: c}, skips: map[string]string{paths[1].Path: "release_checksum_mismatch"}}
	ag := &fakeRepairAgent{inv: agentwire.WPIntegrityInventory{Version: "6.8"}, reports: map[string]agentwire.WPRepairFileResult{paths[2].Path: {Path: paths[2].Path, Outcome: agentwire.WPRepairCreated}}}
	run := &models.WPRepairRun{ID: "repair"}
	prior := &WPIntegrityResult{Version: "6.8"}
	if err := runWPIntegrityRepair(context.Background(), ag, src, src, run, "/p", "u", prior, paths); err != nil {
		t.Fatal(err)
	}
	var got repairResult
	if err := json.Unmarshal([]byte(*run.Result), &got); err != nil {
		t.Fatal(err)
	}
	if got.Counts.Refused != 2 || got.Counts.Created != 1 || len(got.Files) != 3 {
		t.Fatalf("result=%+v", got)
	}
	ordered := []string{got.Files[0].Path, got.Files[1].Path, got.Files[2].Path}
	if !sort.StringsAreSorted(ordered) || got.Files[0].Reason != "not_in_checksums" || got.Files[1].Reason != "release_checksum_mismatch" {
		t.Fatalf("files=%+v", got.Files)
	}
	for len(wpIntegritySlots) < cap(wpIntegritySlots) {
		wpIntegritySlots <- struct{}{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	err := runWPRepairWithSlot(ctx, func() error { return nil })
	for len(wpIntegritySlots) > 0 {
		<-wpIntegritySlots
	}
	if err == nil || err.Error() != "other checks kept the server busy; run it again" {
		t.Fatalf("slot error=%v", err)
	}
	busyRun := &models.WPRepairRun{}
	finishWPRepair(busyRun, nil, err)
	if busyRun.State != models.WPRepairStateFailed || busyRun.ErrorText != "other checks kept the server busy; run it again" {
		t.Fatalf("busy run=%+v", busyRun)
	}
}

func TestRunWPIntegrityRepairKeepsEarlierChunkResultsOnFailure(t *testing.T) {
	content := []byte(strings.Repeat("q", 3<<20))
	findings := []repairPreviewFile{{Path: "wp-includes/a.php", Issue: agentwire.WPIssueModified}, {Path: "wp-includes/b.php", Issue: agentwire.WPIssueMissing}}
	src := &repairTestChecks{sums: map[string]string{findings[0].Path: md5String(content), findings[1].Path: md5String(content)}, files: map[string][]byte{findings[0].Path: content, findings[1].Path: content}}
	ag := &fakeRepairAgent{inv: agentwire.WPIntegrityInventory{Version: "6.8"}, repairErr: errors.New("second failed\x00\x1b"), failCall: 2}
	run := &models.WPRepairRun{ID: "partial"}
	err := runWPIntegrityRepair(context.Background(), ag, src, src, run, "/p", "u", &WPIntegrityResult{Version: "6.8"}, findings)
	finishWPRepair(run, nil, err)
	if run.State != models.WPRepairStateFailed || strings.ContainsAny(run.ErrorText, "\x00\x1b") || len(run.ErrorText) > 1024 || !strings.Contains(run.ErrorText, "second failed") {
		t.Fatalf("failed run=%+v", run)
	}
	if run.Result == nil {
		t.Fatal("partial result was lost")
	}
	var result repairResult
	if err := json.Unmarshal([]byte(*run.Result), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Files) != 1 || result.Files[0].Path != findings[0].Path || result.Counts.Replaced != 1 {
		t.Fatalf("partial result=%+v", result)
	}
}

func TestFinishWPRepairTruncatesErrorAtRuneBoundary(t *testing.T) {
	prefix := strings.Repeat("a", 1023)
	var run models.WPRepairRun
	finishWPRepair(&run, nil, errors.New(prefix+"é more"))
	if len(run.ErrorText) > 1024 || !utf8.ValidString(run.ErrorText) {
		t.Fatalf("error text has %d bytes, valid UTF-8: %t", len(run.ErrorText), utf8.ValidString(run.ErrorText))
	}
	if run.ErrorText != prefix {
		t.Fatalf("error text has %d bytes, want %d", len(run.ErrorText), len(prefix))
	}
}

func TestRepairInterruptedRunView(t *testing.T) {
	wpRepairBusy.Delete(integrityInstallID)
	view := repairViewOf(&models.WPRepairRun{ID: "r", InstallID: integrityInstallID, State: models.WPRepairStateRunning})
	if view.State != "failed" || view.Error != "the repair was interrupted; run the check again" {
		t.Fatalf("view=%+v", view)
	}
}
