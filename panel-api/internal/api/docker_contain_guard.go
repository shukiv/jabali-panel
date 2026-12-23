package api

import (
	"context"
	"errors"
	"log/slog"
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
		if containRefusalIsContained(c.Request.Context(), derefUserID(userID), err) {
			c.JSON(http.StatusConflict, gin.H{"error": "account_contained", "detail": containops.AccountContainedDetail})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		}
		return true
	}
	return false
}

// containRefusalIsContained classifies a non-nil containops guard error: true
// for ErrAccountContained (answer 409 account_contained), false for anything
// else (answer an internal error; never say "contained" for an unread record).
// The false case logs once with the owner and the error. The caller refuses
// either way.
func containRefusalIsContained(ctx context.Context, userID string, err error) bool {
	if errors.Is(err, containops.ErrAccountContained) {
		return true
	}
	slog.ErrorContext(ctx, "containment check failed: refusing", "user_id", userID, "err", err)
	return false
}

func derefUserID(userID *string) string {
	if userID == nil {
		return ""
	}
	return *userID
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
