package hostedsvc

import (
	"fmt"
	"net/http"
	"testing"
)

func TestClaim_CodeAttemptsAreScopedToSource(t *testing.T) {
	a, _, _ := newTestAPI(t)
	h := a.Routes()
	const email = "target@example.com"
	seedCode(t, a, email, "123456")
	for i := 0; i < 3; i++ {
		w, _ := call(t, h, "/v1/claim", "45.79.8.1", ClaimRequest{Email: email, Code: "000000"})
		if w.Code != http.StatusForbidden {
			t.Fatalf("source wrong code %d: HTTP %d, want 403", i, w.Code)
		}
	}
	w, out := call(t, h, "/v1/claim", "45.79.8.1", ClaimRequest{Email: email, Code: "123456"})
	if w.Code != http.StatusTooManyRequests || out["error"] != "code_attempts" {
		t.Fatalf("same source should be held: HTTP %d %v", w.Code, out)
	}
	w, _ = call(t, h, "/v1/claim", "45.79.8.2", ClaimRequest{Email: email, Code: "123456"})
	if w.Code != http.StatusOK {
		t.Fatalf("other source should succeed: HTTP %d %s", w.Code, w.Body.String())
	}
}

func TestClaim_TotalWrongCodesBurnPendingCode(t *testing.T) {
	a, _, _ := newTestAPI(t)
	const email = "distributed@example.com"
	seedCode(t, a, email, "123456")
	for i := 0; i < codeMaxAttempts; i++ {
		ip := fmt.Sprintf("45.79.10.%d", i+1)
		w, _ := call(t, a.Routes(), "/v1/claim", ip, ClaimRequest{Email: email, Code: "000000"})
		want := http.StatusForbidden
		if i == codeMaxAttempts-1 {
			want = http.StatusTooManyRequests
		}
		if w.Code != want {
			t.Fatalf("wrong attempt %d: HTTP %d, want %d", i+1, w.Code, want)
		}
	}
	var pending int
	if err := a.Store.db.QueryRow(`SELECT COUNT(*) FROM email_codes WHERE email = ?`, email).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("pending code remains after total cap: count=%d", pending)
	}
	w, _ := call(t, a.Routes(), "/v1/claim", "45.79.11.1", ClaimRequest{Email: email, Code: "123456"})
	if w.Code != http.StatusForbidden {
		t.Fatalf("exhausted code should be invalid, got HTTP %d", w.Code)
	}
}
