package middleware

import (
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/time/rate"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
)

// RateLimiterConfig describes two token-bucket tiers. Default applies to
// most routes; Strict is used for credential-sensitive endpoints (/auth/*).
//
// If Strict{Rate,Burst} are zero, calls to Strict() fall back to the
// default bucket so the caller doesn't have to guard against unconfigured
// tiers.
type RateLimiterConfig struct {
	DefaultRate  rate.Limit
	DefaultBurst int
	StrictRate   rate.Limit
	StrictBurst  int
	// KratosRate/KratosBurst gate the /.ory self-service credential POSTs
	// (login, recovery). Separate from Strict so a burst of authenticated
	// /auth/* strict-tier traffic can't starve the login bucket and vice versa.
	KratosRate  rate.Limit
	KratosBurst int
	// ScanRate/ScanBurst gate routes that walk the shared Redis keyspace for one
	// user (GH #2165, the tenant key browser), per user. Looser than Strict so
	// browsing and searching keys works, tighter than Default because every call
	// runs SCANs. Unset, ScanPerActor falls back to the Strict tier.
	ScanRate  rate.Limit
	ScanBurst int
	// SSORate/SSOBurst gate the routes that mint a one-time sign-in link
	// (phpMyAdmin, Adminer, webmail, app logins), per user. Every mint writes
	// a token row and the database consoles set up a temporary login, so a
	// user gets a few at once and then a steady trickle. Unset, SSOPerActor
	// falls back to the Strict tier.
	SSORate  rate.Limit
	SSOBurst int
	// StaticRate/StaticBurst gate GET and HEAD for the SPA's hashed build files
	// under /assets/, per client IP, in a bucket of their own. A cold load of
	// the panel fetches about a hundred chunks at once, and every user behind
	// one address (an office or VPN egress) shares the bucket, so the Default
	// tier's burst sent 429s for scripts and blanked the page. Unset, the
	// static bucket takes the Default tier's settings.
	StaticRate  rate.Limit
	StaticBurst int
}

// RateLimiter holds per-IP, per-tier token buckets and returns middleware
// functions that consume from them. Buckets are created lazily and can be
// reaped by Cleanup (intended to run periodically from a background goroutine).
type RateLimiter struct {
	cfg RateLimiterConfig

	mu      sync.Mutex
	buckets map[bucketKey]*entry
	// signedIn is when each address last signed in to each account through
	// KratosFlows, so that address keeps its way in while others use up the
	// account's budget.
	signedIn map[signInKey]time.Time
}

type bucketKey struct {
	ip   string
	tier tier
}

type tier int

const (
	tierDefault tier = iota
	tierStrict
	tierKratos
	tierScan
	tierSSO
	// tierKratosAccount keys the /.ory login and recovery POSTs on the
	// account they name, with twice the Kratos tier's settings.
	tierKratosAccount
	// tierMailboxPassword is the mailbox password page's per-address
	// budget (GH #2543): the Kratos tier's settings, in its own bucket.
	// tierMailboxPasswordAccount keys it on the mailbox, with twice the
	// Strict tier's.
	tierMailboxPassword
	tierMailboxPasswordAccount
	// tierStatic is GET/HEAD under /assets/ (see StaticRate).
	tierStatic
)

type entry struct {
	limiter *rate.Limiter
	seen    time.Time
}

// NewRateLimiter returns a ready limiter. Callers typically call this once
// at boot and reuse the same limiter across middleware registrations.
func NewRateLimiter(cfg RateLimiterConfig) *RateLimiter {
	return &RateLimiter{cfg: cfg, buckets: map[bucketKey]*entry{}, signedIn: map[signInKey]time.Time{}}
}

// Default returns a middleware enforcing the default-tier bucket per client IP.
// GET and HEAD under /assets/ use the static tier instead, so loading the
// SPA's build files neither hits the Default burst nor spends the API's budget.
func (l *RateLimiter) Default() gin.HandlerFunc {
	return func(c *gin.Context) {
		t := tierDefault
		if isStaticAsset(c.Request) {
			t = tierStatic
		}
		l.enforce(c, clientIP(c), t)
	}
}

func isStaticAsset(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasPrefix(r.URL.Path, "/assets/")
}

