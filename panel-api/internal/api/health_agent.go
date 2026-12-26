package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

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
// the agent's version payload, or the typed error. The route sits on the
// engine root with no sign-in, so the local rule is the only gate it can
// apply; nginx adds proxy headers, so a request through it is never local.
func RegisterAgentHealthRoute(r *gin.Engine, cli agent.AgentInterface) {
	registerAgentHealthRoute(r, cli, time.Now)
}

// registerAgentHealthRoute is RegisterAgentHealthRoute with an injectable
// clock for tests.
func registerAgentHealthRoute(r *gin.Engine, cli agent.AgentInterface, now func() time.Time) {
	r.GET("/health/agent", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), healthAgentTimeout)
		defer cancel()

		raw, err := cli.Call(ctx, "agent.version", nil)
		detail := middleware.IsLocalCaller(c)
		if err != nil {
			if !detail {
				c.JSON(http.StatusServiceUnavailable, gin.H{"status": "unavailable"})
				return
			}
			status, body := translateAgentError(err)
			c.JSON(status, body)
			return
		}
		if !detail {
			c.JSON(http.StatusOK, gin.H{"status": "ok"})
			return
		}

		// Pass the payload through verbatim so a local caller sees whatever
		// the agent reported (version, go_version, uptime_seconds, started_at).
		c.Data(http.StatusOK, "application/json; charset=utf-8",
			[]byte(`{"status":"ok","agent":`+string(raw)+`}`))
	})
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
