package agentwire

import (
	"regexp"
	"strings"
)

// accountUsernameRE must match usernameRe in panel-api/internal/userops/userops.go.
var accountUsernameRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// DedicatedSlugSuffixPattern is the "-s<ULID>" tail of a dedicated per-site PHP
// master slug: "-s" and 26 lowercase Crockford base32 chars. The agent's slug
// grammars are built from it, so they cannot drift from ReservedPoolSuffix.
const DedicatedSlugSuffixPattern = `-s[0-9a-hjkmnp-tv-z]{26}`

var reservedPoolSuffixRE = regexp.MustCompile(DedicatedSlugSuffixPattern + `$`)

// ReservedPoolSuffix reports whether name ends like a dedicated PHP master slug.
// A new account must not be named so: its name would parse as another account's
// dedicated pool. It is checked at creation and rename only, never added to
// IsAccountUsername, which must keep accepting accounts that already exist.
func ReservedPoolSuffix(name string) bool { return reservedPoolSuffixRE.MatchString(name) }

var poolVersionRE = regexp.MustCompile(`^\d+\.\d+$`)

// IsAccountUsername reports whether s is a valid account username.
func IsAccountUsername(s string) bool { return accountUsernameRE.MatchString(s) }

// IsPoolSlug reports whether s is a PHP pool slug: an account username, or a
// username followed by "-php" and an "X.Y" version.
func IsPoolSlug(s string) bool {
	if IsAccountUsername(s) {
		return true
	}
	for i := 0; i+len("-php") <= len(s); i++ {
		if s[i:i+4] == "-php" && IsAccountUsername(s[:i]) && poolVersionRE.MatchString(s[i+4:]) {
			return true
		}
	}
	return false
}

// PoolSlugOwnedBy reports whether slug is user's default pool ("<user>") or one
// of its versioned pools ("<user>-php<X.Y>"). A longer username that merely
// starts with user ("a-php-x" for user "a") is not owned.
func PoolSlugOwnedBy(slug, user string) bool {
	if user == "" {
		return false
	}
	if slug == user {
		return true
	}
	_, ok := PoolSlugVersion(slug, user)
	return ok
}

// PoolSlugVersion returns the "X.Y" version of user's versioned pool slug.
// ok is false for any other slug, including user's default pool.
func PoolSlugVersion(slug, user string) (version string, ok bool) {
	rest, ok := strings.CutPrefix(slug, user+"-php")
	if !ok || user == "" || !poolVersionRE.MatchString(rest) {
		return "", false
	}
	return rest, true
}
