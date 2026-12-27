package hostedsvc

import (
	"fmt"
	"net/http"
	"testing"
)

func TestClaim_IPLabelWindowExcludesReusableClaims(t *testing.T) {
	a, _, mailer := newTestAPI(t)
	h := a.Routes()
	const source = "45.79.12.4"
	first, firstToken := registerAndClaim(t, a, mailer, "reuse-limit@example.com", source)
	for i := 0; i < 3; i++ {
		registerAndClaim(t, a, mailer, fmt.Sprintf("other-%d@example.com", i), source)
	}
	if err := a.Store.PutCode("fifth@example.com", "111111"); err != nil {
		t.Fatal(err)
	}
	w, out := call(t, h, "/v1/claim", source, ClaimRequest{Email: "fifth@example.com", Code: "111111"})
	if w.Code != http.StatusTooManyRequests || out["error"] != "ip_label_limit" {
		t.Fatalf("fifth label: HTTP %d %v, want 429 ip_label_limit", w.Code, out)
	}
	if _, err := a.Store.db.Exec(`DELETE FROM email_code_issue_limits WHERE email = ?`, "reuse-limit@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.PutCode("reuse-limit@example.com", "222222"); err != nil {
		t.Fatal(err)
	}
	w, out = call(t, h, "/v1/claim", source, ClaimRequest{Email: "reuse-limit@example.com", Code: "222222"})
	if w.Code != http.StatusOK || out["label"] != first || out["token"] == firstToken {
		t.Fatalf("reused claim at cap: HTTP %d %v", w.Code, out)
	}
}
