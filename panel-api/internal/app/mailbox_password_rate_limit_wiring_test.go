package app

import (
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/config"
)

// Changing a mailbox password is wired with the strict per-user limit
// (rl.StrictPerActor): the route carries one handler more than PATCH on the
// same mailbox, which has no per-route middleware.
func TestMailboxPasswordChangeCarriesTheStrictLimit(t *testing.T) {
	handlers := map[string]int{}
	prev := gin.DebugPrintRouteFunc
	gin.DebugPrintRouteFunc = func(method, path, _ string, n int) {
		handlers[method+" "+path] = n
	}
	t.Cleanup(func() { gin.DebugPrintRouteFunc = prev })

	cfg := config.Defaults()
	cfg.Server.Env = config.EnvDevelopment // debug mode: gin reports each route as it is registered
	cfg.Auth.Kratos.PublicURL = "http://127.0.0.1:4433"
	cfg.Auth.Kratos.AdminURL = "http://127.0.0.1:4434"
	NewWithDeps(cfg, fullDeps())

	change, ok := handlers["POST /api/v1/mailboxes/:mbid/rotate-password"]
	if !ok {
		t.Fatal("POST /api/v1/mailboxes/:mbid/rotate-password not registered")
	}
	patch, ok := handlers["PATCH /api/v1/mailboxes/:mbid"]
	if !ok {
		t.Fatal("PATCH /api/v1/mailboxes/:mbid not registered")
	}
	if change != patch+1 {
		t.Errorf("rotate-password has %d handlers, want %d (PATCH's %d plus the strict limit)", change, patch+1, patch)
	}
}
