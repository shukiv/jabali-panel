package hostedsvc

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"time"
)

// API glues the store, DNS backend, and mailer behind the six v1 endpoints.
// Wire shapes live in wire.go and are pinned by contract fixtures the
// panel-side client (phase 3) tests against.
type API struct {
	Store  *Store
	DNS    DNSBackend
	Mailer Mailer
	Log    *slog.Logger

	// ipMu serialises claim per source IP so two concurrent claims from one
	// NAT can't race the collision-suffix scan into the same label.
	ipMu sync.Mutex

	// registerLimiter bounds unauthenticated /v1/register calls per source
	// address. Lazily built so a zero-value API still works (tests, callers
	// that construct the struct directly). See iprate.go.
	registerLimiterOnce sync.Once
	registerLimiter     *ipRateLimiter

	// claimIPLimiter bounds /v1/claim calls per source address.
	claimLimitersOnce sync.Once
	claimIPLimiter    *ipRateLimiter
}

func (a *API) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/register", a.register)
	mux.HandleFunc("POST /v1/claim", a.claim)
	mux.HandleFunc("POST /v1/heartbeat", a.heartbeat)
	mux.HandleFunc("POST /v1/acme/present", a.acmePresent)
	mux.HandleFunc("POST /v1/acme/cleanup", a.acmeCleanup)
	mux.HandleFunc("POST /v1/release", a.release)
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, ErrorResponse{Error: code, Message: msg})
}

func decode[T any](w http.ResponseWriter, r *http.Request, into *T) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", "request body must be a JSON object")
		return false
	}
	return true
}

// maxEmailLen is the longest address SMTP can carry (RFC 5321 path limit).
const maxEmailLen = 254

func normEmail(raw string) (string, bool) {
	if len(raw) > maxEmailLen {
		return "", false
	}
	addr, err := mail.ParseAddress(strings.TrimSpace(raw))
	if err != nil || addr.Address != strings.TrimSpace(raw) {
		return "", false
	}
	return strings.ToLower(addr.Address), true
}

// register: mail a verification code to the address.
func (a *API) register(w http.ResponseWriter, r *http.Request) {
	var req RegisterRequest
	if !decode(w, r, &req) {
		return
	}
	email, ok := normEmail(req.Email)
	if !ok {
		writeErr(w, http.StatusUnprocessableEntity, "bad_email", "not a valid email address")
		return
	}
	ip := ClientIP(r)
	if ip == nil {
		writeErr(w, http.StatusBadRequest, "no_ip", "could not determine source address")
		return
	}
	if _, err := LabelFromIP(ip); err != nil {
		writeErr(w, http.StatusUnprocessableEntity, "bad_source", err.Error())
		return
	}
	// Per-source-IP cap. The per-email resend gap below stops a user
	// double-clicking; it does not stop someone mailing one victim every 60s
	// forever, or fanning out across millions of addresses using this
	// service's authenticated relay as a spam relay. Checked BEFORE minting a
	// code or touching the store so a bulk sender does no work here.
	if ip := ClientIP(r); ip != nil && !a.registerRateLimiter().allow(rateKey(ip)) {
		a.Log.Warn("register: per-IP cap reached", "ip", ip.String())
		writeRateLimited(w, "too many registrations from this address", a.registerRateLimiter().retryAfterSeconds(rateKey(ip)))
		return
	}
	code, err := NewCode()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "code generation failed")
		return
	}
	if err := a.Store.PutCode(email, code); err != nil {
		if errors.Is(err, ErrRateLimited) {
			var limitErr *rateLimitError
			retryAfter := 60
			if errors.As(err, &limitErr) {
				retryAfter = limitErr.retryAfterSeconds
			}
			writeRateLimited(w, "too many code requests for this email", retryAfter)
			return
		}
		a.Log.Error("register: store", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "try again later")
		return
	}
	if err := a.Mailer.SendCode(email, code); err != nil {
		a.Log.Error("register: send", "email", email, "err", err)
		writeErr(w, http.StatusBadGateway, "send_failed", "could not deliver the code — check the address")
		return
	}
	a.Store.Audit(email, "register", "code sent")
	writeJSON(w, http.StatusOK, RegisterResponse{Ok: true})
}

