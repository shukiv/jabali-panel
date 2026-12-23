package userops

import (
	"errors"
	"testing"
)

func TestCheckPasswordChars(t *testing.T) {
	for _, tc := range []struct {
		name, pw string
		bad      bool
	}{
		{"plain", "Passw0rd-long-12", false},
		{"colon and space", "pa ss:word 12", false},
		{"LF", "Passw0rd-long-12\nsecond", true},
		{"CR", "Passw0rd-long-12\rsecond", true},
		{"NUL", "Passw0rd-long-12\x00second", true},
	} {
		for fn, check := range map[string]func(string) error{"chars": CheckPasswordChars, "length": CheckPasswordLength} {
			err := check(tc.pw)
			if tc.bad != errors.Is(err, ErrPasswordInvalid) {
				t.Errorf("%s/%s: err = %v, want refused = %v", fn, tc.name, err, tc.bad)
			}
			if tc.bad != IsPasswordRejected(err) {
				t.Errorf("%s/%s: IsPasswordRejected = %v", fn, tc.name, IsPasswordRejected(err))
			}
		}
	}
}
