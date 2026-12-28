package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/workerops"
)

// WorkerHandlerConfig bundles the dependencies of the /api/v1/workers
// handlers (GH #2878). Workers, Users, Agent and AccountContainments are
// required: RegisterWorkerRoutes panics when one is nil, since a worker that
// skipped the containment check would outlive a hold.
type WorkerHandlerConfig struct {
	Workers             repository.BackgroundWorkerRepository
	Users               repository.UserRepository
	Agent               agent.AgentInterface
	AccountContainments repository.AccountContainmentRepository
	// Packages decides whether an account may run workers (SSH in its
	// package). Nil denies everyone.
	Packages repository.PackageRepository
	// SSOKey seals the env; nil refuses a worker that has env.
	SSOKey *ssokey.Key
	Log    *slog.Logger
}

type workerHandler struct{ cfg WorkerHandlerConfig }

// RegisterWorkerRoutes mounts /workers and /admin/workers under g (/api/v1).
// Mutating routes share the global per-IP limiter, as cron does.
func RegisterWorkerRoutes(g *gin.RouterGroup, cfg WorkerHandlerConfig) {
	if cfg.Workers == nil || cfg.Users == nil || cfg.Agent == nil || cfg.AccountContainments == nil {
		panic("api.RegisterWorkerRoutes: Workers, Users, Agent and AccountContainments are required")
	}
	h := &workerHandler{cfg: cfg}
	grp := g.Group("/workers")
	grp.GET("", h.list)
	grp.POST("", h.create)
	grp.GET("/status", h.status)
	grp.GET("/:id", h.get)
	grp.PATCH("/:id", h.update)
	grp.DELETE("/:id", h.delete)
	grp.POST("/:id/restart", h.restart)
	grp.GET("/:id/logs", h.logs)

	admin := g.Group("/admin/workers", middleware.RequireAdmin())
	admin.GET("", h.adminList)
}

func (h *workerHandler) ops() workerops.Deps {
	d := workerops.Deps{
		Users: h.cfg.Users, Workers: h.cfg.Workers, SSOKey: h.cfg.SSOKey,
		Agent: h.cfg.Agent, Containments: h.cfg.AccountContainments,
	}
	if h.cfg.Packages != nil {
		d.Packages = h.cfg.Packages
	}
	return d
}

func (h *workerHandler) log() *slog.Logger {
	if h.cfg.Log != nil {
		return h.cfg.Log
	}
	return slog.Default()
}

// ---- shapes ----

type createWorkerRequest struct {
	Name        string            `json:"name" binding:"required"`
	Command     string            `json:"command" binding:"required"`
	Workdir     string            `json:"workdir"`
	Env         map[string]string `json:"env"`
	Restart     string            `json:"restart"`
	RestartSec  int               `json:"restart_sec"`
	MemoryMaxMB *int              `json:"memory_max_mb"`
	CPUQuotaPct *int              `json:"cpu_quota_pct"`
	Enabled     *bool             `json:"enabled"`
	// UserID lets an admin (or a reseller for a customer) create a worker for
	// another account; anyone else's value is ignored, as in cron.
	UserID string `json:"user_id,omitempty"`
}

// updateWorkerRequest: an absent field keeps the stored value. env replaces
// the whole env (an empty object clears it); memory_max_mb and cpu_quota_pct
// of 0 remove the cap.
type updateWorkerRequest struct {
	Name        *string           `json:"name"`
	Command     *string           `json:"command"`
	Workdir     *string           `json:"workdir"`
	Env         map[string]string `json:"env"`
	Restart     *string           `json:"restart"`
	RestartSec  *int              `json:"restart_sec"`
	MemoryMaxMB *int              `json:"memory_max_mb"`
	CPUQuotaPct *int              `json:"cpu_quota_pct"`
	Enabled     *bool             `json:"enabled"`
}

