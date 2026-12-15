package middleware

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
)

// RequireAdmin returns a middleware that responds 403 unless the context
// carries verified admin claims. If no claims are present (i.e. RequireAuth
// did not run first), it returns 401 — surfacing the misconfiguration
// rather than accidentally allowing the request.
func RequireAdmin() gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := ginctx.Claims(c)
		if claims == nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthenticated"})
			return
		}
		if !claims.IsAdmin {
			if requireAdminDenied != nil {
				requireAdminDenied(c)
			}
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "forbidden"})
			return
		}
		c.Next()
	}
}

// RequireReseller returns a middleware that admits only a non-impersonated
// reseller caller. It must follow RequireAuth, like RequireAdmin.
func RequireReseller() gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := ginctx.Claims(c)
		if claims == nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthenticated"})
			return
		}
		if !authz.CanManageCustomers(authz.FromClaims(claims)) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "forbidden"})
			return
		}
		c.Next()
	}
}

// requireAdminDenied is called for each request RequireAdmin refuses to a
// non-admin. Only this package's tests set it (export_test.go), to learn
// which routes are admin-only (ADR "central authorization"); it is nil in
// every build of the panel.
var requireAdminDenied func(c *gin.Context)

// RequireOwner returns a middleware that responds 403 unless the caller
// is either an admin or the owner of the resource identified by the named
// path parameter. Example:
//
//	router.GET("/users/:id", RequireAuth(iss), RequireOwner("id"), handler)
//
// The decision is authz.CanActOnUser: today an admin, or the caller whose
// UserID is the parameter. Admins always pass so operators can reach into
// any user's data.
func RequireOwner(paramName string) gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := ginctx.Claims(c)
		if claims == nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthenticated"})
			return
		}
		if !authz.CanActOnUser(authz.FromClaims(claims), c.Param(paramName)) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "forbidden"})
			return
		}
		c.Next()
	}
}
