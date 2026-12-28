package api_test

// Changes to an admin account, and changes that grant admin, require a recent
// interactive sign-in: a password change, a password reset, a two-factor
// reset, granting or removing admin, unsuspending, deleting, and creating an
// admin. An API token cannot make them; a session that signed in recently
// can. The same changes to a non-admin account keep working with a token.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// stepUpKratos is a Kratos admin API stub that accepts every identity patch
// and counts them.
func stepUpKratos(t *testing.T) (*httptest.Server, *int32) {
	t.Helper()
	var patches int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			atomic.AddInt32(&patches, 1)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"kid-target"}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &patches
}

type stepUpCaller struct {
	name   string
	claims func(adminID string) *auth.AccessClaims
}

var (
	stepUpToken = stepUpCaller{"api token", func(id string) *auth.AccessClaims {
		return &auth.AccessClaims{UserID: id, IsAdmin: true, Source: auth.SourceUserAPIToken}
	}}
	stepUpStaleSession = stepUpCaller{"stale session", func(id string) *auth.AccessClaims {
		return &auth.AccessClaims{UserID: id, IsAdmin: true, Source: auth.SourceKratos, AuthenticatedAt: time.Now().Add(-3 * time.Hour)}
	}}
	stepUpRecentSession = stepUpCaller{"recent session", func(id string) *auth.AccessClaims {
		return &auth.AccessClaims{UserID: id, IsAdmin: true, Source: auth.SourceKratos, AuthenticatedAt: time.Now().Add(-time.Minute)}
	}}
)

// stepUpAction is one privileged account change: apply sends the request,
// changed reports whether the change reached the account. noKratos leaves the
// Kratos client unset, so a create does not call out to an identity provider.
// suspended seeds the target as suspended.
type stepUpAction struct {
	name      string
	okCode    int
	noKratos  bool
	suspended bool
	apply     func(t *testing.T, r *gin.Engine, targetID string) *httptest.ResponseRecorder
	changed   func(t *testing.T, repo *memUserRepo, targetID string, kratosPatches int32) bool
}

func kratosPatched(_ *testing.T, _ *memUserRepo, _ string, patches int32) bool { return patches > 0 }

var (
	actPasswordChange = stepUpAction{
		name: "password change", okCode: http.StatusOK,
		apply: func(t *testing.T, r *gin.Engine, id string) *httptest.ResponseRecorder {
			return doJSON(t, r, http.MethodPatch, "/api/v1/users/"+id, map[string]any{"password": "brand-new-password-1"})
		},
		changed: kratosPatched,
	}
	actPasswordReset = stepUpAction{
		name: "password reset", okCode: http.StatusOK,
		apply: func(t *testing.T, r *gin.Engine, id string) *httptest.ResponseRecorder {
			return doJSON(t, r, http.MethodPost, "/api/v1/admin/users/"+id+"/password/reset", nil)
		},
		changed: kratosPatched,
	}
	actTwoFactorReset = stepUpAction{
		name: "two-factor reset", okCode: http.StatusOK,
		apply: func(t *testing.T, r *gin.Engine, id string) *httptest.ResponseRecorder {
			return doJSON(t, r, http.MethodPost, "/api/v1/admin/users/"+id+"/2fa/reset", nil)
		},
		changed: kratosPatched,
	}
	actGrantAdmin = stepUpAction{
		name: "grant admin", okCode: http.StatusOK,
		apply: func(t *testing.T, r *gin.Engine, id string) *httptest.ResponseRecorder {
			return doJSON(t, r, http.MethodPatch, "/api/v1/users/"+id, map[string]any{"is_admin": true})
		},
		changed: func(t *testing.T, repo *memUserRepo, id string, _ int32) bool {
			u, err := repo.FindByID(context.Background(), id)
			require.NoError(t, err)
			return u.IsAdmin
		},
	}
	actCreateAdmin = stepUpAction{
		name: "create admin", okCode: http.StatusCreated, noKratos: true,
		apply: func(t *testing.T, r *gin.Engine, _ string) *httptest.ResponseRecorder {
			return doJSON(t, r, http.MethodPost, "/api/v1/users", map[string]any{
				"email": "second-admin@example.com", "password": "password123", "is_admin": true,
			})
		},
		changed: func(t *testing.T, repo *memUserRepo, _ string, _ int32) bool {
			_, err := repo.FindByEmail(context.Background(), "second-admin@example.com")
			if errors.Is(err, repository.ErrNotFound) {
				return false
			}
			require.NoError(t, err)
			return true
		},
	}
)