// workerResponse carries env NAMES everywhere; the values (env) only in the
// owner's own responses.
type workerResponse struct {
	ID          string            `json:"id"`
	UserID      string            `json:"user_id"`
	Name        string            `json:"name"`
	Argv        []string          `json:"argv"`
	Workdir     string            `json:"workdir"`
	EnvNames    []string          `json:"env_names"`
	Env         map[string]string `json:"env,omitempty"`
	Restart     string            `json:"restart"`
	RestartSec  int               `json:"restart_sec"`
	MemoryMaxMB *int              `json:"memory_max_mb"`
	CPUQuotaPct *int              `json:"cpu_quota_pct"`
	Enabled     bool              `json:"enabled"`
	LastError   *string           `json:"last_error"`
	CreatedAt   time.Time         `json:"created_at"`
	UpdatedAt   time.Time         `json:"updated_at"`
}

type adminWorkerResponse struct {
	workerResponse
	Username string `json:"username"`
}

// ownsWorker is true for the worker's own account acting as itself. An admin
// or reseller acting as the account (ImpersonatedBy set) is not the owner.
func ownsWorker(c *gin.Context, w *models.BackgroundWorker) bool {
	cl := ginctx.Claims(c)
	return cl != nil && cl.ImpersonatedBy == "" && cl.UserID == w.UserID
}

func (h *workerHandler) toResponse(w *models.BackgroundWorker, withValues bool) workerResponse {
	r := workerResponse{
		ID: w.ID, UserID: w.UserID, Name: w.Name, Argv: w.Argv, Workdir: w.Workdir,
		EnvNames: []string{}, Restart: w.Restart, RestartSec: w.RestartSec,
		MemoryMaxMB: w.MemoryMaxMB, CPUQuotaPct: w.CPUQuotaPct, Enabled: w.Enabled,
		LastError: w.LastError, CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt,
	}
	env, err := workerops.OpenEnv(h.cfg.SSOKey, w.EnvEnc)
	if err != nil {
		// Only the id: the error holds no value, but there is nothing to add.
		h.log().Warn("worker env unreadable", "worker_id", w.ID)
		return r
	}
	for name := range env {
		r.EnvNames = append(r.EnvNames, name)
	}
	sort.Strings(r.EnvNames)
	if withValues && len(env) > 0 {
		r.Env = env
	}
	return r
}

func workerList(data any, n int) gin.H {
	return gin.H{"data": data, "total": n, "page": 1, "page_size": n}
}

// ---- errors ----

// respondWorkerErr maps a workerops error to a stable code. Validation gets
// a 422 with the sentinel's message, which never holds an input value; every
// other unexpected error is a bare 500.
func (h *workerHandler) respondWorkerErr(c *gin.Context, agentCode string, err error) {
	validation := map[error]string{
		workerops.ErrNameInvalid: "name_invalid", workerops.ErrCommandInvalid: "command_invalid",
		workerops.ErrWorkdirInvalid: "workdir_invalid", workerops.ErrEnvInvalid: "env_invalid",
		workerops.ErrSpecInvalid: "spec_invalid", workerops.ErrRestartInvalid: "restart_invalid",
		workerops.ErrRestartSecInvalid: "restart_sec_invalid", workerops.ErrMemoryInvalid: "memory_invalid",
		workerops.ErrCPUInvalid: "cpu_invalid",
	}
	for sentinel, code := range validation {
		if errors.Is(err, sentinel) {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": code, "detail": err.Error()})
			return
		}
	}
	switch {
	case errors.Is(err, workerops.ErrShellNotAllowed):
		c.JSON(http.StatusForbidden, gin.H{"error": "shell_not_allowed", "detail": workerops.ErrShellNotAllowed.Error()})
	case errors.Is(err, workerops.ErrTooManyWorkers):
		c.JSON(http.StatusConflict, gin.H{"error": "too_many_workers", "detail": err.Error()})
	case errors.Is(err, workerops.ErrNameTaken):
		c.JSON(http.StatusConflict, gin.H{"error": "name_taken"})
	case errors.Is(err, workerops.ErrAccountSuspended):
		c.JSON(http.StatusConflict, gin.H{"error": "account_suspended", "detail": "the account is suspended: its workers don't run until the suspension is lifted"})
	case errors.Is(err, workerops.ErrAccountContained):
		c.JSON(http.StatusConflict, gin.H{"error": "account_contained", "detail": "the account is contained: its workers don't run until the containment is released"})
	case errors.Is(err, workerops.ErrWorkerDisabled):
		c.JSON(http.StatusConflict, gin.H{"error": "worker_disabled"})
	case errors.Is(err, workerops.ErrUserNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "user_not_found"})
	case errors.Is(err, workerops.ErrWorkerNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
	case errors.Is(err, workerops.ErrNoAccount):
		c.JSON(http.StatusConflict, gin.H{"error": "user_has_no_linux_account"})
	case errors.Is(err, workerops.ErrNoSecretKey):
		c.JSON(http.StatusInternalServerError, gin.H{"error": "secret_key_unavailable"})
	case errors.Is(err, workerops.ErrAgentFailed):
		respondAgentErr(c, agentCode, err)
	default:
		h.log().Error("worker request failed", "path", c.FullPath(), "request_id", ginctx.RequestID(c), "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal_error"})
	}
}

