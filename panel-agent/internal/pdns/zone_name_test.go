package pdns

import (
	"strings"
	"testing"
)

func TestValidateZoneName(t *testing.T) {
	for _, name := range []string{"", "-x.com", "a.com$", "a.com *", "*", "a..com", "a.com.", "a/b.com", "a.com\nb.com", "single", "K.example", strings.Repeat("a", 254)} {
		if err := ValidateZoneName(name); err == nil {
			t.Errorf("ValidateZoneName(%q) accepted", name)
		}
	}
	for _, name := range []string{"example.com", "Example.COM", "xn--bcher-kva.example", "1.168.192.in-addr.arpa"} {
		if err := ValidateZoneName(name); err != nil {
			t.Errorf("ValidateZoneName(%q) = %v", name, err)
		}
	}
}
