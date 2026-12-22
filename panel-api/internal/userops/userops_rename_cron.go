package userops

import "strings"

func rewriteHomePrefix(cmd, oldUser, newUser string) string {
	prefix := "/home/" + oldUser
	replacement := "/home/" + newUser

	isPathChar := func(c byte) bool {
		return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '/' || c == '-'
	}

	isUsernameChar := func(c byte) bool {
		return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
	}

	var buf strings.Builder
	pos := 0
	for {
		idx := strings.Index(cmd[pos:], prefix)
		if idx < 0 {
			buf.WriteString(cmd[pos:])
			break
		}
		absIdx := pos + idx
		afterIdx := absIdx + len(prefix)

		beforeOK := absIdx == 0 || !isPathChar(cmd[absIdx-1])
		afterOK := afterIdx >= len(cmd) || cmd[afterIdx] == '/' || !isUsernameChar(cmd[afterIdx])

		if beforeOK && afterOK {
			buf.WriteString(cmd[pos:absIdx])
			buf.WriteString(replacement)
			pos = afterIdx
		} else {
			buf.WriteString(cmd[pos:afterIdx])
			pos = afterIdx
		}
	}
	return buf.String()
}