// fetchAndAuthorize loads a worker the caller may act on; another account's
// id answers 404 like a missing one, as cron does.
func (h *workerHandler) fetchAndAuthorize(c *gin.Context) (*models.BackgroundWorker, bool) {
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return nil, false
	}
	w, err := workerops.Get(c.Request.Context(), h.ops(), c.Param("id"))
	if err != nil {
		h.respondWorkerErr(c, "", err)
		return nil, false
	}
	if !authz.CanActOnResource(authz.FromClaims(claims), w.UserID) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
		return nil, false
	}
	return w, true
}

// auditWorker records which worker a mutation touched: id, name and account,
// never argv or env.
func auditWorker(c *gin.Context, w *models.BackgroundWorker) {
	c.Set("audit_target", w.ID)
	c.Set("audit_target_type", "worker")
	ginctx.SetAuditMeta(c, map[string]any{"worker_id": w.ID, "name": w.Name, "user_id": w.UserID})
}

// ---- handlers ----

func (h *workerHandler) list(c *gin.Context) {
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	rows, err := workerops.ListByUser(c.Request.Context(), h.ops(), claims.UserID)
	if err != nil {
		h.respondWorkerErr(c, "", err)
		return
	}
	out := make([]workerResponse, 0, len(rows))
	for _, w := range rows {
		out = append(out, h.toResponse(w, false))
	}
	c.JSON(http.StatusOK, workerList(out, len(out)))
}

func (h *workerHandler) adminList(c *gin.Context) {
	ctx := c.Request.Context()
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	if !authz.ListScope(authz.FromClaims(claims)).All {
		c.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
		return
	}
	rows, err := workerops.ListAll(ctx, h.ops())
	if err != nil {
		h.respondWorkerErr(c, "", err)
		return
	}
	seen := map[string]struct{}{}
	owners := []string{}
	for _, w := range rows {
		if _, ok := seen[w.UserID]; !ok {
			seen[w.UserID] = struct{}{}
			owners = append(owners, w.UserID)
		}
	}
	names := map[string]string{}
	if len(owners) > 0 {
		if users, uerr := h.cfg.Users.FindByIDs(ctx, owners); uerr == nil {
			for _, u := range users {
				if u.Username != nil {
					names[u.ID] = *u.Username
				}
			}
		}
	}
	out := make([]adminWorkerResponse, 0, len(rows))
	for _, w := range rows {
		out = append(out, adminWorkerResponse{workerResponse: h.toResponse(w, false), Username: names[w.UserID]})
	}
	c.JSON(http.StatusOK, workerList(out, len(out)))
}

