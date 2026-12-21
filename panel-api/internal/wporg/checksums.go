// Package wporg fetches the checksums WordPress.org publishes for core
// releases and plugins, for the WordPress file integrity check. The agent
// opens no outbound HTTPS (ADR-0050), so panel-api fetches them and passes
// them on.
//
// The version, locale and slug come from files in a customer's site, so they
// are checked against strict patterns before they go into a URL. Requests go
// to two fixed hosts, follow no redirect and are size-capped.
package wporg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sync"
	"time"
)

// ErrNotFound: WordPress.org publishes no checksums for that release.
var ErrNotFound = errors.New("wporg: no checksums published")

var (
	versionRe = regexp.MustCompile(`^[0-9]{1,4}(\.[0-9]{1,4}){0,3}([-.][A-Za-z0-9]{1,20}){0,2}$`)
	localeRe  = regexp.MustCompile(`^[a-z]{2,3}(_[A-Z]{2})?(_[a-z0-9]{1,12})?$`)
	slugRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,199}$`)
	md5Re     = regexp.MustCompile(`^[0-9a-f]{32}$`)
	sha256Re  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

const (
	maxCoreBytes   = 8 << 20
	maxPluginBytes = 16 << 20
	maxCached      = 256
)

// Client fetches and caches checksums. The zero value is not usable: use New.
type Client struct {
	HTTP        *http.Client
	CoreBase    string // the core checksums endpoint
	PluginBase  string // the plugin checksums folder, with a trailing slash
	ReleaseBase string // WordPress release zip base, with a trailing slash

	mu    sync.Mutex
	cache map[string]any
}

// New returns a client for the real WordPress.org endpoints.
func New() *Client {
	return &Client{
		HTTP: &http.Client{
			Timeout: 20 * time.Second,
			// The endpoints answer directly; a redirect would lead off the
			// two hosts this client is meant to talk to.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		CoreBase:    "https://api.wordpress.org/core/checksums/1.0/",
		PluginBase:  "https://downloads.wordpress.org/plugin-checksums/",
		ReleaseBase: "https://downloads.wordpress.org/release/",
	}
}

// ValidVersion, ValidLocale and ValidSlug say whether a value read from a
// site may be used to look up checksums.
func ValidVersion(v string) bool { return versionRe.MatchString(v) }
func ValidLocale(l string) bool  { return localeRe.MatchString(l) }
func ValidSlug(s string) bool    { return slugRe.MatchString(s) }

func (c *Client) cached(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.cache[key]
	return v, ok
}

func (c *Client) store(key string, v any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cache == nil || len(c.cache) >= maxCached {
		c.cache = map[string]any{} // shortcut: drop everything when full; a check refetches a few lists
	}
	c.cache[key] = v
}

// get fetches u. A 404 is ErrNotFound; any other non-200 or a body over max
// is an error.
func (c *Client) get(ctx context.Context, u string, max int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("wporg: %s answered %d", req.URL.Host, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("wporg: %s sent more than %d bytes", req.URL.Host, max)
	}
	return b, nil
}

// Core returns path -> md5 for a core release. A locale WordPress.org has no
// checksums for falls back to en_US, and fallback says so: a localized build
// differs from en_US only in wp-includes/version.php and wp-config-sample.php.
func (c *Client) Core(ctx context.Context, version, locale string) (sums map[string]string, fallback bool, err error) {
	if !ValidVersion(version) {
		return nil, false, fmt.Errorf("wporg: version %q is not valid", version)
	}
	if locale == "" {
		locale = "en_US"
	}
	if !ValidLocale(locale) {
		return nil, false, fmt.Errorf("wporg: locale %q is not valid", locale)
	}
	sums, err = c.core(ctx, version, locale)
	if errors.Is(err, ErrNotFound) && locale != "en_US" {
		sums, err = c.core(ctx, version, "en_US")
		fallback = err == nil
	}
	return sums, fallback, err
}

func (c *Client) core(ctx context.Context, version, locale string) (map[string]string, error) {
	key := "core|" + version + "|" + locale
	if v, ok := c.cached(key); ok {
		return v.(map[string]string), nil
	}
	q := url.Values{"version": {version}, "locale": {locale}}
	b, err := c.get(ctx, c.CoreBase+"?"+q.Encode(), maxCoreBytes)
	if err != nil {
		return nil, err
	}
	// An unknown release answers 200 with {"checksums": false}.
	var body struct {
		Checksums json.RawMessage `json:"checksums"`
	}
	if err := json.Unmarshal(b, &body); err != nil {
		return nil, fmt.Errorf("wporg: core checksums: %w", err)
	}
	if len(body.Checksums) == 0 || string(body.Checksums) == "false" {
		return nil, ErrNotFound
	}
	var sums map[string]string
	if err := json.Unmarshal(body.Checksums, &sums); err != nil {
		return nil, fmt.Errorf("wporg: core checksums: %w", err)
	}
	if len(sums) == 0 {
		return nil, ErrNotFound
	}
	for p, s := range sums {
		if !md5Re.MatchString(s) {
			return nil, fmt.Errorf("wporg: core checksum for %q is not an md5", p)
		}
	}
	c.store(key, sums)
	return sums, nil
}

// hashes is a checksum field that is one value or a list of accepted ones.
type hashes []string

func (h *hashes) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*h = hashes{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*h = many
	return nil
}

// Plugin returns path -> accepted sha256 values for a plugin release, or
// ErrNotFound when WordPress.org has no plugin of that slug and version (a
// paid or custom plugin).
func (c *Client) Plugin(ctx context.Context, slug, version string) (map[string][]string, error) {
	if !ValidSlug(slug) {
		return nil, fmt.Errorf("wporg: plugin slug %q is not valid", slug)
	}
	if !ValidVersion(version) {
		return nil, fmt.Errorf("wporg: version %q is not valid", version)
	}
	key := "plugin|" + slug + "|" + version
	if v, ok := c.cached(key); ok {
		return v.(map[string][]string), nil
	}
	b, err := c.get(ctx, c.PluginBase+slug+"/"+version+".json", maxPluginBytes)
	if err != nil {
		return nil, err
	}
	var body struct {
		Files map[string]struct {
			SHA256 hashes `json:"sha256"`
		} `json:"files"`
	}
	if err := json.Unmarshal(b, &body); err != nil {
		return nil, fmt.Errorf("wporg: %s checksums: %w", slug, err)
	}
	if len(body.Files) == 0 {
		return nil, ErrNotFound
	}
	out := make(map[string][]string, len(body.Files))
	for p, f := range body.Files {
		if len(f.SHA256) == 0 {
			return nil, fmt.Errorf("wporg: %s: no sha256 for %q", slug, p)
		}
		for _, s := range f.SHA256 {
			if !sha256Re.MatchString(s) {
				return nil, fmt.Errorf("wporg: %s: checksum for %q is not a sha256", slug, p)
			}
		}
		out[p] = f.SHA256
	}
	c.store(key, out)
	return out, nil
}
