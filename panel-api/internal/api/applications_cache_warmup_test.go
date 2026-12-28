package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/apps"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const warmupInstallID = "01INSTALLWARMUP0000000AAA"

type fakeWarmupRuns struct {
	mu   sync.Mutex
	runs []models.CacheWarmupRun
}

func (r *fakeWarmupRuns) Create(_ context.Context, run *models.CacheWarmupRun) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runs = append(r.runs, *run)
	return nil
}

func (r *fakeWarmupRuns) Update(_ context.Context, run *models.CacheWarmupRun) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.runs {
		if r.runs[i].ID == run.ID {
			r.runs[i] = *run
		}
	}
	return nil
}

func (r *fakeWarmupRuns) LatestForInstall(_ context.Context, installID string) (*models.CacheWarmupRun, error) {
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

func (r *fakeWarmupRuns) all() []models.CacheWarmupRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]models.CacheWarmupRun(nil), r.runs...)
}

type fakeWarmupAgent struct {
	block chan struct{}
	err   error
}

func (a *fakeWarmupAgent) Call(_ context.Context, cmd string, _ any) (json.RawMessage, error) {
	if cmd == "nginx.cache_warmup" {
		if a.block != nil {
			<-a.block
		}
		if a.err != nil {
			return nil, a.err
		}
	}
	return json.RawMessage(`{"ok":true}`), nil
}

func warmupRouter(t *testing.T, ag *fakeWarmupAgent, runs *fakeWarmupRuns, limit gin.HandlerFunc) *gin.Engine {
	t.Helper()
	wpRepo, domRepo, userRepo := wpUserAndDomain()
	if err := wpRepo.Create(context.Background(), &models.WordPressInstall{
		ID: warmupInstallID, UserID: "user1", DomainID: "domain1", AppType: "wordpress", Status: "ready", CacheEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1")
	v1.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "user1"})
		c.Next()
	})
	RegisterApplicationRoutes(v1, ApplicationHandlerConfig{
		ApplicationInstalls: wpRepo, Domains: domRepo, Users: userRepo,
		Databases: &mockDatabaseRepo{}, DatabaseUsers: &mockDatabaseUserRepo{}, DatabaseGrants: &mockDatabaseGrantRepo{},
		Packages: &mockPackageRepo{}, Apps: apps.New(),
		Agent: ag, CacheWarmupRuns: runs, WarmupRateLimit: limit,
	})
	return r
}

func warmupPost(r *gin.Engine) (int, map[string]any) {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/applications/"+warmupInstallID+"/cache-warmup", nil))
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w.Code, body
}

func runningRowStarted(ago time.Duration) *fakeWarmupRuns {
	started := time.Now().UTC().Add(-ago)
	return &fakeWarmupRuns{runs: []models.CacheWarmupRun{{
		ID: "01RUN", InstallID: warmupInstallID, State: models.CacheWarmupStateRunning, StartedAt: &started,
	}}}
}

func TestCacheWarmup_RunningRowUnderFiveMinutesIs409(t *testing.T) {
	r := warmupRouter(t, &fakeWarmupAgent{}, runningRowStarted(time.Minute), nil)
	code, body := warmupPost(r)
	if code != http.StatusConflict || body["error"] != "warmup_running" {
		t.Fatalf("got %d %v, want 409 warmup_running", code, body)
	}
}

func TestCacheWarmup_RunningRowOverFiveMinutesIsLost(t *testing.T) {
	r := warmupRouter(t, &fakeWarmupAgent{}, runningRowStarted(6*time.Minute), nil)
	if code, body := warmupPost(r); code != http.StatusAccepted {
		t.Fatalf("got %d %v, want 202", code, body)
	}
}

func TestCacheWarmup_TwoQuickPostsSecondIs409(t *testing.T) {
	ag := &fakeWarmupAgent{block: make(chan struct{})}
	runs := &fakeWarmupRuns{}
	r := warmupRouter(t, ag, runs, nil)
	defer close(ag.block)
	if code, body := warmupPost(r); code != http.StatusAccepted {
		t.Fatalf("first POST: %d %v, want 202", code, body)
	}
	code, body := warmupPost(r)
	if code != http.StatusConflict || body["error"] != "warmup_running" {
		t.Fatalf("second POST: %d %v, want 409 warmup_running", code, body)
	}
	if n := len(runs.all()); n != 1 {
		t.Fatalf("%d run rows, want 1", n)
	}
}

func TestCacheWarmup_RateLimitIsOnTheRoute(t *testing.T) {
	called := 0
	limit := func(c *gin.Context) {
		called++
		c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "rate_limited"})
	}
	r := warmupRouter(t, &fakeWarmupAgent{}, &fakeWarmupRuns{}, limit)
	if code, _ := warmupPost(r); code != http.StatusTooManyRequests || called != 1 {
		t.Fatalf("code %d, limiter calls %d; want 429 and 1", code, called)
	}
}

func TestCacheWarmup_AgentBusyIsSkippedNotFailed(t *testing.T) {
	ag := &fakeWarmupAgent{err: &agentwire.AgentError{Code: agentwire.CodeAlreadyExists, Message: "busy"}}
	runs := &fakeWarmupRuns{}
	r := warmupRouter(t, ag, runs, nil)
	if code, _ := warmupPost(r); code != http.StatusAccepted {
		t.Fatalf("want 202, got %d", code)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if rs := runs.all(); len(rs) == 1 && rs[0].State != models.CacheWarmupStateRunning {
			if rs[0].State != models.CacheWarmupStateDone || rs[0].FirstError == "" {
				t.Fatalf("run = %+v, want done with a skipped note", rs[0])
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("run never finished")
}
