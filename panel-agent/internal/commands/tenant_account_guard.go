package commands

import (
	"context"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/accountguard"
)

// requireTenantAccount refuses OS accounts that the panel cannot safely treat
// as tenant accounts. Older panel callers may omit expected_uid; they still
// must not act on reserved or system-range accounts.
func requireTenantAccount(ctx context.Context, username string, expected *uint32) *agentwire.AgentError {
	var err error
	if expected != nil {
		_, err = verifyOwnedUser(ctx, username, expected)
	} else {
		if accountguard.IsReservedAccount(username) {
			return &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: fmt.Sprintf("tenant account verification failed: account %q is reserved; account left untouched", username)}
		}
		var uid uint32
		uid, err = currentOwnedUID(ctx, username)
		if err == nil && uid < readUIDMin() {
			err = fmt.Errorf("user %q has system UID %d below UID_MIN %d", username, uid, readUIDMin())
		}
	}
	if err == nil {
		return nil
	}
	return &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "tenant account verification failed: " + err.Error()}
}
