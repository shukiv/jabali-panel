// Package textcut provides byte-limited truncation for human-readable text.
package textcut

import (
	"strings"
	"unicode/utf8"
)

// Bytes returns s unchanged when it fits within max bytes. Otherwise it returns
// the longest prefix within max bytes that ends at a rune boundary, with any
// invalid UTF-8 bytes removed.
func Bytes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return strings.ToValidUTF8(s, "")
	}

	end := 0
	for end < len(s) {
		_, size := utf8.DecodeRuneInString(s[end:])
		if end+size > max {
			break
		}
		end += size
	}
	return strings.ToValidUTF8(s[:end], "")
}