var (
	actRemoveAdmin = stepUpAction{
		name: "remove admin", okCode: http.StatusOK,
		apply: func(t *testing.T, r *gin.Engine, id string) *httptest.ResponseRecorder {
			return doJSON(t, r, http.MethodPatch, "/api/v1/users/"+id, map[string]any{"is_admin": false})
		},
		changed: func(t *testing.T, repo *memUserRepo, id string, _ int32) bool {
			u, err := repo.FindByID(context.Background(), id)
			require.NoError(t, err)
			return !u.IsAdmin
		},
	}
	actSuspend = stepUpAction{
		name: "suspend", okCode: http.StatusOK,
		apply: func(t *testing.T, r *gin.Engine, id string) *httptest.ResponseRecorder {
			return doJSON(t, r, http.MethodPost, "/api/v1/admin/users/"+id+"/suspend", nil)
		},
		changed: func(t *testing.T, repo *memUserRepo, id string, _ int32) bool {
			u, err := repo.FindByID(context.Background(), id)
			require.NoError(t, err)
			return u.Suspended
		},
	}
	actUnsuspend = stepUpAction{
		name: "unsuspend", okCode: http.StatusOK, suspended: true,
		apply: func(t *testing.T, r *gin.Engine, id string) *httptest.ResponseRecorder {
			return doJSON(t, r, http.MethodPost, "/api/v1/admin/users/"+id+"/unsuspend", nil)
		},
		changed: func(t *testing.T, repo *memUserRepo, id string, _ int32) bool {
			u, err := repo.FindByID(context.Background(), id)
			require.NoError(t, err)
			return !u.Suspended
		},
	}
	actDelete = stepUpAction{
		name: "delete", okCode: http.StatusNoContent,
		apply: func(t *testing.T, r *gin.Engine, id string) *httptest.ResponseRecorder {
			return doJSON(t, r, http.MethodDelete, "/api/v1/users/"+id, nil)
		},
		changed: func(t *testing.T, repo *memUserRepo, id string, _ int32) bool {
			_, err := repo.FindByID(context.Background(), id)
			if errors.Is(err, repository.ErrNotFound) {
				return true
			}
			require.NoError(t, err)
			return false
		},
	}
)

// stepUpRepo keeps the suspended flag, which memUserRepo.SetSuspended drops.
type stepUpRepo struct{ *memUserRepo }

func (r stepUpRepo) SetSuspended(_ context.Context, id string, suspended bool, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if u, ok := r.byID[id]; ok {
		u.Suspended = suspended
	}
	return nil
}

// stepUpSetup seeds the calling admin, a second admin (so nothing trips the
// last-admin guard) and the target, and builds the users router for caller.
func stepUpSetup(t *testing.T, caller stepUpCaller, action stepUpAction, targetAdmin bool) (*gin.Engine, *memUserRepo, string, *int32) {
	t.Helper()
	repo := newMemUserRepo()
	admin := makeUser(t, "admin@example.com", true, "adminpassword")
	repo.seed(admin)
	repo.seed(makeUser(t, "other-admin@example.com", true, "adminpassword"))
	target := makeUser(t, "target@example.com", targetAdmin, "targetpassword")
	target.KratosIdentityID = ptr("kid-target")
	target.Suspended = action.suspended
	repo.seed(target)
	srv, patches := stepUpKratos(t)
	kratosURL := srv.URL
	if action.noKratos {
		kratosURL = ""
	}
	// Deleting an admin lists their root cron jobs first and keeps the account
	// when it cannot: the store is wired, and holds none.
	wireCron := func(cfg *api.UserHandlerConfig) { cfg.CronJobs = noCronJobs{} }
	return buildRouterWithKratosCfg(stepUpRepo{repo}, kratosURL, caller.claims(admin.ID), wireCron), repo, target.ID, patches
}

// noCronJobs is a cron store with no jobs.
type noCronJobs struct{ repository.CronJobRepository }

