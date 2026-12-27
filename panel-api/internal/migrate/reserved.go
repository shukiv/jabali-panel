package migrate

import "git.jabali-panel.com/shukivaknin/jabali2/internal/accountguard"

// IsReservedAccount is kept here for migration callers; shared account policy
// lives in internal/accountguard so panel-api and panel-agent use the same set.
// It is the narrow check on purpose: callers use it to skip system accounts on
// the SOURCE server silently, so a customer named like a server group must not
// vanish. The destination create door applies the wide list and says so.
func IsReservedAccount(name string) bool { return accountguard.IsReservedAccount(name) }
