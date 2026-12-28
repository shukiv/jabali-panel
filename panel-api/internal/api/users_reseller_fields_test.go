package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// Reseller lite L1a: is_reseller and parent_user_id are never taken from a
// request body and never shown in a response. memUserRepo.Update copies only
// the allowlisted columns, so it would hide a handler that sets the fields:
// recordingUserRepo keeps the struct each write was handed instead.
type recordingUserRepo struct {
	*memUserRepo
	mu      sync.Mutex
	written []models.User
}

func (r *recordingUserRepo) record(u *models.User) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.written = append(r.written, *u)
}

func (r *recordingUserRepo) Create(ctx context.Context, u *models.User) error {
	r.record(u)
	return r.memUserRepo.Create(ctx, u)
}

func (r *recordingUserRepo) Update(ctx context.Context, u *models.User) error {
	r.record(u)
	return r.memUserRepo.Update(ctx, u)
}

// SetPackageID records the column write as a row carrying only the id and plan.
func (r *recordingUserRepo) SetPackageID(ctx context.Context, id string, packageID *string) error {
	r.record(&models.User{ID: id, PackageID: packageID})
	return r.memUserRepo.SetPackageID(ctx, id, packageID)
}

func (r *recordingUserRepo) writes() []models.User {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]models.User(nil), r.written...)
}

// requireNoResellerKeys fails if a JSON object response carries either field.
func requireNoResellerKeys(t *testing.T, body []byte) {
	t.Helper()
	var obj map[string]any
	require.NoError(t, json.Unmarshal(body, &obj), "body: %s", body)
	require.NotContains(t, obj, "is_reseller")
	require.NotContains(t, obj, "parent_user_id")
}

func TestUsers_ResellerFieldsInBody_NeverReachRepo(t *testing.T) {
	t.Parallel()
	reseller := ids.NewULID()

	cases := []struct {
		name   string
		admin  bool   // the caller is an admin (else the account itself)
		method string // POST creates; PATCH edits the target
		body   map[string]any
		want   int
	}{
		{"admin create", true, http.MethodPost, map[string]any{
			"email": "new@example.com", "password": "password123",
		}, http.StatusCreated},
		{"admin update", true, http.MethodPatch, map[string]any{"name_first": "Renamed"}, http.StatusOK},
		{"admin update with package", true, http.MethodPatch, map[string]any{"package_id": "PKG"}, http.StatusOK},
		{"tenant update", false, http.MethodPatch, map[string]any{"name_first": "Renamed"}, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := &recordingUserRepo{memUserRepo: newMemUserRepo()}
			admin := makeUser(t, "admin@example.com", true, "adminpassword")
			target := makeUser(t, "u@example.com", false, "password01")
			repo.seed(admin)
			repo.seed(target)
			pkgRepo := newMemPackageRepo()
			pkg := &models.HostingPackage{ID: ids.NewULID(), Name: "Basic"}
			pkgRepo.seed(pkg)

			claims := &auth.AccessClaims{UserID: target.ID}
			if tc.admin {
				claims = &auth.AccessClaims{UserID: admin.ID, IsAdmin: true}
			}
			body := map[string]any{"is_reseller": true, "parent_user_id": reseller}
			for k, v := range tc.body {
				if v == "PKG" {
					v = pkg.ID
				}
				body[k] = v
			}
			path := "/api/v1/users"
			if tc.method == http.MethodPatch {
				path += "/" + target.ID
			}

			r := buildRouterWithPackages(repo, pkgRepo, claims)
			rec := doJSON(t, r, tc.method, path, body)
			require.Equal(t, tc.want, rec.Code, rec.Body.String())
			requireNoResellerKeys(t, rec.Body.Bytes())

			writes := repo.writes()
			require.NotEmpty(t, writes, "the request must reach the repository")
			for _, u := range writes {
				require.False(t, u.IsReseller, "is_reseller written from a request body")
				require.Nil(t, u.ParentUserID, "parent_user_id written from a request body")
			}
		})
	}
}

// A customer cannot leave its reseller or make itself a reseller by PATCHing
// its own account, and reading it shows neither field.
func TestUsers_CustomerCannotDetachFromReseller(t *testing.T) {
	t.Parallel()
	repo := &recordingUserRepo{memUserRepo: newMemUserRepo()}
	reseller := ids.NewULID()
	customer := makeUser(t, "c@example.com", false, "password01")
	customer.ParentUserID = &reseller
	repo.seed(customer)

	r := buildRouter(repo, &auth.AccessClaims{UserID: customer.ID})
	rec := doJSON(t, r, http.MethodPatch, "/api/v1/users/"+customer.ID, map[string]any{
		"name_first": "Renamed", "is_reseller": true, "parent_user_id": nil,
	})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	requireNoResellerKeys(t, rec.Body.Bytes())

	writes := repo.writes()
	require.Len(t, writes, 1)
	require.False(t, writes[0].IsReseller)
	require.NotNil(t, writes[0].ParentUserID)
	require.Equal(t, reseller, *writes[0].ParentUserID)

	rec = doJSON(t, r, http.MethodGet, "/api/v1/users/"+customer.ID, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	requireNoResellerKeys(t, rec.Body.Bytes())
}
