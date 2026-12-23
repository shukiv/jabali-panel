package ftpops

import (
	"errors"
	"strings"
	"testing"
)

func TestValidatePassword_RefusesLineBreaksAndNUL(t *testing.T) {
	for _, tc := range []struct {
		name, pw string
		bad      bool
	}{
		{"plain", "Passw0rd-long-12", false},
		{"colon and space", "pa ss:word 123", false},
		{"LF", "Passw0rd-long-12\nsecond", true},
		{"CR", "Passw0rd-long-12\rsecond", true},
		{"NUL", "Passw0rd-long-12\x00second", true},
	} {
		err := ValidatePassword(tc.pw)
		var ve *ValidationError
		if tc.bad {
			if !errors.As(err, &ve) || !errors.Is(err, ErrWeakPassword) || !strings.Contains(err.Error(), "line breaks or NUL") {
				t.Errorf("%s: err = %v, want a weak-password refusal", tc.name, err)
			}
		} else if err != nil {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
}
