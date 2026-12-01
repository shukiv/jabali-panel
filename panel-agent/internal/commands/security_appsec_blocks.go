package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

const appsecBlocksScanLimit = 5000
const appsecBlocksCacheTTL = time.Minute

type appsecBlockRule struct {
	ID      string `json:"id"`
	Message string `json:"message"`
}

// This allowlist is also the cache format. Request content never enters the
// cache or agent response; the transient cscli output is discarded after parsing.
type appsecBlock struct {
	Time   time.Time         `json:"time"`
	Host   string            `json:"host"`
	Path   string            `json:"path"`
	Rules  []appsecBlockRule `json:"rules"`
	Action string            `json:"action"`
}

type appsecBlocksResponse struct {
	Blocks     []appsecBlock `json:"blocks"`
	Scanned    int           `json:"scanned"`
	ScanCapped bool          `json:"scan_capped"`
	SinceHours int           `json:"since_hours"`
	// Skipped counts alerts that were structurally readable but unattributable
	// (inconsistent host/path across events, or a bad timestamp). One odd alert
	// must not turn the whole log into an error for every tenant.
	Skipped int `json:"skipped"`
}

type appsecBlocksCache struct {
	mu      sync.Mutex
	ready   chan struct{}
	expires time.Time
	rows    []appsecBlock
	scanned int
	skipped int
	err     error
}

var tenantAppsecBlocksCache appsecBlocksCache

func (cache *appsecBlocksCache) read(ctx context.Context) ([]appsecBlock, int, int, error) {
	for {
		cache.mu.Lock()
		if time.Now().Before(cache.expires) {
			rows, scanned, skipped, err := cache.rows, cache.scanned, cache.skipped, cache.err
			cache.mu.Unlock()
			return rows, scanned, skipped, err
		}
		if cache.ready != nil {
			ready := cache.ready
			cache.mu.Unlock()
			select {
			case <-ready:
				continue
			case <-ctx.Done():
				return nil, 0, 0, ctx.Err()
			}
		}
		cache.ready = make(chan struct{})
		cache.mu.Unlock()
		// The scan result is shared by every tenant, so it must not run on the
		// first caller's request context: a client disconnect or panel timeout
		// would otherwise cancel cscli and cache that failure for everyone for a
		// minute. loadAppsecBlocks applies its own 50s bound.
		rows, scanned, skipped, err := loadAppsecBlocks(context.WithoutCancel(ctx))
		cache.mu.Lock()
		// Never cache an error caused by the caller's context. A real failure
		// is cached: an unavailable LAPI must not start one cscli process per
		// tenant. It stays an error, never a successful empty log.
		if err == nil || ctx.Err() == nil {
			cache.rows, cache.scanned, cache.skipped, cache.err = rows, scanned, skipped, err
			cache.expires = time.Now().Add(appsecBlocksCacheTTL)
		}
		close(cache.ready)
		cache.ready = nil
		cache.mu.Unlock()
		return rows, scanned, skipped, err
	}
}

func appsecBlocksHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Hosts      []string `json:"hosts"`
		SinceHours int      `json:"since_hours"`
		Limit      int      `json:"limit"`
	}
	if len(params) != 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, csInvalidArg("invalid block log params")
		}
	}
	if len(p.Hosts) > 2000 {
		return nil, csInvalidArg("at most 2000 hosts")
	}
	hosts := make(map[string]bool, len(p.Hosts))
	for _, host := range p.Hosts {
		if !validAppsecBlockHost(host) {
			return nil, csInvalidArg("invalid host")
		}
		hosts[host] = true
	}
	if p.SinceHours < 0 || p.Limit < 0 {
		return nil, csInvalidArg("negative window or limit")
	}
	if p.SinceHours == 0 || p.SinceHours > 168 {
		p.SinceHours = 168
	}
	if p.Limit == 0 || p.Limit > 200 {
		p.Limit = 200
	}
	resp := appsecBlocksResponse{Blocks: []appsecBlock{}, SinceHours: p.SinceHours}
	if len(hosts) == 0 {
		return resp, nil
	}
	rows, scanned, skipped, err := tenantAppsecBlocksCache.read(ctx)
	if err != nil {
		return nil, csInternal("read WAF block log", err)
	}
	resp.Scanned, resp.ScanCapped = scanned, scanned == appsecBlocksScanLimit
	resp.Skipped = skipped
	cutoff := time.Now().Add(-time.Duration(p.SinceHours) * time.Hour)
	for _, row := range rows {
		if hosts[row.Host] && !row.Time.Before(cutoff) {
			resp.Blocks = append(resp.Blocks, row)
		}
	}
	// Filter before limiting: another tenant's newer alerts cannot consume this
	// tenant's 200 rows. Only CrowdSec's own retention cap can evict their events.
	sort.SliceStable(resp.Blocks, func(i, j int) bool { return resp.Blocks[i].Time.After(resp.Blocks[j].Time) })
	if len(resp.Blocks) > p.Limit {
		resp.Blocks = resp.Blocks[:p.Limit]
	}
	return resp, nil
}

