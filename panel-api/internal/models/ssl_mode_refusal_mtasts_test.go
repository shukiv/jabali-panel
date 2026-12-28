package models

import "testing"

// A switch to ssl_mode none is refused while the domain's MTA-STS site is on:
// that site is served with the domain's certificate.
func TestSSLModeProtectedRefusal_MTASTS(t *testing.T) {
	code, detail, refused := SSLModeProtectedRefusal(&Domain{MTASTSEnabled: true}, SSLModeNone)
	if !refused || code != "ssl_mode_none_mta_sts_on" || detail != "turn off MTA-STS first" {
		t.Fatalf("got (%q, %q, %v), want ssl_mode_none_mta_sts_on refusal", code, detail, refused)
	}
	if _, _, refused := SSLModeProtectedRefusal(&Domain{MTASTSEnabled: true}, SSLModeLE); refused {
		t.Fatal("a switch to le must stay allowed with MTA-STS on")
	}
	if _, _, refused := SSLModeProtectedRefusal(&Domain{}, SSLModeNone); refused {
		t.Fatal("a switch to none must stay allowed with MTA-STS off")
	}
}