func writeRateLimited(w http.ResponseWriter, message string, retryAfter int) {
	writeJSON(w, http.StatusTooManyRequests, ErrorResponse{
		Error:      "rate_limited",
		Message:    message,
		RetryAfter: retryAfter,
	})
}

// claim: verify the code, derive the label from the OBSERVED source IP,
// create DNS, return the label + bearer token.
func (a *API) claim(w http.ResponseWriter, r *http.Request) {
	var req ClaimRequest
	if !decode(w, r, &req) {
		return
	}
	email, ok := normEmail(req.Email)
	if !ok {
		writeErr(w, http.StatusUnprocessableEntity, "bad_email", "not a valid email address")
		return
	}
	ip := ClientIP(r)
	if ip == nil {
		writeErr(w, http.StatusBadRequest, "no_ip", "could not determine source address")
		return
	}
	base, err := LabelFromIP(ip)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, "bad_source", err.Error())
		return
	}
	ipLimiter := a.claimRateLimiter()
	if !ipLimiter.allow(rateKey(ip)) {
		a.Log.Warn("claim: hourly cap reached", "ip", ip.String())
		writeErr(w, http.StatusTooManyRequests, "rate_limited",
			"too many attempts — try again later")
		return
	}
	if err := a.Store.ConsumeCode(email, ip.String(), req.Code); err != nil {
		switch {
		case errors.Is(err, ErrCodeAttempts), errors.Is(err, ErrCodeSourceAttempts):
			writeErr(w, http.StatusTooManyRequests, "code_attempts", "too many wrong codes — request a new one")
		case errors.Is(err, ErrCodeInvalid):
			writeErr(w, http.StatusForbidden, "code_invalid", "code wrong or expired")
		default:
			a.Log.Error("claim: consume", "err", err)
			writeErr(w, http.StatusInternalServerError, "internal", "try again later")
		}
		return
	}

	// The lock covers ONLY the check-then-act it exists for: the
	// collision-suffix scan and the row insert. Remote DNS calls used to sit
	// inside it, so every claim fleet-wide serialised behind the slowest
	// Cloudflare round-trip (two 15s-timeout calls), capping throughput at a
	// few claims a second and stalling all of them on a slow CF day.
	label, raw, reused, herr := a.reserveLabel(base, ip.String(), email)
	if herr != nil {
		writeErr(w, herr.status, herr.code, herr.msg)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := a.DNS.EnsureA(ctx, label, ip.String()); err != nil {
		// Roll the reservation back. Leaving it would orphan the row: the
		// caller never receives the token, so the label can never heartbeat
		// (invisible to the reaper — moved_at stays NULL) while still
		// consuming one of this IP's 26 collision suffixes and one slot in
		// the claimer's per-email cap. Sustained DNS errors would then
		// permanently exhaust an IP's label space and silently eat the
		// user's quota, needing manual DB cleanup.
		//
		// A reissued label keeps its row: it predates this claim and may
		// already have records published, and the next claim from the same
		// email and address picks it up again.
		if !reused {
			if derr := a.Store.DeleteLabel(label); derr != nil {
				a.Log.Error("claim: rollback failed — orphaned label row", "label", label, "err", derr)
			}
		}
		a.Log.Error("claim: dns", "label", label, "err", err)
		writeErr(w, http.StatusInternalServerError, "dns_failed", "could not publish the record — try again")
		return
	}
	// Wildcard A so mail.<label>/autoconfig.<label>/previews resolve to the
	// box too — lets the panel's existing HTTP-01 cert flow cover them with
	// no DNS-01 broker in v1. Best-effort: the apex hostname already works
	// if this lags; the reconciler-style heartbeat is not blocked on it.
	if err := a.DNS.EnsureWildcardA(ctx, label, ip.String()); err != nil {
		a.Log.Warn("claim: wildcard dns (non-fatal)", "label", label, "err", err)
	}
	if reused {
		a.Log.Info("label reissued", "label", label, "ip", ip.String())
	} else {
		a.Log.Info("label claimed", "label", label, "ip", ip.String())
	}
	writeJSON(w, http.StatusOK, ClaimResponse{Label: label, FQDN: FQDN(label), Token: raw})
}

