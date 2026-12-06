package api

import (
	"errors"
	"net/http"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dbconsoleops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/sso"
)

// A console opened for a suspended account is a 409 account_suspended, the
// same answer the other refused actions of a suspended account give, not a 500.
func TestSSOIssueFailure_SuspendedAccountIs409(t *testing.T) {
	// dbconsoleops.Issue wraps a provisioning error with ErrShadowProvisioning.
	err := errors.Join(dbconsoleops.ErrShadowProvisioning, sso.ErrAccountSuspended)
	status, code, outcome := ssoIssueFailure(err)
	if status != http.StatusConflict || code != "account_suspended" || outcome != "unauthorized:account_suspended" {
		t.Fatalf("got %d %q %q", status, code, outcome)
	}
}
