package app

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"log/slog"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/settingsops"
)

type aliasAuthorityKey struct{}

// kratosSettingsCache avoids a settings database read for every /.ory request.
type kratosSettingsCache struct {
	mu       sync.RWMutex
	repo     repository.ServerSettingsRepository
	settings *models.ServerSettings
	fetched  time.Time
	loaded   bool
	readErr  error
	ttl      time.Duration
}

func (c *kratosSettingsCache) get(ctx context.Context) (*models.ServerSettings, error) {
	now := time.Now()
	c.mu.RLock()
	if c.loaded && now.Sub(c.fetched) < c.ttl {
		s, err := c.settings, c.readErr
		c.mu.RUnlock()
		return s, err
	}
	c.mu.RUnlock()
	if c.repo == nil {
		return nil, nil
	}
	s, err := c.repo.Get(ctx)
	if err == nil && s == nil {
		err = fmt.Errorf("server settings are unavailable")
	}
	c.mu.Lock()
	c.settings, c.readErr, c.fetched, c.loaded = s, err, now, true
	c.mu.Unlock()
	return s, err
}

// requestAliasAuthority accepts only a listed name and builds authority from that entry.
func requestAliasAuthority(host string, settings *models.ServerSettings) (string, bool) {
	if settings == nil {
		return "", false
	}
	lower := strings.ToLower(host)
	hostname, port := lower, ""
	if strings.Contains(lower, ":") {
		var err error
		hostname, port, err = net.SplitHostPort(lower)
		if err != nil || hostname == "" || port == "" {
			return "", false
		}
		for _, r := range port {
			if r < '0' || r > '9' {
				return "", false
			}
		}
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 {
			return "", false
		}
	}
	if strings.EqualFold(hostname, settings.Hostname) {
		return "", false
	}
	for _, name := range settingsops.ParsePanelExtraHostnames(settings.PanelExtraHostnames) {
		if hostname == name {
			authority := name
			if port != "" {
				authority += ":" + port
			}
			return authority, true
		}
	}
	return "", false
}

// RegisterKratosProxy wires a same-origin reverse proxy at /.ory/* that
// forwards to the Kratos public HTTP API (cfg.Auth.Kratos.PublicURL).
//
// Why this exists: panel-api binds :8443 directly and serves the SPA from
// that port. The browser issues axios.get("/.ory/self-service/login/browser")
// as a relative URL, which resolves to https://<host>:8443/.ory/... On that
// port there is no nginx in front, so without this proxy the path falls
// through NoRoute and the SPA static handler returns index.html — axios then
// tries to JSON-parse the HTML and `flow.ui` ends up undefined, crashing
// the login page with "e.ui is undefined" before the user can even type.
//
// The proxy is same-origin on purpose: Kratos sets cookies (csrf_token,
// ory_kratos_session) with the host-only default — those cookies travel
// on any port of the panel hostname, so we don't need to stamp Domain.
// Path is preserved as-is (Kratos expects `/self-service/login/browser`,
// so we strip the `/.ory` prefix on the way through).
//
// upstream is either a complete HTTP/HTTPS URL (http://127.0.0.1:4433) OR
// the M25-style unix-socket form (unix:/run/jabali-kratos/public.sock).
// kratosclient.NewReverseProxyTransport handles the rewrite either way:
// for unix URLs it returns a synthetic http://<host> URL that drives the
// reverse-proxy's Director correctly, plus a Transport whose DialContext
// dials the configured socket. For HTTP/HTTPS URLs it returns the input
// unchanged plus a fresh default transport. Returns an error only if
// upstream is unparseable — panics stay out of the web request path.
//
// Extra hostnames (`server_settings.panel_extra_hostnames`) let Kratos
// redirects to the main hostname be rewritten to the listed name the request
// came in on. Rewriting is allowlist-only and never uses the raw Host header;
// settings are read through a 5 s cache.
func RegisterKratosProxy(r *gin.Engine, upstream string, rl *middleware.RateLimiter, log *slog.Logger, settings repository.ServerSettingsRepository) error {
	rewritten, transport, err := kratosclient.NewReverseProxyTransport(upstream)
	if err != nil {
		return err
	}
	target, err := url.Parse(rewritten)
	if err != nil {
		return err
	}
	// httputil.NewSingleHostReverseProxy handles scheme/host/port rewriting
	// and copies request/response headers. We layer a Director wrapper on
	// top so we can trim the `/.ory` prefix from the path — without this,
	// Kratos would see /.ory/self-service/login/browser and 404.
	proxy := httputil.NewSingleHostReverseProxy(target)
	// Override the default transport so unix-socket upstreams actually dial
	// their socket instead of attempting a TCP connect to the synthetic host.
	proxy.Transport = transport
	origDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		origDirector(req)
		req.URL.Path = strings.TrimPrefix(req.URL.Path, "/.ory")
		if req.URL.Path == "" {
			req.URL.Path = "/"
		}
		// Force Host to the upstream so nginx-less setups don't confuse
		// Kratos about which vhost is talking to it. NewSingleHostReverseProxy
		// already sets req.URL.Host but not req.Host when the caller's Host
		// header differs from target.
		req.Host = target.Host
	}
	cache := &kratosSettingsCache{repo: settings, ttl: 5 * time.Second}
	// ModifyResponse rewrites only main-host absolute redirects for allowlisted requests.
	proxy.ModifyResponse = func(resp *http.Response) error {
		alias, ok := resp.Request.Context().Value(aliasAuthorityKey{}).(string)
		if !ok || alias == "" {
			return nil
		}
		location := resp.Header.Get("Location")
		if location == "" {
			return nil
		}
		u, err := url.Parse(location)
		if err != nil || !u.IsAbs() || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Hostname(), settingsHostname(resp.Request.Context())) {
			return nil
		}
		u.Scheme = "https"
		u.Host = alias
		resp.Header.Set("Location", u.String())
		resp.Header.Add("Vary", "Host")
		return nil
	}
	// Any method; Kratos endpoints include GET (flow init), POST (submit),
	// and DELETE (logout). Gin's Any() is the idiomatic wildcard.
	// JAB-4: rate-limit the credential POSTs (login/recovery) per client IP
	// BEFORE the proxy forwards to Kratos. Flow-init GETs + CSRF pass through.
	r.Any("/.ory/*proxyPath", rl.KratosFlows(log), func(c *gin.Context) {
		if settings != nil {
			s, err := cache.get(c.Request.Context())
			if err == nil {
				if authority, ok := requestAliasAuthority(c.Request.Host, s); ok {
					ctx := context.WithValue(c.Request.Context(), aliasAuthorityKey{}, authority)
					ctx = context.WithValue(ctx, mainHostnameKey{}, strings.ToLower(s.Hostname))
					c.Request = c.Request.WithContext(ctx)
				}
			}
		}
		proxy.ServeHTTP(c.Writer, c.Request)
	})
	return nil
}

type mainHostnameKey struct{}

func settingsHostname(ctx context.Context) string {
	v, _ := ctx.Value(mainHostnameKey{}).(string)
	return v
}
