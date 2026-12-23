package userops

import (
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// The rename's WordPress URL step must accept every account username, a Plesk
// import's slug user (example_co_il) and a leading "_" included, or it skips
// the rewrite with a warning for no reason.
func TestRefreshableOSUser(t *testing.T) {
	for _, ok := range []string{"alice", "example_co_il", "shop-1", "a", "_lead"} {
		if !agentwire.IsAccountUsername(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "Alice", "a.b", "a/b", "a b", "abcdefghijklmnopqrstuvwxyz0123456"} {
		if agentwire.IsAccountUsername(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}
