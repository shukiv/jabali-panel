package middleware

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// ImpersonateHeader carries an active impersonation grant id (ADR-0128).
const ImpersonateHeader = "X-Jabali-Act-As"

// userByID is the narrow slice of the user repository the override needs
// (repository.UserRepository satisfies it). Keeping it narrow lets tests fake
// it with one method.
type userByID interface {
	FindByID(ctx context.Context, id string) (*models.User, error)
}

// ResolveImpersonation applies an admin or reseller "act-as" override (ADR-0128). It is
// mounted AFTER RequireKratosSession and is a no-op unless the
// X-Jabali-Act-As header is present.
//
// Security (see ADR-0128): admins retain their original checks. A real reseller
// may use only its own active grant for an existing, active, non-admin,
// non-reseller customer whose ParentUserID still matches the reseller. On
// success it replaces the effective claims with the target user's ordinary
// tenant claims and records the grantor in ImpersonatedBy. Other callers that
// carry the header are ignored. A grant-capable caller with an invalid grant
// gets 403 impersonation_invalid rather than silently continuing as itself.
func ResolveImpersonation(
	grants repository.ImpersonationGrantRepository,
	users userByID,
	now func() time.Time,
) gin.HandlerFunc {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return func(c *gin.Context) {
		// Grant-management endpoints always run as the real caller so either
		// an admin or reseller can exit while an X-Jabali-Act-As header is set.
		path := c.Request.URL.Path
		if strings.HasPrefix(path, "/api/v1/admin/impersonation") || strings.HasPrefix(path, "/api/v1/reseller/impersonation") {
			c.Next()
			return
		}
		gid := c.GetHeader(ImpersonateHeader)
		if gid == "" && c.Request.Method == http.MethodGet {
			// Full-navigation downloads (window.location.href) can't set the
			// X-Jabali-Act-As header, so honor an ?act_as=<grant> query param
			// on GET requests. Validation is identical (the grant must belong
			// to the real admin), so this grants nothing the header wouldn't.
			// GET-only keeps mutations on the header path. (GH #320)
			gid = c.Query("act_as")
		}
		if gid == "" {
			c.Next()
			return
		}
		real := ginctx.Claims(c)
		realReseller := real != nil && authz.CanManageCustomers(authz.FromClaims(real))
		if real == nil || (!real.IsAdmin && !realReseller) {
			// Only a real admin or reseller can impersonate. Ignore the header
			// silently for a tenant; they still get exactly their own scope.
			c.Next()
			return
		}
		fail := func() {
			c.JSON(http.StatusForbidden, gin.H{
				"error":   "impersonation_invalid",
				"message": "impersonation grant is invalid, expired, or not yours",
			})
			c.Abort()
		}
		grant, err := grants.FindActive(c.Request.Context(), gid, now())
		if err != nil || grant == nil || grant.AdminUserID != real.UserID {
			fail()
			return
		}
		target, err := users.FindByID(c.Request.Context(), grant.TargetUserID)
		if err != nil || target == nil || target.IsAdmin {
			// Target gone or (defensively) an admin — never act as another
			// admin. Refuse rather than fall back to admin scope.
			fail()
			return
		}
		if realReseller && (target.IsReseller || target.Suspended || target.ParentUserID == nil || *target.ParentUserID != real.UserID) {
			fail()
			return
		}
		ginctx.SetClaims(c, &auth.AccessClaims{
			UserID:              target.ID,
			Email:               target.Email,
			IsAdmin:             false,
			Source:              real.Source,
			ImpersonatedBy:      real.UserID,
			ImpersonatorIsAdmin: real.IsAdmin,
		})
		c.Next()
	}
}
