// Package emailaddr holds the one rule for "a fully qualified email address"
// (user@domain.tld). Let's Encrypt refuses a contact address whose domain has
// no dot and a real TLD, so every place that stores or forwards an address for
// ACME (and the admin address) shares this check (GH #2942).
package emailaddr

import (
	"fmt"
	"regexp"
)

// fullyQualified: a local part, "@", dotted labels and a TLD of 2+ letters or a
// punycode (xn--) IDN TLD.
var fullyQualified = regexp.MustCompile(`^[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.(?:[a-zA-Z]{2,}|[xX][nN]--[a-zA-Z0-9-]{1,59})$`)

// FullyQualified reports whether s is a user@domain.tld address.
func FullyQualified(s string) bool { return fullyQualified.MatchString(s) }

// NotFullyQualifiedError is the message shown where an address that is not
// fully qualified reaches the panel certificate path.
func NotFullyQualifiedError(email string) error {
	return fmt.Errorf("the admin email %q is not a fully qualified address (user@domain.tld); set a real one in Server Settings → General", email)
}