// Strict returns a middleware enforcing the strict-tier bucket per client IP.
// Applied to expensive/sensitive POST endpoints (e.g. user re-provision) to
// bound replay or burst-retry patterns. Kratos owns its own credential-endpoint
// rate limiting; /.ory/* is not fronted by this middleware.
func (l *RateLimiter) Strict() gin.HandlerFunc { return l.handler(tierStrict) }

// StrictPerActor enforces the strict tier keyed by the AUTHENTICATED user
// rather than the client IP. Some strict-tier routes trigger expensive host
// side effects (JAB-266: an FTP-account PATCH rewrites and reloads global
// sshd), and a per-IP budget multiplies under one session — an actor with N
// addresses gets N×the budget. Keying on the user id bounds the actor
// regardless of source IP. Falls back to the client IP when the request is
// unauthenticated (no claims), so the middleware is still safe if mounted
// before auth.
func (l *RateLimiter) StrictPerActor() gin.HandlerFunc { return l.perActor(tierStrict) }

// ScanPerActor enforces the scan tier keyed by the authenticated user, like
// StrictPerActor, in a bucket of its own (GH #2165).
func (l *RateLimiter) ScanPerActor() gin.HandlerFunc { return l.perActor(tierScan) }

// SSOPerActor enforces the SSO tier keyed by the authenticated user, like
// StrictPerActor, in a bucket of its own: one budget for every route that
// mints a one-time sign-in link.
func (l *RateLimiter) SSOPerActor() gin.HandlerFunc { return l.perActor(tierSSO) }

func (l *RateLimiter) perActor(t tier) gin.HandlerFunc {
	return func(c *gin.Context) {
		key := clientIP(c)
		if claims := ginctx.Claims(c); claims != nil && claims.UserID != "" {
			key = "user:" + claims.UserID
		}
		l.enforce(c, key, t)
	}
}

// KratosFlows rate-limits the unauthenticated credential POSTs proxied at
// /.ory (self-service login + recovery) per client IP, BEFORE they reach Kratos.
// Only POST submissions to those two flows are gated — flow-init GETs, CSRF
// token fetches, settings, and logout pass through untouched so legitimate
// login/recovery still works. Login and recovery share the tierKratos bucket
// but are logged distinctly. On a limit hit it emits a distinctive WARN line
// (marker=kratos_flow_rate_limited) carrying the same clientIP() the audit log
// + CrowdSec use, so a journalctl-sourced CrowdSec scenario can surface the
// attack in Security → CrowdSec.
//
// Past the per-address check, a POST that names an account (the login
// identifier, the recovery email) also spends that account's budget, twice an
// address's: guessing one account from many addresses is held to what two
// addresses may try, and one address at its own limit can't spend it all and
// lock the owner out. An address whose login to the account set a session
// keeps its way in past the account's budget (signedInFor), under its own
// per-address one, so the owner's usual address still signs in while
// several others use the budget up. Its WARN line has
// its own marker (kratos_account_rate_limited): the account's owner retrying
// while someone else guesses must not have the owner's address banned. The
// answer is the same 429 either way, whether the account exists or not.
func (l *RateLimiter) KratosFlows(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method != http.MethodPost {
			c.Next()
			return
		}
		p := c.Request.URL.Path
		var flow string
		switch {
		case strings.Contains(p, "/self-service/login"):
			flow = "login"
		case strings.Contains(p, "/self-service/recovery"):
			flow = "recovery"
		default:
			c.Next()
			return
		}
		ip := clientIP(c)
		if !l.limiterFor(ip, tierKratos).Allow() {
			c.Header("Retry-After", "60")
			if log != nil {
				log.Warn("kratos flow rate limited",
					"marker", "kratos_flow_rate_limited",
					"flow", flow, "client_ip", ip, "path", p)
			}
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "rate_limited"})
			return
		}
		acct, status, code := kratosAccountOf(c, flow)
		if status != 0 {
			c.AbortWithStatusJSON(status, gin.H{"error": code})
			return
		}
		if acct.key != "" && !l.hasSignedIn(acct.key, ip) && !l.limiterFor(acct.key, tierKratosAccount).Allow() {
			c.Header("Retry-After", "60")
			if log != nil {
				log.Warn("kratos account rate limited",
					"marker", "kratos_account_rate_limited",
					"flow", flow, "client_ip", ip, "account_hash", acct.logHash)
			}
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "rate_limited"})
			return
		}
		// Only a password login that brought no session signs in the
		// account the body names; noted once Kratos has set its session.
		broughtSession := bringsKratosSession(c.Request)
		c.Next()
		if flow == "login" && acct.byPassword && !broughtSession && setsKratosSession(c.Writer.Header()) {
			l.noteSignIn(acct.key, ip)
		}
	}
}

