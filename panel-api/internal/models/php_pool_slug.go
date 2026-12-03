package models

import (
	"fmt"
	"strings"
)

// PoolSlug returns the on-disk / systemd-instance identity for a PHP-FPM pool
// (GH #329). It MUST match the agent's derivation in php_pool_apply.go exactly.
//
//   - The user's default pool (isDefault) keeps slug == username — the legacy
//     /run/php/jabali-<user> socket and jabali-fpm@<user> master, byte-identical
//     to pre-#329 so existing vhosts never break.
//   - A per-version pool gets slug "<username>-php<version>" (e.g. alice-php8.2),
//     which the agent provisions as an additional master running as the same OS
//     user.
func PoolSlug(username, phpVersion string, isDefault bool) string {
	if isDefault {
		return username
	}
	return fmt.Sprintf("%s-php%s", username, phpVersion)
}

// PoolSocketPath returns the FPM Unix socket path for a pool — the value nginx
// fastcgi_pass targets and the reconciler polls for readiness. Mirrors the
// agent: /run/php/jabali-<slug>/fpm.sock.
func PoolSocketPath(username, phpVersion string, isDefault bool) string {
	return fmt.Sprintf("/run/php/jabali-%s/fpm.sock", PoolSlug(username, phpVersion, isDefault))
}

// PoolSiteSocketPath is the socket of one domain bound to a pool (GH #2680):
// /run/php/jabali-<slug>/s-<lower domain ID>.sock. "" when that path is 108
// bytes or more, which no unix socket can bind: the domain stays on the account
// socket. Mirrors the agent's siteSocketPath and its length rule.
func PoolSiteSocketPath(username, phpVersion string, isDefault bool, domainID string) string {
	p := fmt.Sprintf("/run/php/jabali-%s/s-%s.sock", PoolSlug(username, phpVersion, isDefault), strings.ToLower(domainID))
	if len(p) >= 108 {
		return ""
	}
	return p
}

// DedicatedPoolSlug is the slug of a domain's dedicated PHP-FPM master (GH #2680
// phase 2): the bound pool's slug plus "-s<lower domain ULID>". Mirrors the
// agent's grammar (php_fpm_reap.go poolSlugRE).
func DedicatedPoolSlug(username, phpVersion string, isDefault bool, domainID string) string {
	return PoolSlug(username, phpVersion, isDefault) + "-s" + strings.ToLower(domainID)
}

// DedicatedSocketPath is the socket of a dedicated master: its own run dir,
// /run/php/jabali-<dedicated slug>/fpm.sock. "" when the path is 108 bytes or
// more, which no unix socket can bind (the domain then stays a section).
func DedicatedSocketPath(username, phpVersion string, isDefault bool, domainID string) string {
	p := fmt.Sprintf("/run/php/jabali-%s/fpm.sock", DedicatedPoolSlug(username, phpVersion, isDefault, domainID))
	if len(p) >= 108 {
		return ""
	}
	return p
}
