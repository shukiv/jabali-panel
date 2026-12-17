package api

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// JAB-11 fleet: in-memory cache-doctor run repo for the sweep executor tests.
type memDoctorRunRepo struct {
	runs map[string]*models.CacheDoctorRun
}

func newMemDoctorRunRepo() *memDoctorRunRepo {
	return &memDoctorRunRepo{runs: map[string]*models.CacheDoctorRun{}}
}
func (m *memDoctorRunRepo) Create(_ context.Context, run *models.CacheDoctorRun) error {
	cp := *run
	m.runs[run.ID] = &cp
	return nil
}
func (m *memDoctorRunRepo) Update(_ context.Context, run *models.CacheDoctorRun) error {
	cp := *run
	m.runs[run.ID] = &cp
	return nil
}
func (m *memDoctorRunRepo) Get(_ context.Context, id string) (*models.CacheDoctorRun, error) {
	if r, ok := m.runs[id]; ok {
		cp := *r
		return &cp, nil
	}
	return nil, repository.ErrNotFound
}
func (m *memDoctorRunRepo) ListRecent(_ context.Context, _ int) ([]models.CacheDoctorRun, error) {
	out := make([]models.CacheDoctorRun, 0, len(m.runs))
	for _, r := range m.runs {
		out = append(out, *r)
	}
	return out, nil
}
func (m *memDoctorRunRepo) CountActive(_ context.Context) (int64, error) {
	var n int64
	for _, r := range m.runs {
		if r.State == models.CacheDoctorStateQueued || r.State == models.CacheDoctorStateRunning {
			n++
		}
	}
	return n, nil
}

func doctorTestHandler(t *testing.T, ag *mockAgent) (*wordPressHandler, *memDoctorRunRepo, *mockWordPressInstallRepo) {
	t.Helper()
	wpRepo, domainRepo, userRepo := wpUserAndDomain()
	domainRepo.domains["domain1"].CacheEnabled = true
	runs := newMemDoctorRunRepo()
	h := &wordPressHandler{cfg: ApplicationHandlerConfig{
		ApplicationInstalls: wpRepo,
		Domains:             domainRepo,
		Users:               userRepo,
		Agent:               ag,
		CacheDoctorRuns:     runs,
	}}
	return h, runs, wpRepo
}

func seedDoctorCacheInstall(wpRepo *mockWordPressInstallRepo, id string) {
	wpRepo.installs = map[string]*models.WordPressInstall{
		id: {ID: id, UserID: "user1", DomainID: "domain1", AppType: "wordpress", CacheEnabled: true, Status: "ready"},
	}
}

func TestCacheDoctorSweep_DetectsDrift(t *testing.T) {
	ag := &mockAgent{}
	ag.callFn = func(_ context.Context, command string, _ any) (json.RawMessage, error) {
		if command == "wordpress.cache_health" {
			return json.RawMessage(`{"healthy": false, "detail": "plugin inactive"}`), nil
		}
		return json.RawMessage(`{}`), nil
	}
	h, runs, wpRepo := doctorTestHandler(t, ag)
	seedDoctorCacheInstall(wpRepo, "inst1")

	run := &models.CacheDoctorRun{ID: "run1", Kind: models.CacheDoctorKindDoctor, State: models.CacheDoctorStateQueued}
	_ = runs.Create(context.Background(), run)
	h.runCacheDoctorSweep("run1", models.CacheDoctorKindDoctor, "admin1")

	got, _ := runs.Get(context.Background(), "run1")
	if got.State != models.CacheDoctorStateDone {
		t.Fatalf("state = %q, want done", got.State)
	}
	if got.Total != 1 || got.Checked != 1 || got.Drifted != 1 {
		t.Errorf("counts total/checked/drifted = %d/%d/%d, want 1/1/1", got.Total, got.Checked, got.Drifted)
	}
	if got.Repaired != 0 {
		t.Errorf("doctor kind must not repair, got repaired=%d", got.Repaired)
	}
	var items []models.CacheDoctorItem
	if err := json.Unmarshal(got.Results, &items); err != nil || len(items) != 1 {
		t.Fatalf("results: %v (%d items)", err, len(items))
	}
	if !items[0].Drifted || items[0].InstallID != "inst1" {
		t.Errorf("item wrong: %+v", items[0])
	}
}