func validAppsecBlockHost(host string) bool {
	if host == "" || len(host) > 253 || host != strings.ToLower(host) {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

func normaliseAppsecBlockHost(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(host)
	if !validAppsecBlockHost(host) {
		return ""
	}
	return strings.Clone(host)
}

func appsecBlockPath(uri string) string {
	if i := strings.IndexAny(uri, "?#"); i >= 0 {
		// A substring alone would keep the query's backing memory alive in
		// the process-wide cache even though JSON would not show it.
		return strings.Clone(uri[:i])
	}
	return uri
}

// runCscliJSON has no size/deadline limits. Keep this larger, bounded read
// private so the admin triage verb retains its existing behaviour. 128 MiB
// accommodates several MB of events from all 5000 retained alerts.
type appsecBlockBuffer struct {
	bytes.Buffer
	max int
}

func (b *appsecBlockBuffer) Write(p []byte) (int, error) {
	if len(p) > b.max-b.Len() {
		return 0, errors.New("cscli output limit exceeded")
	}
	return b.Buffer.Write(p)
}

func readAppsecBlocksJSON(ctx context.Context, native bool) ([]byte, string, error) {
	args := []string{"alerts", "list", "-o", "json", "--since", "168h", "--limit", "5000"}
	if native {
		args = append(args, "--scenario", appsecScenario)
	} else {
		args = append(args, "--kind", "waf")
	}
	cmd := execCommandContext(ctx, "cscli", args...)
	stdout := &appsecBlockBuffer{max: 128 * 1024 * 1024}
	stderr := &appsecBlockBuffer{max: 64 * 1024}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, "", fmt.Errorf("cscli deadline: %w", ctx.Err())
	}
	return stdout.Bytes(), strings.ToLower(strings.TrimSpace(stderr.String())), err
}

func loadAppsecBlocks(ctx context.Context) ([]appsecBlock, int, int, error) {
	ctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	raw, diagnostic, err := readAppsecBlocksJSON(ctx, false)
	native := false
	if err != nil && (strings.Contains(diagnostic, "unknown flag: --kind") || strings.Contains(diagnostic, "flag provided but not defined: -kind")) {
		native = true
		raw, diagnostic, err = readAppsecBlocksJSON(ctx, true)
	}
	if err != nil {
		noAlerts := func(s string) bool {
			s = strings.ToLower(strings.TrimSpace(s))
			return s == "no alerts" || s == "no alerts found" || s == "no alerts found."
		}
		if ctx.Err() == nil && (noAlerts(diagnostic) && len(bytes.TrimSpace(raw)) == 0 || diagnostic == "" && noAlerts(string(raw))) {
			return []appsecBlock{}, 0, 0, nil
		}
		// Never return raw cscli diagnostics, which may contain request content.
		return nil, 0, 0, fmt.Errorf("cscli alerts list failed: %w", err)
	}
	return parseAppsecBlocks(bytes.NewReader(raw), native)
}

type appsecBlockEvent struct {
	Timestamp string `json:"timestamp"`
	Meta      []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	} `json:"meta"`
}

func appsecBlockEventMeta(ev appsecBlockEvent) map[string]string {
	m := map[string]string{}
	for _, kv := range ev.Meta {
		switch kv.Key {
		// "message" is deliberately absent: CRS messages expand macros such as
		// %{TX.1}/%{MATCHED_VAR_NAME} and can carry a query parameter or header
		// name. The tenant-facing message comes from a static table instead.
		case "target_fqdn", "target_host", "uri", "target_uri", "rule_name", "rule_ids", "log_type":
			m[kv.Key] = kv.Value
		}
	}
	return m
}

func appsecBlockTime(s string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05 -0700 MST"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, errors.New("invalid WAF event time")
}

var appsecRuleMessages = map[string]string{
	"911": "Method not allowed",
	"913": "Scanner detection",
	"920": "Protocol enforcement",
	"921": "Protocol attack",
	"922": "Multipart attack",
	"930": "Local file inclusion",
	"931": "Remote file inclusion",
	"932": "Remote code execution",
	"933": "PHP injection",
	"934": "Generic application attack",
	"941": "Cross-site scripting (XSS)",
	"942": "SQL injection",
	"943": "Session fixation",
	"944": "Java attack",
}

// appsecRuleMessage returns a fixed attack classification, never CrowdSec's
// message meta, which expands request macros.
func appsecRuleMessage(id string) string {
	if strings.HasPrefix(id, "crowdsecurity/") {
		return "Virtual patch"
	}
	if len(id) >= 3 {
		if message, ok := appsecRuleMessages[id[:3]]; ok {
			return message
		}
	}
	return "WAF rule"
}

