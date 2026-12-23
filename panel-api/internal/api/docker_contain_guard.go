package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dockerapp"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// refuseDockerContained answers 409 account_contained and reports true when
// the owner userID (nil = admin app) is contained(docker). C2b-4: the guard
// keys on the containment record, so it holds for an app with no marker too,
// and a containment read error refuses as well.
func refuseDockerContained(c *gin.Context, repo repository.AccountContainmentRepository, userID *string) bool {
	if err := containedErr(c.Request.Context(), repo, userID); err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": "account_contained", "detail": containops.AccountContainedDetail})
		return true
	}
	return false
}

// containedErr is the nil-safe form of containops.DockerGuard: a nil repo is an
// unwired fixture (production wiring is pinned by a test).
func containedErr(ctx context.Context, repo repository.AccountContainmentRepository, userID *string) error {
	if repo == nil {
		return nil
	}
	return containops.DockerGuard(ctx, repo, userID)
}

// TenantValidateGate is the tenant compose gate (tenant_validate, caps, owner
// slice) as a containops.TenantGate, so a containment release starts an app
// through the same fail-closed gate the admin "start" uses.
func TenantValidateGate(cat *dockerapp.Catalog, users repository.UserRepository) containops.TenantGate {
	h := &dockerAppHandler{cfg: DockerAppHandlerConfig{Catalog: cat, Users: users}}
	return func(ctx context.Context, app *models.DockerApp, params map[string]any) error {
		return h.applyTenantValidateParams(ctx, app, params)
	}
}

// isAccountContained reports whether err is the containment refusal.
func isAccountContained(err error) bool { return errors.Is(err, containops.ErrAccountContained) }
