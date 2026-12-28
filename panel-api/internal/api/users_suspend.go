package api

import (
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/suspendops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/workerops"
)

// users_suspend.go — admin suspend/unsuspend. The multi-step cascade (DB flag,
// Kratos identity state + whoami invalidation, domain disable, Docker stop, OS
// user lock) lives in userops.Suspend/Unsuspend so the `jabali user
// suspend`/`unsuspend` CLI shares exactly the same behaviour (JAB-127).

type suspendRequest struct {
	// Reason is operator-facing audit text surfaced in the admin user list.
	Reason string `json:"reason"`
}

// suspendDeps wires userops.Deps from the handler config.
func (h *userHandler) suspendDeps() userops.Deps {
	return userops.Deps{
		Users:        h.cfg.Repo,
		Resellers:    h.cfg.Resellers,
		Domains:      h.cfg.Domains,
		DockerApps:   h.cfg.DockerApps,
		FtpAccounts:  h.cfg.FtpAccounts,
		Packages:     h.cfg.Packages,
		Agent:        h.cfg.Agent,
		KratosClient: h.cfg.KratosClient,
		Log:          slog.Default(),

		MailCredentials: h.cfg.MailCredentials,
		Suspension: &suspendops.Deps{
			CronJobs: h.cfg.CronJobs,
			DBUsers:  h.cfg.DatabaseUsers,
			Apps:     h.cfg.PythonApps,

			CronContained: containops.CronHeldFunc(h.cfg.AccountContainments),

			HoldWorkers:    workerops.HoldFunc(h.workerDeps()),
			ReleaseWorkers: workerops.ReleaseFunc(h.workerDeps()),
		},
	}
}

// workerDeps is what a suspension needs to stop and start the account's
// background workers.
func (h *userHandler) workerDeps() workerops.Deps {
	return workerops.Deps{
		Users: h.cfg.Repo, Packages: h.cfg.Packages, Workers: h.cfg.BackgroundWorkers,
		SSOKey: h.cfg.SSOKey, Agent: h.cfg.Agent, Containments: h.cfg.AccountContainments,
	}
}

// suspend handles POST /admin/users/:id/suspend.
//
// Suspending an admin user is refused — admins are the only path to
// re-enable anyone, so we never lock the whole panel out. Kratos client nil
// (dev binaries) is surfaced as a warning, not a hard failure.
func (h *userHandler) suspend(c *gin.Context) {
	userID := c.Param("id")
	if userID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "user id required"})
		return
	}

	var req suspendRequest
	_ = c.ShouldBindJSON(&req) // body optional

	ctx := c.Request.Context()
	user, err := h.cfg.Repo.FindByID(ctx, userID)
	if err != nil || user == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
		return
	}
	if user.IsAdmin {
		c.JSON(http.StatusUnprocessableEntity, gin.H{
			"error":  "cannot_suspend_admin",
			"detail": "Refusing to suspend an admin user. Demote first via /admin/users.",
		})
		return
	}

	res, err := userops.Suspend(ctx, h.suspendDeps(), user, req.Reason)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "suspend_db_write_failed", "detail": err.Error()})
		return
	}
	if res.AlreadySuspended {
		// Any admin suspend takes ownership, even when another actor had
		// already suspended this account.
		if h.cfg.Resellers != nil {
			if err := h.cfg.Resellers.SetCustomerSuspendedByReseller(ctx, user.ID, false); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
				return
			}
		}
		resp := gin.H{"ok": true, "already_suspended": true, "domains_disabled": int64(0)}
		if len(res.CustomerErrors) > 0 {
			resp["customer_errors"] = res.CustomerErrors
		}
		c.JSON(http.StatusOK, resp)
		return
	}

	resp := gin.H{"ok": true, "domains_disabled": res.DomainsDisabled}
	if res.KratosWarning != "" {
		resp["kratos_warning"] = res.KratosWarning
	}
	if res.DomainWarning != "" {
		resp["domain_warning"] = res.DomainWarning
	}
	if res.OSWarning != "" {
		resp["os_warning"] = res.OSWarning
	}
	if res.MailWarning != "" {
		resp["mail_warning"] = res.MailWarning
	}
	if len(res.CustomerErrors) > 0 {
		resp["customer_errors"] = res.CustomerErrors
	}
	c.JSON(http.StatusOK, resp)
}

// unsuspend handles POST /admin/users/:id/unsuspend. Reverses the cascade.
func (h *userHandler) unsuspend(c *gin.Context) {
	userID := c.Param("id")
	if userID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "user id required"})
		return
	}

	ctx := c.Request.Context()
	user, err := h.cfg.Repo.FindByID(ctx, userID)
	if err != nil || user == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
		return
	}
	// Unsuspending an admin account requires a recent interactive sign-in.
	if user.IsAdmin && !requireRecentAuth(c, h.cfg.KratosClient, stepUpWindow) {
		return
	}

	res, err := userops.Unsuspend(ctx, h.suspendDeps(), user)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "unsuspend_db_write_failed", "detail": err.Error()})
		return
	}
	if res.AlreadyActive {
		resp := gin.H{"ok": true, "already_active": true, "domains_enabled": int64(0)}
		if len(res.CustomerErrors) > 0 {
			resp["customer_errors"] = res.CustomerErrors
		}
		c.JSON(http.StatusOK, resp)
		return
	}

	resp := gin.H{"ok": true, "domains_enabled": res.DomainsEnabled}
	if res.KratosWarning != "" {
		resp["kratos_warning"] = res.KratosWarning
	}
	if res.DomainWarning != "" {
		resp["domain_warning"] = res.DomainWarning
	}
	if res.OSWarning != "" {
		resp["os_warning"] = res.OSWarning
	}
	if res.MailWarning != "" {
		resp["mail_warning"] = res.MailWarning
	}
	if len(res.CustomerErrors) > 0 {
		resp["customer_errors"] = res.CustomerErrors
	}
	c.JSON(http.StatusOK, resp)
}
