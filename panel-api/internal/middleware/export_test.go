package middleware

import "github.com/gin-gonic/gin"

// SetRequireAdminDeniedHook makes RequireAdmin call f for each request it
// refuses to a non-admin, until restore runs. Tests only: this file is not
// part of the panel's build, so no production code can set the hook.
func SetRequireAdminDeniedHook(f func(c *gin.Context)) (restore func()) {
	prev := requireAdminDenied
	requireAdminDenied = f
	return func() { requireAdminDenied = prev }
}