func (h *workerHandler) create(c *gin.Context) {
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	var req createWorkerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		// No detail: a decode error must never echo the body (env values).
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	owner := claims.UserID
	if req.UserID != "" && authz.CanActOnUser(authz.FromClaims(claims), req.UserID) {
		owner = req.UserID
	}
	w, err := workerops.Create(c.Request.Context(), h.ops(), owner, workerops.Input{
		Name: req.Name, Command: req.Command, Workdir: req.Workdir, Env: req.Env,
		Restart: req.Restart, RestartSec: req.RestartSec,
		MemoryMaxMB: req.MemoryMaxMB, CPUQuotaPct: req.CPUQuotaPct,
	}, enabled)
	if w != nil {
		auditWorker(c, w) // a row kept after an apply failure is audited too
	}
	if err != nil {
		h.respondWorkerErr(c, "agent_apply_failed", err)
		return
	}
	c.JSON(http.StatusCreated, h.toResponse(w, ownsWorker(c, w)))
}

func (h *workerHandler) get(c *gin.Context) {
	w, ok := h.fetchAndAuthorize(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, h.toResponse(w, ownsWorker(c, w)))
}

func (h *workerHandler) update(c *gin.Context) {
	w, ok := h.fetchAndAuthorize(c)
	if !ok {
		return
	}
	var req updateWorkerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	auditWorker(c, w)
	updated, err := workerops.Update(c.Request.Context(), h.ops(), w.ID, workerops.Patch{
		Name: req.Name, Command: req.Command, Workdir: req.Workdir, Env: req.Env,
		Restart: req.Restart, RestartSec: req.RestartSec,
		MemoryMaxMB: req.MemoryMaxMB, CPUQuotaPct: req.CPUQuotaPct, Enabled: req.Enabled,
	})
	if err != nil {
		h.respondWorkerErr(c, "agent_apply_failed", err)
		return
	}
	c.JSON(http.StatusOK, h.toResponse(updated, ownsWorker(c, updated)))
}

func (h *workerHandler) delete(c *gin.Context) {
	w, ok := h.fetchAndAuthorize(c)
	if !ok {
		return
	}
	auditWorker(c, w)
	if err := workerops.Delete(c.Request.Context(), h.ops(), w.ID); err != nil {
		h.respondWorkerErr(c, "agent_remove_failed", err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *workerHandler) restart(c *gin.Context) {
	w, ok := h.fetchAndAuthorize(c)
	if !ok {
		return
	}
	auditWorker(c, w)
	if err := workerops.Restart(c.Request.Context(), h.ops(), w); err != nil {
		h.respondWorkerErr(c, "agent_restart_failed", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "restarted"})
}

func (h *workerHandler) logs(c *gin.Context) {
	w, ok := h.fetchAndAuthorize(c)
	if !ok {
		return
	}
	lines := workerops.DefaultLogLines
	if q := c.Query("lines"); q != "" {
		if n, err := strconv.Atoi(q); err == nil && n > 0 {
			lines = n
		}
	}
	raw, err := workerops.Logs(c.Request.Context(), h.ops(), w, lines)
	if err != nil {
		h.respondWorkerErr(c, "agent_logs_failed", err)
		return
	}
	var resp struct {
		Log string `json:"log"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "agent_response_invalid"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"log": resp.Log})
}

func (h *workerHandler) status(c *gin.Context) {
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	raw, err := workerops.Status(c.Request.Context(), h.ops(), claims.UserID)
	if err != nil {
		h.respondWorkerErr(c, "agent_status_failed", err)
		return
	}
	var resp struct {
		Workers []json.RawMessage `json:"workers"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "agent_response_invalid"})
		return
	}
	if resp.Workers == nil {
		resp.Workers = []json.RawMessage{}
	}
	c.JSON(http.StatusOK, gin.H{"workers": resp.Workers})
}