// validAppsecVirtualPatch matches ^crowdsecurity/[a-z0-9][a-z0-9._-]{0,127}$
// case-insensitively: real patch names carry an uppercase CVE id
// (crowdsecurity/vpatch-CVE-2023-1234).
func validAppsecVirtualPatch(id string) bool {
	rest, ok := strings.CutPrefix(strings.ToLower(id), "crowdsecurity/")
	if !ok || rest == "" || len(rest) > 128 {
		return false
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			continue
		}
		if i > 0 && (c == '.' || c == '_' || c == '-') {
			continue
		}
		return false
	}
	return true
}

func addAppsecBlockRules(row *appsecBlock, meta map[string]string) {
	ids := parseRuleIDs(meta["rule_ids"])
	name := meta["rule_name"]
	if strings.HasPrefix(name, "crowdsecurity/") {
		if validAppsecVirtualPatch(name) {
			ids = append([]string{name}, ids...)
		}
	} else if id, ok := strings.CutPrefix(name, "native_rule:"); ok {
		ids = append([]string{id}, ids...)
	}
	for _, id := range ids {
		if id == "" {
			continue
		}
		if !strings.HasPrefix(id, "crowdsecurity/") {
			if strings.IndexFunc(id, func(c rune) bool { return c < '0' || c > '9' }) >= 0 {
				continue
			}
			switch id {
			case "901340", "949110", "949111", "980170":
				continue
			}
		}
		seen := false
		for _, rule := range row.Rules {
			if rule.ID == id {
				seen = true
				break
			}
		}
		if !seen {
			row.Rules = append(row.Rules, appsecBlockRule{ID: id, Message: appsecRuleMessage(id)})
		}
	}
}

func parseAppsecBlocks(r io.Reader, native bool) ([]appsecBlock, int, int, error) {
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return nil, 0, 0, fmt.Errorf("parse WAF alerts: %w", err)
	}
	rows := []appsecBlock{}
	scanned, skipped := 0, 0
	if tok != nil {
		if tok != json.Delim('[') {
			return nil, 0, 0, errors.New("WAF alerts must be a list")
		}
		for dec.More() {
			var alert struct {
				CreatedAt string             `json:"created_at"`
				Events    []appsecBlockEvent `json:"events"`
			}
			if err := dec.Decode(&alert); err != nil {
				return nil, 0, 0, fmt.Errorf("parse WAF alert: %w", err)
			}
			scanned++
			if scanned > appsecBlocksScanLimit {
				return nil, 0, 0, errors.New("too many WAF alerts")
			}
			if native {
				// The fallback lists one appsec-block event per blocked request.
				for _, ev := range alert.Events {
					meta := appsecBlockEventMeta(ev)
					if meta["log_type"] != "appsec-block" {
						continue
					}
					host := normaliseAppsecBlockHost(meta["target_host"])
					if host == "" {
						skipped++
						continue
					}
					ts, err := appsecBlockTime(ev.Timestamp)
					if err != nil {
						skipped++
						continue
					}
					row := appsecBlock{Time: ts, Host: host, Path: appsecBlockPath(meta["target_uri"]), Rules: []appsecBlockRule{}, Action: "blocked"}
					addAppsecBlockRules(&row, meta)
					rows = append(rows, row)
				}
				continue
			}
			// A waf alert is one request. One odd alert (events disagreeing on
			// host/path, or a bad timestamp) is skipped: it is attributed to
			// nobody instead of failing the whole tenant log.
			row := appsecBlock{Rules: []appsecBlockRule{}, Action: "blocked"}
			bad := false
			for _, ev := range alert.Events {
				meta := appsecBlockEventMeta(ev)
				host := normaliseAppsecBlockHost(meta["target_fqdn"])
				if host == "" {
					bad = true
					break
				}
				stamp := alert.CreatedAt
				if stamp == "" {
					stamp = ev.Timestamp
				}
				ts, err := appsecBlockTime(stamp)
				if err != nil {
					bad = true
					break
				}
				path := appsecBlockPath(meta["uri"])
				if row.Host == "" {
					row.Host, row.Path, row.Time = host, path, ts
				} else if row.Host != host || row.Path != path {
					bad = true
					break
				}
				addAppsecBlockRules(&row, meta)
			}
			if bad {
				skipped++
				continue
			}
			if row.Host != "" {
				rows = append(rows, row)
			}
		}
		if _, err := dec.Token(); err != nil {
			return nil, 0, 0, fmt.Errorf("close WAF alerts: %w", err)
		}
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, 0, 0, errors.New("trailing WAF alerts data")
	}
	return rows, scanned, skipped, nil
}

func init() { Default.Register("security.crowdsec.appsec.blocks", appsecBlocksHandler) }
