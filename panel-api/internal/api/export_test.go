package api

import (
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
)

// RegisterAgentHealthRouteAt mounts the /health/agent route with a fake clock.
func RegisterAgentHealthRouteAt(r *gin.Engine, cli agent.AgentInterface, now func() time.Time) {
	registerAgentHealthRoute(r, cli, now)
}
