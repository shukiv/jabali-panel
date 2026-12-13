// Package accountguard holds account-name policy shared by the panel and agent.
package accountguard

import "strings"

var reservedAccounts = map[string]struct{}{
	"root": {}, "admin": {}, "administrator": {}, "daemon": {}, "bin": {},
	"sys": {}, "sync": {}, "games": {}, "man": {}, "lp": {}, "mail": {},
	"news": {}, "uucp": {}, "proxy": {}, "www-data": {}, "backup": {},
	"list": {}, "irc": {}, "gnats": {}, "nobody": {}, "sshd": {}, "clp": {},
	"mysql": {}, "postgres": {}, "redis": {}, "stalwart": {}, "pdns": {},
	"opendkim": {}, "clamav": {}, "debian": {}, "ubuntu": {}, "_apt": {},
	"messagebus": {}, "polkitd": {}, "crowdsec": {}, "nginx": {},
	"jabali": {}, "jabali-mailrelay": {}, "jabali-mail": {}, "jabali-webmail": {}, "jabalihosted": {},
	"systemd-network": {}, "systemd-resolve": {},
}

// IsReservedAccount reports whether name is a system or service login.
// Names are case-insensitive; any systemd-* account is reserved.
func IsReservedAccount(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return false
	}
	if _, ok := reservedAccounts[n]; ok {
		return true
	}
	return strings.HasPrefix(n, "systemd-")
}
