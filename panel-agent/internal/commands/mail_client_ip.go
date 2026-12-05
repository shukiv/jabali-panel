package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// mail_client_ip.go: Stalwart sees the real client address of every request
// nginx proxies to it (127.0.0.1:8446), so its per-IP rate limit and the
// CrowdSec scenarios that read its auth.failed events work for JMAP, CalDAV/
// CardDAV and the WebAdmin. Before this every such request came from
// 127.0.0.1, which Stalwart exempts from limits and CrowdSec whitelists.
//
// Two halves, in this order:
//
//  1. Every nginx location that proxies to 8446 sets X-Forwarded-For to
//     $jabali_stalwart_xff (overwrite, never append), a map declared once in
//     conf.d. The agent writes the map before it writes any vhost that names
//     it (ensureStalwartXFFMap), so `nginx -t` never sees an unknown variable,
//     on a fresh install or an update.
//  2. mail.client_ip.ensure sets Stalwart's x:Http.clientIpSource to
//     xForwardedFor (forwardedHops 1, the right-most entry, which nginx wrote)
//     only once no enabled nginx file proxies to 8446 without that header.
//
// The order matters. nginx passes a client's own headers upstream unless a
// location overwrites them, and Stalwart has no trusted-proxy list: while one
// old vhost is enabled, Stalwart in xForwardedFor mode would take whatever
// address a client wrote. So the switch waits for the files (and goes back to
// peer if an unsafe one appears), and only the agent, which renders the
// vhosts, can see that. An install.sh converger can't: on `jabali update` it
// runs before the new agent re-renders anything. With no header (a loopback
// client) Stalwart uses the peer; in peer mode it ignores the header.

// stalwartXFFHeader is the line every location proxying to Stalwart carries.
const stalwartXFFHeader = "proxy_set_header X-Forwarded-For $jabali_stalwart_xff;"

// stalwartXFFMapConf is a var so tests can redirect it off /etc.
var stalwartXFFMapConf = "/etc/nginx/conf.d/jabali-stalwart-xff.conf"

// stalwartXFFMap is the http{}-scope map. The value is empty for any loopback
// client (127.0.0.0/8, ::1, v4-mapped 127/8), and nginx drops a header whose
// value is empty: Stalwart answers 400 to a loopback address in the header
// (common/src/network/forwarded.rs is_loopback_claim), while with no header
// from a loopback peer it uses the peer.
const stalwartXFFMap = `# Managed by jabali panel-agent (mail.client_ip). Do not edit.
# X-Forwarded-For for Stalwart on 127.0.0.1:8446: the client's own address,
# never one the client sent. Empty for a loopback client, so nginx sends no
# header and Stalwart uses the peer.
map $remote_addr $jabali_stalwart_xff {
    default $remote_addr;
    "~*^(127\.|::1$|::ffff:127\.|::127\.)" "";
}
`

// ensureStalwartXFFMap writes the map file when it is missing or differs.
// The caller holds nginxOpMu and writes the vhost that names the map next;
// the vhost's own nginx -t covers both files.
func ensureStalwartXFFMap() error {
	if cur, err := os.ReadFile(stalwartXFFMapConf); err == nil && bytes.Equal(cur, []byte(stalwartXFFMap)) {
		return nil
	}
	tmp := stalwartXFFMapConf + ".tmp"
	if err := os.WriteFile(tmp, []byte(stalwartXFFMap), 0o644); err != nil {
		return &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("write %s: %v", tmp, err)}
	}
	if err := os.Rename(tmp, stalwartXFFMapConf); err != nil {
		_ = os.Remove(tmp)
		return &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("install %s: %v", stalwartXFFMapConf, err)}
	}
	return nil
}

var (
	nginxCommentRe     = regexp.MustCompile(`#[^\n]*`)
	nginxLocationRe    = regexp.MustCompile(`\blocation\b`)
	stalwartProxyRe    = regexp.MustCompile(`proxy_pass\s+https?://(127\.0\.0\.1|localhost|\[::1\]):8446\b`)
	stalwartXFFHeaderR = regexp.MustCompile(`proxy_set_header\s+X-Forwarded-For\s+\$jabali_stalwart_xff\s*;`)
)

// stalwartProxiesWithoutXFF lists the nginx files that proxy to Stalwart from
// a location without the overwrite header: every file in sites-enabled and
// every conf.d/*.conf. Each location is checked from its keyword to the next
// one (comments removed), which fits the flat vhosts Jabali writes; any
// other shape counts as unsafe.
func stalwartProxiesWithoutXFF() ([]string, error) {
	var files []string
	enabled, err := filepath.Glob(filepath.Join(mailVhostSitesEnabled, "*"))
	if err != nil {
		return nil, err
	}
	confd, err := filepath.Glob(filepath.Join(filepath.Dir(stalwartXFFMapConf), "*.conf"))
	if err != nil {
		return nil, err
	}
	files = append(enabled, confd...)
	var unsafe []string
	for _, f := range files {
		fi, err := os.Stat(f)
		if os.IsNotExist(err) { // a dangling sites-enabled link: nginx loads nothing from it
			continue
		}
		if err != nil {
			return nil, err
		}
		if !fi.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		text := nginxCommentRe.ReplaceAllString(string(b), "")
		for _, loc := range nginxLocationRe.Split(text, -1) {
			if stalwartProxyRe.MatchString(loc) && !stalwartXFFHeaderR.MatchString(loc) {
				unsafe = append(unsafe, f)
				break
			}
		}
	}
	return unsafe, nil
}