func (l *RateLimiter) handler(t tier) gin.HandlerFunc {
	return func(c *gin.Context) {
		l.enforce(c, clientIP(c), t)
	}
}

// enforce consumes one token from the (key, tier) bucket and either passes the
// request through or aborts it 429 with a Retry-After hint. key is the bucket
// identity — the client IP for the per-IP tiers, or a user-scoped string for
// StrictPerActor.
func (l *RateLimiter) enforce(c *gin.Context, key string, t tier) {
	lim := l.limiterFor(key, t)
	res := lim.Reserve()
	if !res.OK() {
		// Can only happen with a misconfigured limit (rate=0 and burst=0);
		// still refuse deterministically.
		c.Header("Retry-After", "60")
		c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "rate_limited"})
		return
	}
	if d := res.Delay(); d > 0 {
		// We don't sleep — we reject, advising the client when to retry.
		res.Cancel() // refund the reservation we didn't use
		retry := int(math.Ceil(d.Seconds()))
		if retry < 1 {
			retry = 1
		}
		c.Header("Retry-After", strconv.Itoa(retry))
		c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "rate_limited"})
		return
	}
	c.Next()
}

func (l *RateLimiter) limiterFor(ip string, t tier) *rate.Limiter {
	key := bucketKey{ip: ip, tier: t}

	l.mu.Lock()
	defer l.mu.Unlock()

	if e, ok := l.buckets[key]; ok {
		e.seen = time.Now()
		return e.limiter
	}
	r, b := l.tierSettings(t)
	lim := rate.NewLimiter(r, b)
	l.buckets[key] = &entry{limiter: lim, seen: time.Now()}
	return lim
}

func (l *RateLimiter) tierSettings(t tier) (rate.Limit, int) {
	if t == tierStatic {
		if l.cfg.StaticBurst > 0 {
			return l.cfg.StaticRate, l.cfg.StaticBurst
		}
		t = tierDefault
	}
	if t == tierSSO {
		if l.cfg.SSOBurst > 0 {
			return l.cfg.SSORate, l.cfg.SSOBurst
		}
		t = tierStrict
	}
	if t == tierKratosAccount {
		// Twice an address's budget: one address at its own limit can't
		// spend all of an account's, so it can't lock the owner out.
		r, b := l.tierSettings(tierKratos)
		return r * 2, b * 2
	}
	if t == tierMailboxPasswordAccount {
		r, b := l.tierSettings(tierStrict)
		return r * 2, b * 2
	}
	if t == tierMailboxPassword {
		t = tierKratos
	}
	if t == tierScan {
		if l.cfg.ScanBurst > 0 {
			return l.cfg.ScanRate, l.cfg.ScanBurst
		}
		t = tierStrict
	}
	if t == tierStrict && l.cfg.StrictBurst > 0 {
		return l.cfg.StrictRate, l.cfg.StrictBurst
	}
	if t == tierKratos && l.cfg.KratosBurst > 0 {
		return l.cfg.KratosRate, l.cfg.KratosBurst
	}
	return l.cfg.DefaultRate, l.cfg.DefaultBurst
}

// Cleanup removes per-IP entries that haven't been hit in idleFor. Callers
// typically run this in a goroutine with a time.Ticker. Safe to call
// concurrently with request handling.
func (l *RateLimiter) Cleanup(idleFor time.Duration) {
	cutoff := time.Now().Add(-idleFor)
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, e := range l.buckets {
		if e.seen.Before(cutoff) {
			delete(l.buckets, k)
		}
	}
	for k, at := range l.signedIn {
		if time.Since(at) >= signedInFor {
			delete(l.signedIn, k)
		}
	}
}
