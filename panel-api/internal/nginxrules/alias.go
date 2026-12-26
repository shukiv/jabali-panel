package nginxrules

import (
	"fmt"
	"strings"
)

// aliasUnsafeChars are the characters an alias target may never contain: each
// would end the directive (;), open or close a block ({ }), start a comment (#)
// or a variable ($), quote the value (" ' \), or split it (space, tab). It is the
// same set the agent refuses in document roots (docRootUnsafeChars).
const aliasUnsafeChars = ";{}#$\"'\\ \t"

// ValidAliasTarget reports why target cannot be written after an nginx `alias`
// directive. A valid target is an absolute path under /home/ with no "..", no
// control characters and none of aliasUnsafeChars.
func ValidAliasTarget(target string) error {
	if !strings.HasPrefix(target, "/home/") {
		return fmt.Errorf("must be an absolute path under /home/")
	}
	if strings.Contains(target, "..") {
		return fmt.Errorf("must not contain ..")
	}
	for _, r := range target {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("must not contain control characters")
		}
		if strings.ContainsRune(aliasUnsafeChars, r) {
			return fmt.Errorf("must not contain spaces, quotes, $, #, \\, ; or braces")
		}
	}
	return nil
}
