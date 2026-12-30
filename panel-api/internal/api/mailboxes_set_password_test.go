package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/time/rate"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// setPwRepo records the hash a password change stores.
type setPwRepo struct {
	saMailboxRepo
	hash   string
	writes int
}

func (r *setPwRepo) UpdatePasswordHashAndEnc(_ context.Context, _ string, hash string, _ []byte) error {
	r.hash = hash
	r.writes++
	return nil
}

type setPwAudit struct {
	mu     sync.Mutex
	events []*models.AuditEvent
}

func (a *setPwAudit) Record(e *models.AuditEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, e)
}

type setPwEnv struct {
	r     *gin.Engine
	repo  *setPwRepo
	audit *setPwAudit
}

func newSetPwEnv(userID string, limit gin.HandlerFunc) *setPwEnv {
	mb := &models.Mailbox{ID: "mb1", DomainID: "dom1", LocalPart: "alice", EmailCached: "alice@x.test"}
	repo := &setPwRepo{saMailboxRepo: saMailboxRepo{
		byID:    map[string]*models.Mailbox{"mb1": mb},
		byEmail: map[string]*models.Mailbox{"alice@x.test": mb},
	}}
	rec := &setPwAudit{}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: userID})
		c.Next()
	}, middleware.AuditRecord(rec))
	RegisterMailboxRoutes(r.Group(""), MailboxHandlerConfig{
		Mailboxes:       repo,
		Domains:         &saDomainRepo{byID: map[string]*models.Domain{"dom1": {ID: "dom1", Name: "x.test", UserID: "u1"}}},
		StrictRateLimit: limit,
	})
	return &setPwEnv{r: r, repo: repo, audit: rec}
}

func (e *setPwEnv) post(body []byte, remote string) (int, map[string]any, string) {
	req := httptest.NewRequest(http.MethodPost, "/mailboxes/mb1/rotate-password", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if remote != "" {
		req.RemoteAddr = remote
	}
	w := httptest.NewRecorder()
	e.r.ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out, w.Body.String()
}

func setPwJSON(pw string) []byte {
	b, _ := json.Marshal(map[string]string{"new_password": pw})
	return b
}

// A typed password is stored (hash matches) and never sent back.
func TestMailboxRotate_TypedPasswordStoredNotReturned(t *testing.T) {
	e := newSetPwEnv("u1", nil)
	pw := "Typed-pass-é-42"
	code, body, raw := e.post(setPwJSON(pw), "")
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, raw)
	}
	if p, _ := body["password"].(string); p != "" {
		t.Fatalf("response carries a password: %q", p)
	}
	if strings.Contains(raw, pw) {
		t.Fatal("response body holds the typed password")
	}
	if bcrypt.CompareHashAndPassword([]byte(e.repo.hash), []byte(pw)) != nil {
		t.Fatal("stored hash does not match the typed password")
	}
}

