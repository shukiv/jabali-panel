package hostedsvc

import (
	"net/http"
	"testing"
)

func TestRegister_RefusesIPv6LikeClaim(t *testing.T) {
	a, _, _ := newTestAPI(t)
	w, out := call(t, a.Routes(), "/v1/register", "2a01:4f8:1:2::1", RegisterRequest{Email: "v6@example.com"})
	if w.Code != http.StatusUnprocessableEntity || out["error"] != "bad_source" {
		t.Fatalf("IPv6 register: HTTP %d %s, want 422 bad_source", w.Code, w.Body.String())
	}
}
