package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
)

func TestHealthAgent_OK(t *testing.T) {
	t.Parallel()
	gin.SetMode(gin.TestMode)

	m := agent.NewMockClient().On("agent.version", map[string]any{
		"version":        "0.1.0",
		"go_version":     "go1.25.1",
		"uptime_seconds": 3,
		"started_at":     "2026-04-16T00:00:00Z",
	})

	r := gin.New()
	api.RegisterAgentHealthRoute(r, m)

	req := httptest.NewRequest(http.MethodGet, "/health/agent", nil)
	req.RemoteAddr = "@"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var body struct {
		Status string         `json:"status"`
		Agent  map[string]any `json:"agent"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "ok", body.Status)
	assert.Equal(t, "0.1.0", body.Agent["version"])
}

func TestHealthAgent_Unavailable503(t *testing.T) {
	t.Parallel()
	gin.SetMode(gin.TestMode)

	m := agent.NewMockClient().OnError("agent.version", &agent.AgentError{
		Code:    agent.CodeUnavailable,
		Message: "dial failed",
	})

	r := gin.New()
	api.RegisterAgentHealthRoute(r, m)

	req := httptest.NewRequest(http.MethodGet, "/health/agent", nil)
	req.RemoteAddr = "@"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Contains(t, rec.Body.String(), `"error":"unavailable"`)
}

func TestHealthAgent_DeadlineExceeded504(t *testing.T) {
	t.Parallel()
	gin.SetMode(gin.TestMode)

	m := agent.NewMockClient().OnError("agent.version", &agent.AgentError{
		Code:    agent.CodeDeadlineExceeded,
		Message: "timed out",
	})

	r := gin.New()
	api.RegisterAgentHealthRoute(r, m)

	req := httptest.NewRequest(http.MethodGet, "/health/agent", nil)
	req.RemoteAddr = "@"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusGatewayTimeout, rec.Code)
}

func TestHealthAgent_UntypedError500(t *testing.T) {
	t.Parallel()
	gin.SetMode(gin.TestMode)

	m := agent.NewMockClient().OnError("agent.version", errors.New("transport broke"))

	r := gin.New()
	api.RegisterAgentHealthRoute(r, m)

	req := httptest.NewRequest(http.MethodGet, "/health/agent", nil)
	req.RemoteAddr = "@"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

// An agent failure that isn't one of the mapped codes answers 500 with the
// agent's message, not 502: Cloudflare replaces an origin's 502 with its own
// error page, which hid the message on a panel behind it (GH #2077).
func TestHealthAgent_AgentFailure500KeepsTheMessage(t *testing.T) {
	t.Parallel()
	gin.SetMode(gin.TestMode)

	m := agent.NewMockClient().OnError("agent.version", &agent.AgentError{
		Code:    agent.CodeInternal,
		Message: "ufw: could not load the rules",
	})

	r := gin.New()
	api.RegisterAgentHealthRoute(r, m)

	req := httptest.NewRequest(http.MethodGet, "/health/agent", nil)
	req.RemoteAddr = "@"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusInternalServerError, rec.Code)
	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, string(agent.CodeInternal), body["error"])
	assert.Equal(t, "ufw: could not load the rules", body["detail"])
}

func serveHealthAgent(t *testing.T, m agent.AgentInterface, remoteAddr string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api.RegisterAgentHealthRoute(r, m)
	req := httptest.NewRequest(http.MethodGet, "/health/agent", nil)
	req.RemoteAddr = remoteAddr
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// The public answer carries the status only.
func TestHealthAgent_PublicAnswerIsStatusOnly(t *testing.T) {
	t.Parallel()
	m := agent.NewMockClient().On("agent.version", map[string]any{
		"version": "0.1.0", "go_version": "go1.25.1", "uptime_seconds": 3, "started_at": "2026-04-16T00:00:00Z",
	})
	rec := serveHealthAgent(t, m, "203.0.113.7:51000")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"status":"ok"}`, rec.Body.String())
}

func TestHealthAgent_PublicErrorHasNoMessage(t *testing.T) {
	t.Parallel()
	m := agent.NewMockClient().OnError("agent.version", &agent.AgentError{
		Code:    agent.CodeInternal,
		Message: "ufw: could not load the rules",
	})
	rec := serveHealthAgent(t, m, "203.0.113.7:51000")
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.JSONEq(t, `{"status":"unavailable"}`, rec.Body.String())
	assert.NotContains(t, rec.Body.String(), "ufw")
}

