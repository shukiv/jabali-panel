package agentwire

import (
	"regexp"
	"strings"
)

const (
	userSlicePrefix = "jabali-user-"
	userSliceSuffix = ".slice"
)

var userSliceNameRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// UserSliceName returns "jabali-user-<u>.slice" with every "-" in u written
// as `\x2d`. systemd reads a raw "-" in a slice name as nesting, so it is escaped.
func UserSliceName(username string) string {
	return userSlicePrefix + strings.ReplaceAll(username, "-", `\x2d`) + userSliceSuffix
}

// ParseUserSliceName is the inverse of UserSliceName. ok is false unless name
// has the prefix and suffix, the middle has no raw "-", only `\x2d` escapes
// occur, and the unescaped username matches the account username rule.
func ParseUserSliceName(name string) (username string, ok bool) {
	if !strings.HasPrefix(name, userSlicePrefix) || !strings.HasSuffix(name, userSliceSuffix) ||
		len(name) < len(userSlicePrefix)+len(userSliceSuffix) {
		return "", false
	}
	mid := name[len(userSlicePrefix) : len(name)-len(userSliceSuffix)]
	if strings.Contains(mid, "-") {
		return "", false
	}
	u := strings.ReplaceAll(mid, `\x2d`, "-")
	if strings.Contains(u, `\`) || !userSliceNameRE.MatchString(u) {
		return "", false
	}
	return u, true
}
