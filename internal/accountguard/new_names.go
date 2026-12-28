package accountguard

import "strings"

// systemFPMSlugs are non-tenant FPM pools that live beside the hosting
// accounts' pools (unit, drop-in, master conf, pool file, socket, version
// pin), e.g. phpMyAdmin's "pma". A hosting account must never share one.
var systemFPMSlugs = []string{"pma"}

// SystemFPMSlugs returns the system FPM pool slugs.
func SystemFPMSlugs() []string { return append([]string(nil), systemFPMSlugs...) }

// IsSystemFPMSlug reports whether name is a system FPM pool slug.
func IsSystemFPMSlug(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	for _, s := range systemFPMSlugs {
		if n == s {
			return true
		}
	}
	return false
}

// reservedNewNames are server accounts and groups a new hosting account
// must not take, beyond the logins in reservedAccounts.
var reservedNewNames = map[string]struct{}{
	"docker": {}, "dockremap": {}, "ftp": {}, "dhcpcd": {}, "_aide": {},
	"uuidd": {}, "tcpdump": {}, "debian-exim": {}, "postfix": {},
	"postdrop": {}, "_chrony": {}, "ntpsec": {}, "unbound": {}, "tss": {},
	"dnsmasq": {}, "avahi": {}, "statd": {}, "_rpc": {}, "kratos": {},
	"kvm": {}, "libvirt": {}, "lxd": {}, "incus": {}, "sudo": {}, "adm": {},
	"shadow": {}, "disk": {}, "staff": {}, "crontab": {}, "ssl-cert": {},
	"systemd-journal": {},
}

// IsReservedNewAccountName reports whether name may not be given to a NEW
// hosting account (create, rename, import). It is wider than
// IsReservedAccount, which also guards accounts that already exist and so
// must not grow: widening it would lock an existing tenant out of its
// own SSH, containment and delete operations.
func IsReservedNewAccountName(name string) bool {
	if IsReservedAccount(name) || IsSystemFPMSlug(name) {
		return true
	}
	n := strings.ToLower(strings.TrimSpace(name))
	if _, ok := reservedNewNames[n]; ok {
		return true
	}
	return strings.HasPrefix(n, "jabali")
}
