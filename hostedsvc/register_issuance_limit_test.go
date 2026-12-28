package hostedsvc

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestRegister_EmailHourlyIssuanceCapBoundsWrongGuesses(t *testing.T) {
	a, _, mailer := newTestAPI(t)
	h := a.Routes()
	const email = "hourly-cap@example.com"
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	a.Store.now = func() time.Time { return now }
	wrongCount := 0
	for codeNo := 0; codeNo < 2; codeNo++ {
		w, out := call(t, h, "/v1/register", "45.79.14.1", RegisterRequest{Email: email})
		if w.Code != http.StatusOK {
			t.Fatalf("register code %d: HTTP %d %v", codeNo+1, w.Code, out)
		}
		wrongCode := "999999"
		if mailer.codes[email] == wrongCode {
			wrongCode = "000000"
		}
		for attempt := 0; attempt < codeMaxAttempts; attempt++ {
			ip := fmt.Sprintf("45.79.15.%d", attempt+1)
			w, _ := call(t, h, "/v1/claim", ip, ClaimRequest{Email: email, Code: wrongCode})
			want := http.StatusForbidden
			if attempt == codeMaxAttempts-1 {
				want = http.StatusTooManyRequests
			}
			if w.Code != want {
				t.Fatalf("code %d wrong attempt %d: HTTP %d, want %d", codeNo+1, attempt+1, w.Code, want)
			}
			wrongCount++
		}
		if codeNo == 0 {
			now = now.Add(registerMinGap + time.Second)
		}
	}
	if wrongCount != 16 {
		t.Fatalf("wrong guesses in the hour = %d, want exactly 16", wrongCount)
	}
	w, out := call(t, h, "/v1/claim", "45.79.16.1", ClaimRequest{Email: email, Code: "000000"})
	if w.Code != http.StatusForbidden || out["error"] != "code_invalid" {
		t.Fatalf("seventeenth wrong guess: HTTP %d %v, want 403 code_invalid", w.Code, out)
	}
	if mailer.sent != 2 {
		t.Fatalf("sent codes = %d, want 2", mailer.sent)
	}
	now = now.Add(registerMinGap + time.Second)
	w, out = call(t, h, "/v1/register", "45.79.14.1", RegisterRequest{Email: email})
	if w.Code != http.StatusTooManyRequests || out["error"] != "rate_limited" {
		t.Fatalf("third code request: HTTP %d %v, want 429 rate_limited", w.Code, out)
	}
	if out["retry_after"] != float64(3478) {
		t.Fatalf("third code request retry_after = %v, want 3478 seconds", out["retry_after"])
	}
	if mailer.sent != 2 {
		t.Fatalf("refused code request sent mail, count = %d", mailer.sent)
	}
}
