package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/nodeversions"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// AdminNodeVersionsConfig wires the Node.js majors admin routes (ADR-0182).
type AdminNodeVersionsConfig struct {
	Agent agent.AgentInterface
	Apps  repository.PythonAppRepository
}

// RegisterAdminNodeVersionRoutes mounts /admin/node-versions: the Node.js
// majors apps can run on, with install, update and remove. An install or
// update runs in its own unit on the host (a download can outlast this
// request), so those answer 202 and the UI polls the list.
func RegisterAdminNodeVersionRoutes(g *gin.RouterGroup, cfg AdminNodeVersionsConfig) {
	if cfg.Agent == nil || cfg.Apps == nil {
		panic("api.RegisterAdminNodeVersionRoutes: Agent and Apps are required")
	}
	h := &adminNodeVersions{cfg: cfg}
	grp := g.Group("/admin/node-versions", middleware.RequireAdmin())
	grp.GET("", h.list)
	grp.POST("", h.install)
	grp.POST("/update", h.update)
	grp.DELETE("/:major", h.remove)
}

type adminNodeVersions struct{ cfg AdminNodeVersionsConfig }

type adminNodeVersion struct {
	nodeversions.Major
	// Apps is how many Node.js apps run on this major.
	Apps int `json:"apps"`
}

// appsByMajor lists the Node.js apps' names per major, from the panel's rows.
func (h *adminNodeVersions) appsByMajor(c *gin.Context) (map[string][]string, bool) {
	apps, err := h.cfg.Apps.ListAll(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return nil, false
	}
	by := map[string][]string{}
	for _, a := range apps {
		if a.Runtime == appRuntimeNode {
			by[a.PythonVersion] = append(by[a.PythonVersion], a.Name)
		}
	}
	return by, true
}

func (h *adminNodeVersions) list(c *gin.Context) {
	raw, err := h.cfg.Agent.Call(c.Request.Context(), "node.runtime.list", map[string]any{})
	if err != nil {
		respondAgentError(c, err)
		return
	}
	var l nodeversions.List
	if err := json.Unmarshal(raw, &l); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	by, ok := h.appsByMajor(c)
	if !ok {
		return
	}
	data := make([]adminNodeVersion, 0, len(l.Majors))
	for _, m := range l.Majors {
		data = append(data, adminNodeVersion{Major: m, Apps: len(by[m.Major])})
	}
	c.JSON(http.StatusOK, gin.H{"data": data, "arch": l.Arch, "op_state": l.OpState, "op_result": l.OpResult})
}

// nodeRuntimeConflict answers 409 with the agent's own refusal (a fixed sentence the
// agent writes, never stderr) when it is a precondition failure.
func nodeRuntimeConflict(c *gin.Context, err error, code string) bool {
	var ae *agentwire.AgentError
	if errors.As(err, &ae) && ae.Code == agent.CodeFailedPrecondition {
		c.JSON(http.StatusConflict, gin.H{"error": code, "detail": ae.Message})
		return true
	}
	return false
}

// startOp starts the install or update unit and answers 202, or 409 while
// one already runs.
func (h *adminNodeVersions) startOp(c *gin.Context, params map[string]any) {
	_, err := h.cfg.Agent.Call(c.Request.Context(), "node.runtime.start_op", params)
	switch {
	case err == nil:
		c.JSON(http.StatusAccepted, gin.H{"status": "started"})
	case nodeRuntimeConflict(c, err, "node_runtime_busy"):
	default:
		respondAgentError(c, err)
	}
}

func (h *adminNodeVersions) install(c *gin.Context) {
	var req struct {
		Major string `json:"major" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	if !slices.Contains(nodeversions.Installable(), req.Major) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_node_version", "detail": "installable Node.js majors: " + strings.Join(nodeversions.Installable(), ", ")})
		return
	}
	h.startOp(c, map[string]any{"action": "install", "major": req.Major})
}

func (h *adminNodeVersions) update(c *gin.Context) {
	h.startOp(c, map[string]any{"action": "update"})
}

// remove refuses while apps use the major: the panel's rows name them, and
// the agent refuses too while any unit on the host still runs it.
func (h *adminNodeVersions) remove(c *gin.Context) {
	major := c.Param("major")
	if !slices.Contains(nodeversions.Installable(), major) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_node_version", "detail": "the system's Node.js " + nodeversions.System + " can't be removed; removable majors: " + strings.Join(nodeversions.Installable(), ", ")})
		return
	}
	by, ok := h.appsByMajor(c)
	if !ok {
		return
	}
	if apps := by[major]; len(apps) > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "node_version_in_use", "detail": "move these apps to another Node.js version first", "apps": apps})
		return
	}
	_, err := h.cfg.Agent.Call(c.Request.Context(), "node.runtime.remove", map[string]any{"major": major})
	switch {
	case err == nil:
		c.Status(http.StatusNoContent)
	case nodeRuntimeConflict(c, err, "node_version_conflict"):
	default:
		respondAgentError(c, err)
	}
}