// registerRateLimiter returns the lazily-built per-IP limiter for /v1/register.
func (a *API) registerRateLimiter() *ipRateLimiter {
	a.registerLimiterOnce.Do(func() {
		a.registerLimiter = newIPRateLimiter(registerIPHourlyCap, registerIPWindow)
	})
	return a.registerLimiter
}

// claimRateLimiter returns the lazily-built per-IP limiter for /v1/claim.
func (a *API) claimRateLimiter() *ipRateLimiter {
	a.claimLimitersOnce.Do(func() {
		a.claimIPLimiter = newIPRateLimiter(claimIPHourlyCap, time.Hour)
	})
	return a.claimIPLimiter
}

// httpErr is a handler-ready error: status + wire code + user-facing message.
type httpErr struct {
	status int
	code   string
	msg    string
}

// reserveLabel picks a free label for base and inserts its row, returning the
// label and the caller's raw token. Everything here is DB-only and runs under
// ipMu, which is what the check-then-act (LabelExists → CreateLabel) needs;
// remote DNS publishing happens afterwards, outside the lock.
//
// When this email already holds a label at this address that its box never
// put into use (Store.ReusableLabel), that label is reissued with a new token
// instead (reused = true): a claim retried after an unfinished setup gets the
// same name back rather than burning a collision suffix and a cap slot.
//
// On any failure nothing is left behind, so a caller can retry cleanly.
func (a *API) reserveLabel(base, ipv4, email string) (label, rawToken string, reused bool, herr *httpErr) {
	a.ipMu.Lock()
	defer a.ipMu.Unlock()

	raw, hash, err := NewToken()
	if err != nil {
		return "", "", false, &httpErr{http.StatusInternalServerError, "internal", "token generation failed"}
	}

	prev, err := a.Store.ReusableLabel(email, ipv4)
	switch {
	case err == nil:
		if err := a.Store.ReissueToken(prev, email, hash); err == nil {
			return prev, raw, true, nil
		} else if !errors.Is(err, ErrNotFound) {
			a.Log.Error("claim: reissue", "label", prev, "err", err)
			return "", "", false, &httpErr{http.StatusInternalServerError, "internal", "try again later"}
		}
		// Checked in between the lookup and the update: it is in use now,
		// so fall through to a fresh label.
	case !errors.Is(err, ErrNotFound):
		a.Log.Error("claim: reusable lookup", "err", err)
		return "", "", false, &httpErr{http.StatusInternalServerError, "internal", "try again later"}
	}

	label = base
	for n := 1; ; n++ {
		exists, err := a.Store.LabelExists(label)
		if err != nil {
			return "", "", false, &httpErr{http.StatusInternalServerError, "internal", "try again later"}
		}
		if !exists {
			break
		}
		if n > 25 {
			return "", "", false, &httpErr{http.StatusConflict, "label_space_exhausted", "too many hosts behind this IP"}
		}
		label = CollisionLabel(base, n)
	}

	if err := a.Store.CreateLabel(label, ipv4, email, hash); err != nil {
		if errors.Is(err, ErrEmailCap) {
			return "", "", false, &httpErr{http.StatusForbidden, "email_cap", "this email already holds the maximum number of hostnames"}
		}
		if errors.Is(err, ErrIPLabelCap) {
			return "", "", false, &httpErr{http.StatusTooManyRequests, "ip_label_limit", "this address has created the maximum number of hostnames in the last 30 days"}
		}
		a.Log.Error("claim: create", "err", err)
		return "", "", false, &httpErr{http.StatusInternalServerError, "internal", "try again later"}
	}
	return label, raw, false, nil
}