func (noCronJobs) ListByUserID(context.Context, string) ([]*models.CronJob, error) { return nil, nil }

func TestAdminAccountChanges_RequireRecentSignIn(t *testing.T) {
	t.Parallel()
	cases := []struct {
		action      stepUpAction
		targetAdmin bool
	}{
		{actPasswordChange, true},
		{actPasswordReset, true},
		{actTwoFactorReset, true},
		{actGrantAdmin, false},
		{actCreateAdmin, false},
		{actRemoveAdmin, true},
		{actUnsuspend, true},
		{actDelete, true},
	}
	for _, tc := range cases {
		for _, refused := range []struct {
			caller  stepUpCaller
			errCode string
		}{
			{stepUpToken, "stepup_unavailable"},
			{stepUpStaleSession, "stepup_required"},
		} {
			t.Run(tc.action.name+"/"+refused.caller.name, func(t *testing.T) {
				r, repo, targetID, patches := stepUpSetup(t, refused.caller, tc.action, tc.targetAdmin)
				rec := tc.action.apply(t, r, targetID)
				require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
				assert.Contains(t, rec.Body.String(), refused.errCode)
				assert.False(t, tc.action.changed(t, repo, targetID, atomic.LoadInt32(patches)), "a refused request changes nothing")
			})
		}
		t.Run(tc.action.name+"/"+stepUpRecentSession.name, func(t *testing.T) {
			r, repo, targetID, patches := stepUpSetup(t, stepUpRecentSession, tc.action, tc.targetAdmin)
			rec := tc.action.apply(t, r, targetID)
			require.Equal(t, tc.action.okCode, rec.Code, rec.Body.String())
			assert.True(t, tc.action.changed(t, repo, targetID, atomic.LoadInt32(patches)))
		})
	}
}

// The same changes to a non-admin account keep today's behaviour: an admin's
// API token may make them.
func TestNonAdminAccountChanges_TokenStillAllowed(t *testing.T) {
	t.Parallel()
	for _, action := range []stepUpAction{actPasswordChange, actPasswordReset, actTwoFactorReset, actSuspend, actUnsuspend, actDelete} {
		t.Run(action.name, func(t *testing.T) {
			r, repo, targetID, patches := stepUpSetup(t, stepUpToken, action, false)
			rec := action.apply(t, r, targetID)
			require.Equal(t, action.okCode, rec.Code, rec.Body.String())
			assert.True(t, action.changed(t, repo, targetID, atomic.LoadInt32(patches)))
		})
	}
	t.Run("create non-admin", func(t *testing.T) {
		r, repo, _, _ := stepUpSetup(t, stepUpToken, actCreateAdmin, false)
		rec := doJSON(t, r, http.MethodPost, "/api/v1/users", map[string]any{
			"email": "tenant@example.com", "password": "password123",
		})
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
		_, err := repo.FindByEmail(context.Background(), "tenant@example.com")
		require.NoError(t, err)
	})
	// Re-sending an admin's current is_admin value with another edit grants
	// nothing new, so it needs no fresh sign-in.
	t.Run("name change on admin", func(t *testing.T) {
		r, repo, targetID, _ := stepUpSetup(t, stepUpToken, actGrantAdmin, true)
		rec := doJSON(t, r, http.MethodPatch, "/api/v1/users/"+targetID, map[string]any{"name_first": "Renamed", "is_admin": true})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		u, err := repo.FindByID(context.Background(), targetID)
		require.NoError(t, err)
		assert.Equal(t, "Renamed", u.NameFirst)
	})
}

// Suspending an admin stays refused for every caller, a recent session
// included: admins are the only way to lift a suspension.
func TestAdminSuspend_RefusedForEveryCaller(t *testing.T) {
	t.Parallel()
	for _, caller := range []stepUpCaller{stepUpToken, stepUpStaleSession, stepUpRecentSession} {
		t.Run(caller.name, func(t *testing.T) {
			r, repo, targetID, _ := stepUpSetup(t, caller, actSuspend, true)
			rec := actSuspend.apply(t, r, targetID)
			require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "cannot_suspend_admin")
			assert.False(t, actSuspend.changed(t, repo, targetID, 0))
		})
	}
}