// Rejected values change nothing and answer 422 weak_password.
func TestMailboxRotate_RejectedPasswordsAre422AndUnchanged(t *testing.T) {
	for name, pw := range map[string]string{
		"seven characters": "abc1234",
		"73 bytes":         strings.Repeat("x", 73),
		"newline inside":   "abcd\nefgh",
		"nul inside":       "abcd\x00efgh",
		"delete char":      "abcd\x7fefgh",
	} {
		e := newSetPwEnv("u1", nil)
		// Invalid UTF-8 cannot arrive over JSON (the decoder turns it into U+FFFD);
		// it is covered at the mailboxops layer.
		raw := []byte(`{"new_password":"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\x00", `\u0000`).Replace(pw) + `"}`)
		code, body, _ := e.post(raw, "")
		if code != http.StatusUnprocessableEntity || body["error"] != "weak_password" {
			t.Errorf("%s: status %d body %v, want 422 weak_password", name, code, body)
		}
		if e.repo.writes != 0 {
			t.Errorf("%s: the rejected password was written", name)
		}
	}
}

// A body that does not bind is the caller's mistake: 400, nothing changed.
func TestMailboxRotate_BadBodyIs400AndUnchanged(t *testing.T) {
	for name, raw := range map[string]string{
		"malformed json": `{"new_password":`,
		"number":         `{"new_password": 123}`,
	} {
		e := newSetPwEnv("u1", nil)
		code, body, _ := e.post([]byte(raw), "")
		if code != http.StatusBadRequest || body["error"] != "invalid_request" {
			t.Errorf("%s: status %d body %v, want 400 invalid_request", name, code, body)
		}
		if e.repo.writes != 0 {
			t.Errorf("%s: a password was written", name)
		}
	}
}

// An empty body still generates a password, shown once.
func TestMailboxRotate_EmptyBodyGenerates(t *testing.T) {
	e := newSetPwEnv("u1", nil)
	code, body, raw := e.post(nil, "")
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, raw)
	}
	p, _ := body["password"].(string)
	if p == "" || bcrypt.CompareHashAndPassword([]byte(e.repo.hash), []byte(p)) != nil {
		t.Fatalf("no generated password that matches the stored hash: %v", body)
	}
}

// Another account's mailbox looks like it does not exist.
func TestMailboxRotate_OtherTenantIs404(t *testing.T) {
	e := newSetPwEnv("someone-else", nil)
	code, _, _ := e.post(setPwJSON("Typed-pass-42"), "")
	if code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", code)
	}
	if e.repo.writes != 0 {
		t.Fatal("another account's mailbox password was written")
	}
}

type setPwLogCapture struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *setPwLogCapture) Enabled(context.Context, slog.Level) bool { return true }
func (l *setPwLogCapture) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(&l.buf, "%s", r.Message)
	r.Attrs(func(a slog.Attr) bool { fmt.Fprintf(&l.buf, " %s=%v", a.Key, a.Value); return true })
	l.buf.WriteString("\n")
	return nil
}
func (l *setPwLogCapture) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *setPwLogCapture) WithGroup(string) slog.Handler      { return l }

// The typed password reaches no log line and no audit entry, on success or
// on a rejected value.
func TestMailboxRotate_TypedPasswordNotLoggedOrAudited(t *testing.T) {
	capture := &setPwLogCapture{}
	prev := slog.Default()
	slog.SetDefault(slog.New(capture))
	t.Cleanup(func() { slog.SetDefault(prev) })

	e := newSetPwEnv("u1", nil)
	ok := "Distinct-ok-pw-7731"
	weak := "Wk7731"
	e.post(setPwJSON(ok), "")
	e.post(setPwJSON(weak), "")
	e.post([]byte(`{"new_password":`+`"Mal-7731`), "")

	logs := capture.buf.String()
	audits, _ := json.Marshal(e.audit.events)
	if len(e.audit.events) == 0 {
		t.Fatal("no audit entry recorded: the check proves nothing")
	}
	for _, secret := range []string{ok, weak, "Mal-7731"} {
		if strings.Contains(logs, secret) {
			t.Errorf("log output holds %q: %s", secret, logs)
		}
		if strings.Contains(string(audits), secret) {
			t.Errorf("audit entries hold %q: %s", secret, audits)
		}
	}
}

// One user over two client addresses shares one budget.
func TestMailboxRotate_RateLimitIsPerUserNotPerAddress(t *testing.T) {
	rl := middleware.NewRateLimiter(middleware.RateLimiterConfig{StrictRate: rate.Limit(0.0001), StrictBurst: 1})
	e := newSetPwEnv("u1", rl.StrictPerActor())
	if code, _, raw := e.post(setPwJSON("Typed-pass-42"), "192.0.2.1:1111"); code != http.StatusOK {
		t.Fatalf("first call: status %d: %s", code, raw)
	}
	if code, _, _ := e.post(setPwJSON("Typed-pass-43"), "198.51.100.9:2222"); code != http.StatusTooManyRequests {
		t.Fatalf("second call from another address: status %d, want 429", code)
	}
}