// byToken resolves the caller's label from the bearer token — the ONLY
// identity mechanism. No handler accepts a label parameter, which makes
// "a token may only act on its own label" true by construction.
func (a *API) byToken(w http.ResponseWriter, r *http.Request, token string) *Label {
	if token == "" {
		writeErr(w, http.StatusUnauthorized, "no_token", "token required")
		return nil
	}
	l, err := a.Store.LabelByToken(token)
	switch {
	case errors.Is(err, ErrNotFound):
		writeErr(w, http.StatusUnauthorized, "bad_token", "unknown token")
		return nil
	case errors.Is(err, ErrLabelRevoked):
		writeErr(w, http.StatusForbidden, "revoked", "this hostname was revoked")
		return nil
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal", "try again later")
		return nil
	}
	return l
}

func (a *API) heartbeat(w http.ResponseWriter, r *http.Request) {
	var req TokenRequest
	if !decode(w, r, &req) {
		return
	}
	l := a.byToken(w, r, req.Token)
	if l == nil {
		return
	}
	_ = a.Store.TouchLabel(l.Label)
	resp := HeartbeatResponse{Ok: true}
	if ip := ClientIP(r); ip != nil {
		if cur, err := LabelFromIP(ip); err == nil {
			if cur != l.IPv4Label() {
				// The box moved. It should re-claim from the new address; the
				// old label lives for reclaimAfterMove so certs don't die
				// mid-move. Stamp moved_at now (once) to start that clock —
				// the reaper reclaims the orphaned record once it elapses.
				resp.IPMoved = true
				if err := a.Store.MarkMoved(l.Label); err != nil {
					// Not best-effort like TouchLabel: a silent failure here
					// means the clock never starts and the record never gets
					// reclaimed — surface it.
					a.Log.Error("heartbeat: mark moved", "label", l.Label, "err", err)
				}
			} else if err := a.Store.ClearMoved(l.Label); err != nil {
				// Source IP matches again — cancel any pending reclaim from a
				// transient egress change.
				a.Log.Error("heartbeat: clear moved", "label", l.Label, "err", err)
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *API) acmePresent(w http.ResponseWriter, r *http.Request) {
	var req AcmePresentRequest
	if !decode(w, r, &req) {
		return
	}
	l := a.byToken(w, r, req.Token)
	if l == nil {
		return
	}
	if len(req.TXT) == 0 || len(req.TXT) > 255 {
		writeErr(w, http.StatusUnprocessableEntity, "bad_txt", "txt must be 1-255 bytes")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := a.DNS.SetChallenge(ctx, l.Label, req.TXT); err != nil {
		a.Log.Error("acme present: dns", "label", l.Label, "err", err)
		writeErr(w, http.StatusInternalServerError, "dns_failed", "could not publish the challenge")
		return
	}
	// A box issuing its cert is a box in use: mark it checked in so a later
	// claim never reissues this label away from it.
	_ = a.Store.TouchLabel(l.Label)
	writeJSON(w, http.StatusOK, OkResponse{Ok: true})
}

func (a *API) acmeCleanup(w http.ResponseWriter, r *http.Request) {
	var req TokenRequest
	if !decode(w, r, &req) {
		return
	}
	l := a.byToken(w, r, req.Token)
	if l == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := a.DNS.ClearChallenge(ctx, l.Label); err != nil {
		a.Log.Error("acme cleanup: dns", "label", l.Label, "err", err)
	}
	writeJSON(w, http.StatusOK, OkResponse{Ok: true})
}

func (a *API) release(w http.ResponseWriter, r *http.Request) {
	var req TokenRequest
	if !decode(w, r, &req) {
		return
	}
	l := a.byToken(w, r, req.Token)
	if l == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := a.DNS.RemoveLabel(ctx, l.Label); err != nil {
		a.Log.Error("release: dns", "label", l.Label, "err", err)
		writeErr(w, http.StatusInternalServerError, "dns_failed", "could not remove the hostname records — retry release")
		return
	}
	if err := a.Store.RevokeLabel(l.Label, l.Email); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "try again later")
		return
	}
	writeJSON(w, http.StatusOK, OkResponse{Ok: true})
}

// IPv4Label is the dash form of the label's bound address (collision
// suffixes excluded), used to detect IP moves in heartbeat.
func (l *Label) IPv4Label() string {
	return strings.ReplaceAll(l.IPv4, ".", "-")
}