// A local caller (unix socket peer, no proxy headers) still gets the detail.
func TestHealthAgent_LocalCallerGetsDetail(t *testing.T) {
	t.Parallel()
	m := agent.NewMockClient().On("agent.version", map[string]any{"version": "0.1.0"})
	rec := serveHealthAgent(t, m, "@")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"version":"0.1.0"`)
}

// countingAgent is an agent whose agent.version calls are counted. When gate
// is set the call waits for it (or for its own context).
type countingAgent struct {
	calls atomic.Int32
	err   error
	gate  chan struct{}
}

func (a *countingAgent) Call(ctx context.Context, _ string, _ any) (json.RawMessage, error) {
	a.calls.Add(1)
	if a.gate != nil {
		select {
		case <-a.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	} else if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a.err != nil {
		return nil, a.err
	}
	return json.RawMessage(`{"version":"0.1.0"}`), nil
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (f *fakeClock) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t
}

func (f *fakeClock) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.t = f.t.Add(d)
}

func newCachedHealthRoute(m agent.AgentInterface) (*gin.Engine, *fakeClock) {
	gin.SetMode(gin.TestMode)
	clk := &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	r := gin.New()
	api.RegisterAgentHealthRouteAt(r, m, clk.now)
	return r, clk
}

func getHealthAgent(r *gin.Engine, remoteAddr string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/health/agent", nil)
	req.RemoteAddr = remoteAddr
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

const publicCaller = "203.0.113.7:51000"

func TestHealthAgent_ConcurrentPublicRequestsShareOneCall(t *testing.T) {
	t.Parallel()
	m := &countingAgent{gate: make(chan struct{})}
	r, _ := newCachedHealthRoute(m)

	const n = 20
	recs := make([]*httptest.ResponseRecorder, n)
	var wg sync.WaitGroup
	for i := range recs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			recs[i] = getHealthAgent(r, publicCaller)
		}()
	}
	for m.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	close(m.gate)
	wg.Wait()

	assert.EqualValues(t, 1, m.calls.Load())
	for _, rec := range recs {
		require.Equal(t, http.StatusOK, rec.Code)
		assert.JSONEq(t, `{"status":"ok"}`, rec.Body.String())
	}
}

func TestHealthAgent_PublicAnswerIsCachedFor5Seconds(t *testing.T) {
	t.Parallel()
	m := &countingAgent{}
	r, clk := newCachedHealthRoute(m)

	getHealthAgent(r, publicCaller)
	require.EqualValues(t, 1, m.calls.Load())

	clk.advance(4 * time.Second)
	rec := getHealthAgent(r, publicCaller)
	assert.EqualValues(t, 1, m.calls.Load())
	assert.JSONEq(t, `{"status":"ok"}`, rec.Body.String())

	clk.advance(2 * time.Second)
	getHealthAgent(r, publicCaller)
	assert.EqualValues(t, 2, m.calls.Load())
}

func TestHealthAgent_PublicUnavailableIsCachedToo(t *testing.T) {
	t.Parallel()
	m := &countingAgent{err: &agent.AgentError{Code: agent.CodeUnavailable, Message: "dial failed"}}
	r, _ := newCachedHealthRoute(m)

	for range 2 {
		rec := getHealthAgent(r, publicCaller)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		assert.JSONEq(t, `{"status":"unavailable"}`, rec.Body.String())
	}
	assert.EqualValues(t, 1, m.calls.Load())
}

func TestHealthAgent_LocalCallerNeverUsesTheCache(t *testing.T) {
	t.Parallel()
	m := &countingAgent{}
	r, _ := newCachedHealthRoute(m)

	getHealthAgent(r, publicCaller)
	require.EqualValues(t, 1, m.calls.Load())

	rec := getHealthAgent(r, "@")
	assert.EqualValues(t, 2, m.calls.Load())
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"version":"0.1.0"`)

	getHealthAgent(r, "@")
	assert.EqualValues(t, 3, m.calls.Load())
}

// The shared call runs on its own context, so a client that hangs up does
// not fail the others.
func TestHealthAgent_CancelledClientDoesNotFailOthers(t *testing.T) {
	t.Parallel()
	m := &countingAgent{gate: make(chan struct{})}
	r, _ := newCachedHealthRoute(m)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	recs := make([]*httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for i := range recs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/health/agent", nil)
			req.RemoteAddr = publicCaller
			if i == 0 {
				req = req.WithContext(cancelled)
			}
			recs[i] = httptest.NewRecorder()
			r.ServeHTTP(recs[i], req)
		}()
	}
	for m.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	close(m.gate)
	wg.Wait()

	for _, rec := range recs {
		require.Equal(t, http.StatusOK, rec.Code)
		assert.JSONEq(t, `{"status":"ok"}`, rec.Body.String())
	}
}
