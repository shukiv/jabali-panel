package userops

import (
	"errors"
	"fmt"
	"strings"
)

// MaxPasswordBytes is bcrypt's input limit. The panel's password hash, which
// is also the hash handed to Kratos, is bcrypt, and bcrypt refuses a longer
// password outright.
const MaxPasswordBytes = 72

// ErrPasswordTooLong means the password is longer than MaxPasswordBytes. It is
// the caller's input, not a server fault, so callers map it to a 4xx.
var ErrPasswordTooLong = errors.New("userops: password too long")

// CheckPasswordLength refuses a password bcrypt cannot hash. The limit is in
// bytes, not characters: 30 characters of a 3-byte script are 90 bytes.
// Callers that change anything before hashing (the OS account, Kratos) check
// first, so a long password fails before any of it.
func CheckPasswordLength(password string) error {
	if err := CheckPasswordChars(password); err != nil {
		return err
	}
	if len(password) > MaxPasswordBytes {
		return fmt.Errorf("%w: at most %d bytes", ErrPasswordTooLong, MaxPasswordBytes)
	}
	return nil
}

// ErrPasswordInvalid means the password holds a CR, LF or NUL. It is the
// caller's input, so callers map it to a 4xx.
var ErrPasswordInvalid = errors.New("userops: password has a forbidden character")

// CheckPasswordChars refuses a password, or a password hash, with a line break
// or NUL: the host tools it reaches read one record per line.
func CheckPasswordChars(secret string) error {
	if strings.ContainsAny(secret, "\r\n\x00") {
		return fmt.Errorf("%w: password must not contain line breaks or NUL", ErrPasswordInvalid)
	}
	return nil
}

// IsPasswordRejected reports whether err is a refusal of the caller's password.
func IsPasswordRejected(err error) bool {
	return errors.Is(err, ErrPasswordTooLong) || errors.Is(err, ErrPasswordInvalid)
}
