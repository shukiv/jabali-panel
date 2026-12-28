package commands

import (
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/dbreserve"
)

// The database verbs never touch this server's own databases and database
// accounts (internal/dbreserve), whatever the caller sends: the panel checks
// names first, and this holds when one gets past it — an admin-only name typed
// into the CLI, or a backup restore driven by an uploaded file (GH #1993).

// reservedDatabaseRefusal is the error for a database name the verbs refuse,
// or nil.
func reservedDatabaseRefusal(name string) error {
	if dbreserve.Database(name) {
		return &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "refused: " + name + " is one of this server's own databases"}
	}
	return nil
}

// reservedDBUserRefusal is the error for a database user name the verbs
// refuse, or nil.
func reservedDBUserRefusal(name string) error {
	if dbreserve.User(name) {
		return &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "refused: " + name + " is one of this server's own database accounts"}
	}
	return nil
}

// dbHelperSuffixes end the names of the panel's own helper accounts: the
// phpMyAdmin shadow, the PostgreSQL admin role and the shadow admin. A new
// tenant account may not take one. This is checked on create only: drop,
// grant, revoke, rotate and the suspension lock must keep working on the
// existing helper accounts, so it is not part of reservedDBUserRefusal.
var dbHelperSuffixes = []string{"_mysqladmin", "_pgadmin", "_shadowadmin"}

// reservedHelperSuffixRefusal is the error for a new account name that ends
// in a helper suffix, or nil.
func reservedHelperSuffixRefusal(name string) error {
	for _, suffix := range dbHelperSuffixes {
		if strings.HasSuffix(name, suffix) {
			return &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "refused: names ending in _mysqladmin, _pgadmin or _shadowadmin are reserved for the panel"}
		}
	}
	return nil
}
