package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func renderMailVhost(t *testing.T, p webmailVhostApplyParams) string {
	t.Helper()
	avail, _ := wireMailVhostPaths(t)
	wireNginxReload(t)
	p.DomainName = "example.com"
	if !p.ChallengeOnly {
		p.SSLCertPath = "/etc/ssl/example.com.pem"
		p.SSLKeyPath = "/etc/ssl/example.com.key"
	}
	params, _ := json.Marshal(p)
	if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
		t.Fatalf("apply: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(avail, "example.com-mail.conf"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func wireStalwartBaseHost(t *testing.T, host string) {
	t.Helper()
	orig := stalwartBaseHost
	stalwartBaseHost = func() string { return host }
	t.Cleanup(func() { stalwartBaseHost = orig })
}

// locationBlock returns the location (comments removed) whose header starts with head.
func locationBlock(t *testing.T, conf, head string) string {
	t.Helper()
	for _, loc := range nginxLocationRe.Split(nginxCommentRe.ReplaceAllString(conf, ""), -1) {
		if strings.HasPrefix(strings.TrimSpace(loc), head) {
			return loc
		}
	}
	t.Fatalf("no location %q in:\n%s", head, conf)
	return ""
}

const (
	exchangeLocation     = `~* ^/(ews|mapi|oab|microsoft-server-activesync)(/|$)`
	autodiscoverLocation = `~* ^/autodiscover/autodiscover\.(xml|svc|json)(/|$)`
)

func TestMailVhost_ExchangeOff_KeepsTodaysRoutes(t *testing.T) {
	wireStalwartBaseHost(t, "panel.example.net")
	conf := renderMailVhost(t, webmailVhostApplyParams{})
	for _, gone := range []string{exchangeLocation, autodiscoverLocation, "panel.example.net"} {
		if strings.Contains(conf, gone) {
			t.Errorf("Exchange off, but the vhost has %q", gone)
		}
	}
	for _, exact := range []string{"location = /autodiscover/autodiscover.xml {", "location = /Autodiscover/Autodiscover.xml {"} {
		if !strings.Contains(locationBlock(t, conf, exact[len("location "):len(exact)-2]), "proxy_pass http://jabali_panel_api;") {
			t.Errorf("%s does not go to panel-api", exact)
		}
	}
}

func TestMailVhost_ExchangeOn_RoutesToStalwart(t *testing.T) {
	wireStalwartBaseHost(t, "panel.example.net")
	for _, tc := range []struct {
		name string
		p    webmailVhostApplyParams
	}{
		{"webmail", webmailVhostApplyParams{Exchange: true}},
		{"webmail off", webmailVhostApplyParams{Exchange: true, NoWebmail: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conf := renderMailVhost(t, tc.p)
			ex := locationBlock(t, conf, exchangeLocation)
			for _, want := range []string{
				"proxy_pass http://127.0.0.1:8446;",
				"proxy_set_header Host $host;",
				"proxy_set_header Accept-Encoding \"\";",
				stalwartXFFHeader,
				"proxy_http_version 1.1;",
				"proxy_read_timeout 3600s;",
				"proxy_send_timeout 3600s;",
				"proxy_buffering off;",
				"proxy_request_buffering off;",
				"client_max_body_size 50m;",
				// Its own sub_filter, so the server's JSON rewrite is not inherited.
				`sub_filter "jabali-exchange-no-rewrite" "jabali-exchange-no-rewrite";`,
			} {
				if !strings.Contains(ex, want) {
					t.Errorf("Exchange location lacks %q", want)
				}
			}

			ad := locationBlock(t, conf, autodiscoverLocation)
			for _, want := range []string{
				"proxy_pass http://127.0.0.1:8446;",
				stalwartXFFHeader,
				"proxy_set_header Accept-Encoding \"\";",
				"sub_filter_types text/xml application/xml application/json;",
				`sub_filter "://panel.example.net/" "://mail.example.com/";`,
				`sub_filter ">panel.example.net<" ">mail.example.com<";`,
			} {
				if !strings.Contains(ad, want) {
					t.Errorf("autodiscover location lacks %q", want)
				}
			}
			// An exact location would win over the regex one.
			if strings.Contains(conf, "location = /autodiscover/") || strings.Contains(conf, "location = /Autodiscover/") {
				t.Error("panel-api's exact autodiscover locations are still rendered")
			}
			// The 6 JMAP/DAV locations, plus Exchange and autodiscover.
			assertStalwartXFF(t, tc.name, conf, 8)
		})
	}
}

// The regexes route what Stalwart routes (first segment matched in any case;
// a JSON v2 document carries a path after autodiscover.json) and no more.
func TestMailVhost_ExchangeLocationRegexes(t *testing.T) {
	ex := mustNginxRegex(t, exchangeLocation)
	for path, want := range map[string]bool{
		"/EWS/Exchange.asmx": true, "/ews/exchange.asmx": true, "/ews": true, "/mapi/emsmdb": true,
		"/mapi/nspi": true, "/Microsoft-Server-ActiveSync": true, "/OAB/1f0e/oab.xml": true,
		"/ewsx": false, "/jmap": false, "/dav/cal/x": false, "/api/mapi": false, "/oabc": false,
	} {
		if got := ex.MatchString(path); got != want {
			t.Errorf("Exchange location matches %s = %v, want %v", path, got, want)
		}
	}
	ad := mustNginxRegex(t, autodiscoverLocation)
	for path, want := range map[string]bool{
		"/autodiscover/autodiscover.xml": true, "/Autodiscover/Autodiscover.xml": true,
		"/AutoDiscover/AutoDiscover.xml": true, "/autodiscover/autodiscover.svc": true,
		"/autodiscover/autodiscover.json/v1.0/user@example.com": true, "/autodiscover/autodiscover.json": true,
		"/autodiscover/autodiscoverxxml": false, "/autodiscover/autodiscover.xml.bak": false, "/mail/config-v1.1.xml": false,
	} {
		if got := ad.MatchString(path); got != want {
			t.Errorf("autodiscover location matches %s = %v, want %v", path, got, want)
		}
	}
}

func mustNginxRegex(t *testing.T, loc string) interface{ MatchString(string) bool } {
	t.Helper()
	pat, ok := strings.CutPrefix(loc, "~* ")
	if !ok {
		t.Fatalf("not a case-insensitive regex location: %s", loc)
	}
	return regexp.MustCompile("(?i)" + pat)
}

// Without a usable base host the URLs could not be rewritten: autodiscover
// stays with panel-api (IMAP/SMTP settings), the Exchange routes still go in.
func TestMailVhost_ExchangeOn_NoBaseHostKeepsPanelAutodiscover(t *testing.T) {
	wireStalwartBaseHost(t, "")
	conf := renderMailVhost(t, webmailVhostApplyParams{Exchange: true})
	if strings.Contains(conf, autodiscoverLocation) || !strings.Contains(conf, "location = /autodiscover/autodiscover.xml {") {
		t.Error("autodiscover left panel-api without a base host to rewrite")
	}
	if !strings.Contains(conf, exchangeLocation) {
		t.Error("Exchange routes missing")
	}
}

func TestMailVhost_ExchangeOn_ChallengeOnlyServesNothing(t *testing.T) {
	wireStalwartBaseHost(t, "panel.example.net")
	conf := renderMailVhost(t, webmailVhostApplyParams{Exchange: true, ChallengeOnly: true})
	if strings.Contains(conf, "8446") || strings.Contains(conf, "panel.example.net") {
		t.Error("the :80-only vhost proxies to Stalwart")
	}
}

func TestStalwartBaseHost_RefusesWhatNginxCannotCarry(t *testing.T) {
	for h, ok := range map[string]bool{
		"panel.example.net": true, "server1": true, "a-b.c": true,
		`x";`: false, "a b": false, "$host": false, "-a.b": false, "a_b.c": false, "": false,
	} {
		if got := plainHostRe.MatchString(h); got != ok {
			t.Errorf("%q accepted = %v, want %v", h, got, ok)
		}
	}
}

// fakeExchangeSingleton serves x:Exchange from cur; counts writes and reloads.
func fakeExchangeSingleton(t *testing.T, cur map[string]any, sets, reloads *int) {
	t.Helper()
	srv := newJMAPServer(t, map[string]jmapHandler{
		"x:Exchange/get": func(json.RawMessage) (any, *jmapFakeError) {
			return map[string]any{"list": []any{cur}, "notFound": []string{}}, nil
		},
		"x:Exchange/set": func(args json.RawMessage) (any, *jmapFakeError) {
			var p struct {
				Update map[string]map[string]any `json:"update"`
			}
			_ = json.Unmarshal(args, &p)
			for k, v := range p.Update["singleton"] {
				cur[k] = v
			}
			*sets++
			return map[string]any{"updated": map[string]any{"singleton": nil}}, nil
		},
		"x:Action/set": func(json.RawMessage) (any, *jmapFakeError) {
			*reloads++
			return map[string]any{"created": map[string]any{"reload": nil}}, nil
		},
	})
	t.Cleanup(srv.Close)
	wireJMAP(t, srv)
}

func applyExchange(t *testing.T, params string) (mailExchangeApplyResponse, error) {
	t.Helper()
	out, err := mailExchangeApplyHandler(context.Background(), json.RawMessage(params))
	if err != nil {
		return mailExchangeApplyResponse{}, err
	}
	return out.(mailExchangeApplyResponse), nil
}

func TestMailExchangeApply(t *testing.T) {
	cur := map[string]any{"enable": false, "ewsVersion": "exchange2016", "maxRequestSize": float64(52428800)}
	var sets, reloads int
	fakeExchangeSingleton(t, cur, &sets, &reloads)

	resp, err := applyExchange(t, `{"enabled":true}`)
	if err != nil || !resp.Enabled || !resp.Changed || cur["enable"] != true || sets != 1 || reloads != 1 {
		t.Fatalf("on: resp=%+v err=%v cur=%v sets=%d reloads=%d", resp, err, cur, sets, reloads)
	}
	if cur["maxRequestSize"] != float64(52428800) {
		t.Fatal("the patch touched other x:Exchange settings")
	}
	// Idempotent: no write, no reload.
	if resp, err := applyExchange(t, `{"enabled":true}`); err != nil || resp.Changed || !resp.Enabled || sets != 1 || reloads != 1 {
		t.Fatalf("repeat: resp=%+v err=%v sets=%d", resp, err, sets)
	}
	resp, err = applyExchange(t, `{"enabled":false}`)
	if err != nil || resp.Enabled || !resp.Changed || cur["enable"] != false || sets != 2 || reloads != 2 {
		t.Fatalf("off: resp=%+v err=%v cur=%v", resp, err, cur)
	}
}

func TestMailExchangeApply_RefusesMissingEnabled(t *testing.T) {
	for _, params := range []string{``, `{}`, `{"enabled":"yes"}`} {
		_, err := applyExchange(t, params)
		var ae *agentwire.AgentError
		if err == nil || !errors.As(err, &ae) || ae.Code != agentwire.CodeInvalidArgument {
			t.Errorf("%q: err = %v, want invalid_argument", params, err)
		}
	}
}

// A Stalwart without Exchange: turning it on fails loudly, off is a no-op.
func TestMailExchangeApply_StalwartWithoutExchange(t *testing.T) {
	cur := map[string]any{"id": "singleton"}
	var sets, reloads int
	fakeExchangeSingleton(t, cur, &sets, &reloads)
	_, err := applyExchange(t, `{"enabled":true}`)
	var ae *agentwire.AgentError
	if err == nil || !errors.As(err, &ae) || ae.Code != agentwire.CodeFailedPrecondition {
		t.Fatalf("on: err = %v, want failed_precondition", err)
	}
	if resp, err := applyExchange(t, `{"enabled":false}`); err != nil || resp.Changed || sets != 0 {
		t.Fatalf("off: resp=%+v err=%v sets=%d", resp, err, sets)
	}
}
