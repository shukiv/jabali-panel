package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
)

// A reseller acting as a customer cannot change the customer's email address;
// an unchanged address and other fields still save. Admin act-as and the
// customer itself keep the power.
func TestUsers_Patch_EmailChangeActAs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		impBy      string
		impAdmin   bool
		email      string
		wantStatus int
		wantEmail  string
		wantFirst  string
	}{
		{"reseller same email other case and spaces", "rs1", false, "  CUST@Example.com ", http.StatusOK, "cust@example.com", "Renamed"},
		{"reseller different email", "rs1", false, "other@example.com", http.StatusForbidden, "cust@example.com", "Orig"},
		{"admin different email", "ad1", true, "other@example.com", http.StatusOK, "other@example.com", "Renamed"},
		{"plain tenant different email", "", false, "other@example.com", http.StatusOK, "other@example.com", "Renamed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := newMemUserRepo()
			u := makeUser(t, "cust@example.com", false, "password01")
			u.NameFirst = "Orig"
			repo.seed(u)

			r := buildRouter(repo, &auth.AccessClaims{UserID: u.ID, ImpersonatedBy: tc.impBy, ImpersonatorIsAdmin: tc.impAdmin})
			rec := doJSON(t, r, http.MethodPatch, "/api/v1/users/"+u.ID, map[string]any{
				"email":      tc.email,
				"name_first": "Renamed",
			})
			require.Equal(t, tc.wantStatus, rec.Code, rec.Body.String())
			if tc.wantStatus == http.StatusForbidden {
				assert.Contains(t, rec.Body.String(), "act_as_cannot_change_email")
			}
			after, err := repo.FindByID(context.Background(), u.ID)
			require.NoError(t, err)
			assert.Equal(t, tc.wantEmail, after.Email)
			assert.Equal(t, tc.wantFirst, after.NameFirst)
		})
	}
}