func TestCacheDoctorRepair_SkipsInstallWhenDomainCacheOff(t *testing.T) {
	ag := &mockAgent{}
	h, runs, wpRepo := doctorTestHandler(t, ag)
	seedDoctorCacheInstall(wpRepo, "inst-off")
	h.cfg.Domains.(*mockDomainRepo).domains["domain1"].CacheEnabled = false
	run := &models.CacheDoctorRun{ID: "run-off", Kind: models.CacheDoctorKindRepair, State: models.CacheDoctorStateQueued}
	_ = runs.Create(context.Background(), run)
	if err := SweepCacheDoctor(context.Background(), h.cfg, run, "admin1"); err != nil {
		t.Fatal(err)
	}
	got, _ := runs.Get(context.Background(), "run-off")
	if ag.callCount != 0 || got.Checked != 0 || got.Total != 0 || got.Drifted != 0 || got.Failed != 0 {
		t.Fatalf("off-domain run made calls or counted work: calls=%d run=%+v", ag.callCount, got)
	}
	var items []models.CacheDoctorItem
	if err := json.Unmarshal(got.Results, &items); err != nil || len(items) != 1 {
		t.Fatalf("results: %v (%d items)", err, len(items))
	}
	if !items[0].Skipped || items[0].SkipReason != "domain page cache is off" || items[0].Drifted || items[0].Error != "" {
		t.Fatalf("item = %+v", items[0])
	}
}

type failingDoctorDomainRepo struct {
	*mockDomainRepo
	err error
}

func (m *failingDoctorDomainRepo) FindByID(context.Context, string) (*models.Domain, error) {
	return nil, m.err
}

func TestCacheDoctorRepair_SkipsInstallWhenDomainLookupFails(t *testing.T) {
	ag := &mockAgent{}
	h, runs, wpRepo := doctorTestHandler(t, ag)
	seedDoctorCacheInstall(wpRepo, "inst-domain-error")
	h.cfg.Domains = &failingDoctorDomainRepo{mockDomainRepo: h.cfg.Domains.(*mockDomainRepo), err: errors.New("db unavailable")}
	run := &models.CacheDoctorRun{ID: "run-domain-error", Kind: models.CacheDoctorKindRepair, State: models.CacheDoctorStateQueued}
	_ = runs.Create(context.Background(), run)
	if err := SweepCacheDoctor(context.Background(), h.cfg, run, "admin1"); err != nil {
		t.Fatal(err)
	}
	got, _ := runs.Get(context.Background(), "run-domain-error")
	if ag.callCount != 0 || got.Checked != 0 || got.Total != 0 || got.Drifted != 0 || got.Failed != 0 {
		t.Fatalf("lookup-error run made calls or counted work: calls=%d run=%+v", ag.callCount, got)
	}
	var items []models.CacheDoctorItem
	if err := json.Unmarshal(got.Results, &items); err != nil || len(items) != 1 {
		t.Fatalf("results: %v (%d items)", err, len(items))
	}
	if !items[0].Skipped || items[0].SkipReason != "domain lookup failed" || items[0].Error != "" {
		t.Fatalf("item = %+v", items[0])
	}
}

func TestCacheDoctorSweep_HealthySkipsDrift(t *testing.T) {
	ag := &mockAgent{}
	ag.callFn = func(_ context.Context, command string, _ any) (json.RawMessage, error) {
		if command == "wordpress.cache_stale_options" {
			return json.RawMessage(`{"checked":true,"ext":true,"stale":0,"names":[],"repaired":false}`), nil
		}
		return json.RawMessage(`{"healthy": true, "detail": "ok"}`), nil
	}
	h, runs, wpRepo := doctorTestHandler(t, ag)
	seedDoctorCacheInstall(wpRepo, "inst1")

	run := &models.CacheDoctorRun{ID: "run2", Kind: models.CacheDoctorKindDoctor, State: models.CacheDoctorStateQueued}
	_ = runs.Create(context.Background(), run)
	h.runCacheDoctorSweep("run2", models.CacheDoctorKindDoctor, "admin1")

	got, _ := runs.Get(context.Background(), "run2")
	if got.Drifted != 0 || got.Failed != 0 {
		t.Errorf("healthy install: drifted/failed = %d/%d, want 0/0", got.Drifted, got.Failed)
	}
}

