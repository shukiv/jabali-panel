// Package nginxalias shares folder checks between the panel and system restore.
package nginxalias

import (
	"path"
	"strings"
)

// IsAliasRule reports whether nginx serves the target as a folder.
func IsAliasRule(t string) bool {
	return t == "static_alias" || t == "media_alias"
}

// PathUnder compares cleaned paths at segment boundaries. An unknown home matches nothing.
func PathUnder(p, dir string) bool {
	if dir == "" {
		return false
	}
	p, dir = path.Clean(p), path.Clean(dir)
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}
