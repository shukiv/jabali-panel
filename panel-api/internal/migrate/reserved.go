package migrate

import "git.jabali-panel.com/shukivaknin/jabali2/internal/accountguard"

// IsReservedAccount is kept here for migration callers; shared account policy
// lives in internal/accountguard so panel-api and panel-agent use the same set.
func IsReservedAccount(name string) bool { return accountguard.IsReservedNewAccountName(name) }
