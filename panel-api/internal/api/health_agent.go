package api

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/singleflight"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
)

// healthAgentTimeout is the ceiling for the agent.version round-trip. Short
// by design: this endpoint must not block a health probe if the agent is
// wedged. A dead agent returns 503 within the deadline so upstream
// monitoring can alert fast.
const healthAgentTimeout = 2 * time.Second

// RegisterAgentHealthRoute mounts GET /health/agent. The route calls the
// agent's agent.version command. The public answer is the status only: 200
// {"status":"ok"} or 503 {"status":"unavailable"}. A local caller (the same
// rule as RequireLocalhost: unix-socket peer with no proxy headers) also gets
// the agent's version payload, or the typed error, from its own fresh call. The public answer is cached for
// 5 seconds (ok and unavailable alike) and shared by concurrent requests.
// The route sits on the
// engine root with no sign-in, so the local rule is the only gate it can
// apply; nginx adds proxy headers, so a request through it is never local.
func RegisterAgentHealthRoute(r *gin.Engine, cli agent.AgentInterface) {
	registerAgentHealthRoute(r, cli, time.Now)
}

// registerAgentHealthRoute is RegisterAgentHealthRoute with an injectable
// clock for tests.
func registerAgentHealthRoute(r *gin.Engine, cli agent.AgentInterface, now func() time.Time) {
	cache := &healthAgentCache{now: now}
	r.GET("/health/agent", func(c *gin.Context) {
		if !middleware.IsLocalCaller(c) {
			if cache.up(cli) {
				c.JSON(http.StatusOK, gin.H{"status": "ok"})
			} else {
				c.JSON(http.StatusServiceUnavailable, gin.H{"status": "unavailable"})
			}
			return
		}

		ctx, cancel := context.WithTimeout(c.Request.Context(), healthAgentTimeout)
		defer cancel()
		raw, err := cli.Call(ctx, "agent.version", nil)
		if err != nil {
			status, body := translateAgentError(err)
			c.JSON(status, body)
			return
		}

		// Pass the payload through verbatim so a local caller sees whatever
		// the agent reported (version, go_version, uptime_seconds, started_at).
		c.Data(http.StatusOK, "application/json; charset=utf-8",
			[]byte(`{"status":"ok","agent":`+string(raw)+`}`))
	})
}

// healthAgentCacheTTL is how long the public answer is reused.
const healthAgentCacheTTL = 5 * time.Second

// healthAgentCache holds the public answer (agent up or not) for
// healthAgentCacheTTL, and lets concurrent callers share one agent call
// when it is stale. One per route registration.
type healthAgentCache struct {
	now func() time.Time

	mu     sync.Mutex
	set    bool
	isUp   bool
	at     time.Time
	flight singleflight.Group
}

func (h *healthAgentCache) fresh() (up, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.set && h.now().Sub(h.at) < healthAgentCacheTTL {
		return h.isUp, true
	}
	return false, false
}

// up reports whether the agent answered. The shared call runs on its own
// context so one client hanging up cannot fail the others.
func (h *healthAgentCache) up(cli agent.AgentInterface) bool {
	if up, ok := h.fresh(); ok {
		return up
	}
	v, _, _ := h.flight.Do("version", func() (any, error) {
		if up, ok := h.fresh(); ok {
			return up, nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), healthAgentTimeout)
		defer cancel()
		_, err := cli.Call(ctx, "agent.version", nil)
		up := err == nil
		h.mu.Lock()
		h.set, h.isUp, h.at = true, up, h.now()
		h.mu.Unlock()
		return up, nil
	})
	return v.(bool)
}

// translateAgentError maps the typed *agent.AgentError (or any other error)
// onto an HTTP status + JSON body. Unknown errors become 500 — we never
// leak a raw error string to the caller without a code.
//
// An agent failure without a mapped code answers 500, not 502: its detail
// is the agent's message (why UFW, AppArmor or a package refused), and
// Cloudflare replaces an origin's 502 with its own error page (GH #2077).
// A timeout stays 504: its message is lost behind Cloudflare but the status
// isn't, and the AppSec card reads it from the status.
func translateAgentError(err error) (int, gin.H) {
	var ae *agent.AgentError
	if errors.As(err, &ae) {
		status := http.StatusInternalServerError
		switch ae.Code {
		case agent.CodeUnavailable:
			status = http.StatusServiceUnavailable
		case agent.CodeDeadlineExceeded:
			status = http.StatusGatewayTimeout
		case agent.CodePermissionDenied:
			status = http.StatusForbidden
		case agent.CodeNotFound:
			status = http.StatusNotFound
		case agent.CodeInvalidArgument, agent.CodeMalformedEnvelope:
			status = http.StatusBadRequest
		case agent.CodeFailedPrecondition:
			status = http.StatusConflict
		}
		return status, gin.H{
			"status": "error",
			"error":  ae.Code,
			"detail": ae.Message,
		}
	}
	return http.StatusInternalServerError, gin.H{
		"status": "error",
		"error":  "internal",
		"detail": err.Error(),
	}
}