func TestCacheDoctorSweep_StaleOptionsCountAsDrift(t *testing.T) {
	ag := &mockAgent{}
	var staleRepair bool
	var staleCalled bool
	ag.callFn = func(_ context.Context, command string, params any) (json.RawMessage, error) {
		switch command {
		case "wordpress.cache_health":
			return json.RawMessage(`{"healthy":true,"detail":"Success: Cache verified: Redis reachable"}`), nil
		case "wordpress.cache_stale_options":
			staleCalled = true
			staleRepair = params.(map[string]any)["repair"].(bool)
			return json.RawMessage(`{"checked":true,"ext":true,"stale":2,"names":["a","b"],"repaired":false}`), nil
		default:
			return json.RawMessage(`{}`), nil
		}
	}
	h, runs, wpRepo := doctorTestHandler(t, ag)
	seedDoctorCacheInstall(wpRepo, "inst-stale")
	run := &models.CacheDoctorRun{ID: "run-stale", Kind: models.CacheDoctorKindDoctor, State: models.CacheDoctorStateQueued}
	_ = runs.Create(context.Background(), run)
	h.runCacheDoctorSweep("run-stale", models.CacheDoctorKindDoctor, "admin1")
	got, _ := runs.Get(context.Background(), "run-stale")
	var items []models.CacheDoctorItem
	if err := json.Unmarshal(got.Results, &items); err != nil || len(items) != 1 {
		t.Fatalf("results: %v (%d items)", err, len(items))
	}
	if !staleCalled || staleRepair || got.Drifted != 1 || got.Failed != 0 || items[0].StaleOptions != 2 || !items[0].Drifted || items[0].Error != "" {
		t.Fatalf("stale check: called=%v repair=%v run=%+v item=%+v", staleCalled, staleRepair, got, items[0])
	}
	if len(items[0].StaleOptionNames) != 2 || items[0].StaleOptionNames[0] != "a" || items[0].StaleOptionNames[1] != "b" {
		t.Fatalf("stale names = %v", items[0].StaleOptionNames)
	}
}

func TestCacheDoctorRepair_StaleOnlyDoesNotReprovision(t *testing.T) {
	ag := &mockAgent{}
	var staleRepair bool
	ag.callFn = func(_ context.Context, command string, params any) (json.RawMessage, error) {
		switch command {
		case "wordpress.cache_health":
			return json.RawMessage(`{"healthy":true,"detail":"ok"}`), nil
		case "wordpress.cache_stale_options":
			staleRepair = params.(map[string]any)["repair"].(bool)
			return json.RawMessage(`{"checked":true,"ext":true,"stale":1,"names":["a"],"repaired":true}`), nil
		default:
			return json.RawMessage(`{}`), nil
		}
	}
	h, runs, wpRepo := doctorTestHandler(t, ag)
	seedDoctorCacheInstall(wpRepo, "inst-stale-repair")
	setCalls := 0
	previousSet := cacheDoctorSetApplicationCache
	cacheDoctorSetApplicationCache = func(context.Context, ApplicationHandlerConfig, string, bool, bool, string) error {
		setCalls++
		return nil
	}
	t.Cleanup(func() { cacheDoctorSetApplicationCache = previousSet })

	run := &models.CacheDoctorRun{ID: "run-stale-repair", Kind: models.CacheDoctorKindRepair, State: models.CacheDoctorStateQueued}
	_ = runs.Create(context.Background(), run)
	h.runCacheDoctorSweep(run.ID, models.CacheDoctorKindRepair, "admin1")
	got, _ := runs.Get(context.Background(), run.ID)
	var items []models.CacheDoctorItem
	if err := json.Unmarshal(got.Results, &items); err != nil || len(items) != 1 {
		t.Fatalf("results: %v (%d items)", err, len(items))
	}
	if !staleRepair || setCalls != 0 || got.Repaired != 1 || !items[0].Repaired || !items[0].StaleRepaired {
		t.Fatalf("stale-only repair: agent repair=%v SetApplicationCache calls=%d run=%+v item=%+v", staleRepair, setCalls, got, items[0])
	}
}

func TestCacheDoctorSweep_RefreshUpdatesPlugin(t *testing.T) {
	ag := &mockAgent{}
	var refreshCalls int
	ag.callFn = func(_ context.Context, command string, _ any) (json.RawMessage, error) {
		if command == "wordpress.cache_plugin_refresh" {
			refreshCalls++
			return json.RawMessage(`{"updated": true}`), nil
		}
		return json.RawMessage(`{}`), nil
	}
	h, runs, wpRepo := doctorTestHandler(t, ag)
	seedDoctorCacheInstall(wpRepo, "inst1")

	run := &models.CacheDoctorRun{ID: "run3", Kind: models.CacheDoctorKindRefresh, State: models.CacheDoctorStateQueued}
	_ = runs.Create(context.Background(), run)
	h.runCacheDoctorSweep("run3", models.CacheDoctorKindRefresh, "admin1")

	got, _ := runs.Get(context.Background(), "run3")
	if got.Refreshed != 1 || refreshCalls != 1 {
		t.Errorf("refresh: refreshed=%d calls=%d, want 1/1", got.Refreshed, refreshCalls)
	}
}