// stalwartSingleton reads a Stalwart settings singleton (x:Http, x:Exchange).
func stalwartSingleton(ctx context.Context, object string) (map[string]json.RawMessage, error) {
	var gr jmapGetResult
	if err := jmapCall(ctx, object+"/get", map[string]any{"ids": []string{"singleton"}}, &gr); err != nil {
		return nil, err
	}
	if len(gr.List) == 0 {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: object + ": Stalwart returned no settings"}
	}
	var cur map[string]json.RawMessage
	if err := json.Unmarshal(gr.List[0], &cur); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("%s: decode: %v", object, err)}
	}
	return cur, nil
}

// updateStalwartSingleton patches a settings singleton, then reloads Stalwart's
// settings, which rebuilds its core: both x:Http and x:Exchange apply to the
// next request without a restart.
func updateStalwartSingleton(ctx context.Context, object string, patch map[string]any) error {
	var sr jmapSetResult
	if err := jmapCall(ctx, object+"/set", map[string]any{"update": map[string]any{"singleton": patch}}, &sr); err != nil {
		return err
	}
	for _, reason := range sr.NotUpdated {
		return &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("stalwart refused %s update: %s", object, string(reason))}
	}
	return reloadStalwartSettings(ctx)
}

type mailClientIPResponse struct {
	// ClientIPSource is the x:Http.clientIpSource in force afterwards.
	ClientIPSource string `json:"client_ip_source,omitempty"`
	Changed        bool   `json:"changed"`
	// Unsafe lists the nginx files that proxy to Stalwart without the
	// overwrite header; while any is enabled Stalwart stays on peer.
	Unsafe []string `json:"unsafe,omitempty"`
	// Skipped: Stalwart was not reachable; retry later.
	Skipped bool `json:"skipped,omitempty"`
	// Unsupported: this Stalwart has no clientIpSource (0.16); left alone.
	Unsupported bool `json:"unsupported,omitempty"`
}

func mailClientIPEnsureHandler(ctx context.Context, _ json.RawMessage) (any, error) {
	nginxOpMu.Lock()
	unsafe, err := stalwartProxiesWithoutXFF()
	nginxOpMu.Unlock()
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("read nginx config: %v", err)}
	}
	// The gate reads only nginx files because nginx is the only loopback
	// caller of 8446 that can carry a client-chosen X-Forwarded-For:
	//   - tenants (uid >= 1000): nftables drops them on 127.0.0.1/::1:8446;
	//   - panel-api and panel-agent: send no X-Forwarded-For, X-Real-IP or
	//     Forwarded on any request;
	//   - Bulwark (webmail): its sign-in and JMAP calls go to JMAP_SERVER_URL,
	//     through nginx, whose /jmap overwrites the header. Its Stalwart API
	//     calls (STALWART_API_URL, Settings → Security and the JMAP
	//     passthrough) hit 8446 directly with the RIGHT-MOST entry of its
	//     incoming X-Forwarded-For (TRUSTED_PROXY_DEPTH, default 1, unset in
	//     its env), else X-Real-IP, and no header for a private or loopback
	//     address. Its nginx `location /` appends $remote_addr last
	//     ($proxy_add_x_forwarded_for), so that entry is the real client;
	//     TestBulwarkLocation_ClientAddressLast pins it. Behind Cloudflare,
	//     $remote_addr is the visitor only where a set_real_ip_from config for
	//     Cloudflare's ranges exists on the box.
	// Stalwart's clientIpSource is one global x:Http setting (no per-listener
	// override in 1.2.2), so a separate trusted listener isn't available.
	want := "xForwardedFor"
	if len(unsafe) > 0 {
		want = "peer"
	}

	cur, err := stalwartSingleton(ctx, "x:Http")
	if err != nil {
		if isStalwartUnavailable(err) {
			return mailClientIPResponse{Skipped: true, Unsafe: unsafe}, nil
		}
		return nil, err
	}
	var source string
	if raw, ok := cur["clientIpSource"]; !ok || json.Unmarshal(raw, &source) != nil {
		return mailClientIPResponse{Unsupported: true, Unsafe: unsafe}, nil
	}
	var hops int
	_ = json.Unmarshal(cur["forwardedHops"], &hops)

	patch := map[string]any{}
	if source != want {
		patch["clientIpSource"] = want
	}
	if want == "xForwardedFor" && hops != 1 {
		patch["forwardedHops"] = 1
	}
	if len(patch) > 0 {
		if err := updateStalwartSingleton(ctx, "x:Http", patch); err != nil {
			return nil, err
		}
	}
	return mailClientIPResponse{ClientIPSource: want, Changed: len(patch) > 0, Unsafe: unsafe}, nil
}

func init() {
	Default.Register("mail.client_ip.ensure", mailClientIPEnsureHandler)
}
