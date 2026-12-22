package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
)

// dbClean gates all three operations before even checking whether the install
// exists. AuditRecord attributes act-as requests to the impersonating admin.
func (h *wordPressHandler) dbClean(action string, run func(*gin.Context, string)) gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := ginctx.Claims(c)
		allowed := authz.CanCleanSiteDatabase(authz.FromClaims(claims))
		c.Set("audit_action", "app.injection_cleanup."+action)
		c.Set("audit_target_type", "app_install")
		c.Set("audit_target", c.Param("id"))
		if !allowed {
			c.JSON(http.StatusForbidden, gin.H{"error": "db_clean_admin_only"})
			return
		}
		extendWriteDeadline(c, 150*time.Second)
		ctx, cancel := context.WithTimeout(c.Request.Context(), 140*time.Second)
		defer cancel()
		c.Request = c.Request.WithContext(ctx)
		inst := h.loadOwnedWordPress(c, claims, "db_clean_only_for_wordpress")
		if inst == nil {
			code := "install_not_found"
			if c.Writer.Status() == http.StatusBadRequest {
				code = "db_clean_only_for_wordpress"
			}
			ginctx.SetAuditMeta(c, gin.H{"error": code})
			return
		}
		run(c, inst.ID)
	}
}

// Check the raw bytes before encoding/json can silently replace invalid UTF-8.
// Even 200 fully escaped 300-byte entries fit in 512 KiB.
func readDBCleanBody(c *gin.Context, dest any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 512<<10))
	return err == nil && utf8.Valid(raw) && json.Unmarshal(raw, dest) == nil
}

func validDBCleanEntries(entries []string) bool {
	if len(entries) > 200 {
		return false
	}
	for _, entry := range entries {
		if len(entry) > 300 || strings.TrimSpace(entry) == "" || strings.IndexFunc(entry, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
			return false
		}
	}
	return true
}

type dbCleanApplyRequest struct {
	PlanID   string   `json:"plan_id"`
	Items    []string `json:"items"`
	Hosts    []string `json:"hosts"`
	AllFixes bool     `json:"all_fixes"`
}

func (b dbCleanApplyRequest) valid() bool {
	if !ids.IsValidULID(b.PlanID) || !validDBCleanEntries(b.Items) || !validDBCleanEntries(b.Hosts) {
		return false
	}
	if b.AllFixes {
		return len(b.Items) == 0 && len(b.Hosts) == 0
	}
	return (len(b.Items) > 0) != (len(b.Hosts) > 0)
}

func (h *wordPressHandler) dbCleanPlan(c *gin.Context, id string) {
	plan, err := RunWordPressDBCleanPlan(c.Request.Context(), h.cfg, h.cfg.SSLCerts, id)
	if err != nil {
		dbCleanError(c, err, gin.H{})
		return
	}
	fixes, manual := []string{}, []string{}
	for _, item := range plan.Items {
		if item.Action == agentwire.WPDBCleanActionFix {
			fixes = append(fixes, item.ID)
		} else {
			manual = append(manual, item.ID)
		}
	}
	ginctx.SetAuditMeta(c, gin.H{
		"plan_id": plan.PlanID, "items": len(plan.Items), "truncated": plan.Truncated,
		"fix_count": len(fixes), "fix_ids": fixes, "manual_count": len(manual), "manual_ids": manual,
	})
	c.JSON(http.StatusOK, plan)
}

func (h *wordPressHandler) dbCleanApply(c *gin.Context, id string) {
	var body dbCleanApplyRequest
	if !readDBCleanBody(c, &body) || !body.valid() {
		meta := gin.H{"error": "invalid_request"}
		if ids.IsValidULID(body.PlanID) {
			meta["plan_id"] = body.PlanID
		}
		ginctx.SetAuditMeta(c, meta)
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	meta := gin.H{"plan_id": body.PlanID}
	res, err := RunWordPressDBCleanApply(c.Request.Context(), h.cfg, id, body.PlanID, body.Items, body.Hosts, body.AllFixes)
	if err != nil {
		dbCleanError(c, err, meta)
		return
	}
	meta["run_id"] = res.RunID
	meta["applied_ids"], meta["applied_count"] = res.Applied, len(res.Applied)
	meta["skipped_ids"], meta["skipped_count"] = res.Skipped, len(res.Skipped)
	ginctx.SetAuditMeta(c, meta)
	steps := h.dbCleanCaches(c.Request.Context(), id, len(res.Applied), res.ObjectCacheDropIn)
	c.JSON(http.StatusOK, gin.H{"result": res, "cache_steps": steps})
}

func (h *wordPressHandler) dbCleanUndo(c *gin.Context, id string) {
	var body struct {
		RunID string `json:"run_id"`
	}
	if !readDBCleanBody(c, &body) || !ids.IsValidULID(body.RunID) {
		ginctx.SetAuditMeta(c, gin.H{"error": "invalid_request"})
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	meta := gin.H{"run_id": body.RunID}
	res, err := RunWordPressDBCleanUndo(c.Request.Context(), h.cfg, id, body.RunID)
	if err != nil {
		dbCleanError(c, err, meta)
		return
	}
	meta["restored_ids"], meta["restored_count"] = res.Restored, len(res.Restored)
	meta["skipped_ids"], meta["skipped_count"] = res.Skipped, len(res.Skipped)
	ginctx.SetAuditMeta(c, meta)
	steps := h.dbCleanCaches(c.Request.Context(), id, len(res.Restored), res.ObjectCacheDropIn)
	c.JSON(http.StatusOK, gin.H{"result": res, "cache_steps": steps})
}

func (h *wordPressHandler) dbCleanCaches(ctx context.Context, id string, changed int, dropIn bool) []WPDBCleanCacheStep {
	if changed == 0 {
		return []WPDBCleanCacheStep{}
	}
	steps, err := FlushWordPressCachesAfterDBClean(ctx, h.cfg, id, dropIn)
	if err != nil {
		return []WPDBCleanCacheStep{{Step: "caches", Detail: err.Error()}}
	}
	return steps
}

// A proxy can replace a 5xx body (GH #2077). Even an internal agent error
// may carry the only run id for undo. Keep its message out of the audit.
func dbCleanError(c *gin.Context, err error, meta gin.H) {
	code, detail := "db_clean_failed", err.Error()
	var ae *agentwire.AgentError
	if errors.As(err, &ae) {
		meta["error"] = ae.Code
		detail = ae.Message
		switch ae.Code {
		case agentwire.CodeInvalidArgument, agentwire.CodeFailedPrecondition, agentwire.CodeNotFound:
			code = "db_clean_refused"
		case agentwire.CodeDeadlineExceeded:
			code = "db_clean_timeout"
		}
	} else {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(c.Request.Context().Err(), context.DeadlineExceeded) {
			code = "db_clean_timeout"
		}
		meta["error"] = code
	}
	ginctx.SetAuditMeta(c, meta)
	response := gin.H{"error": code}
	if code != "db_clean_timeout" {
		response["detail"] = detail
	}
	c.JSON(http.StatusUnprocessableEntity, response)
}
