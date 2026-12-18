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

// RegisterKratosProxy wires a same-origin reverse proxy at /.ory/*.
func RegisterKratosProxy(r *gin.Engine, upstream string, rl *middleware.RateLimiter, log *slog.Logger, settings repository.ServerSettingsRepository) error {
	rewritten, transport, err := kratosclient.NewReverseProxyTransport(upstream)
	if err != nil {
		return err
	}
	target, err := url.Parse(rewritten)
	if err != nil {
		return err
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport
	origDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		origDirector(req)
		req.URL.Path = strings.TrimPrefix(req.URL.Path, "/.ory")
		if req.URL.Path == "" {
			req.URL.Path = "/"
		}
		req.Host = target.Host
	}
	cache := &kratosSettingsCache{repo: settings, ttl: 5 * time.Second}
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
