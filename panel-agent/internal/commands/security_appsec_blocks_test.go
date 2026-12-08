package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func stubAppsecBlocks(t *testing.T, fn func(context.Context, []string) *exec.Cmd) {
	t.Helper()
	old := execCommandContext
	tenantAppsecBlocksCache = appsecBlocksCache{}
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name != "cscli" {
			t.Errorf("unexpected executable %s", name)
		}
		return fn(ctx, args)
	}
	t.Cleanup(func() { execCommandContext = old; tenantAppsecBlocksCache = appsecBlocksCache{} })
}

func appsecBlocksCall(t *testing.T, hosts []string, limit int) appsecBlocksResponse {
	t.Helper()
	params, err := json.Marshal(map[string]any{"hosts": hosts, "limit": limit})
	if err != nil {
		t.Fatal(err)
	}
	out, err := appsecBlocksHandler(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	return out.(appsecBlocksResponse)
}

func recentAlertTime() string {
	return time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
}

func TestAppsecBlocksFixtures(t *testing.T) {
	for _, tc := range []struct {
		file   string
		native bool
		host   string
		count  int
		ids    []string
	}{
		{"waf", false, "tenant-a.example", 2, []string{"942100", "942190", "942360"}},
		{"native", true, "tenant-b.example", 4, []string{"930120", "932160", "933100", "933130", "933150", "933160"}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			raw, err := os.ReadFile("testdata/appsec_blocks_" + tc.file + ".json")
			if err != nil {
				t.Fatal(err)
			}
			rows, scanned, skipped, err := parseAppsecBlocks(bytes.NewReader(raw), tc.native)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != tc.count || scanned != map[bool]int{false: 2, true: 1}[tc.native] || skipped != 0 {
				t.Fatalf("rows=%d scanned=%d skipped=%d", len(rows), scanned, skipped)
			}
			if rows[0].Host != tc.host {
				t.Fatal(rows[0])
			}
			var ids []string
			for _, rule := range rows[0].Rules {
				ids = append(ids, rule.ID)
			}
			if !reflect.DeepEqual(ids, tc.ids) {
				t.Fatalf("ids=%v", ids)
			}
			wantMessage := "Local file inclusion"
			if !tc.native {
				wantMessage = "SQL injection"
			}
			if rows[0].Rules[0].Message != wantMessage {
				t.Fatalf("message=%q want=%q", rows[0].Rules[0].Message, wantMessage)
			}
			out, err := json.Marshal(rows)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{"203.0.113.7", "203.0.113.8", "?id=", "UNION", "Matched Data", "ARGS", "test-agent/1.0", "source_ip", "ja4h", "matched_zones"} {
				if bytes.Contains(out, []byte(secret)) {
					t.Errorf("response contains forbidden %q: %s", secret, out)
				}
			}
		})
	}
}

func TestAppsecBlocksFilterBeforeLimitAndCache(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var alerts []map[string]any
	add := func(host string, ts time.Time) {
		alerts = append(alerts, map[string]any{
			"created_at": ts.Format(time.RFC3339), "events": []map[string]any{{"meta": []map[string]string{
				{"key": "target_fqdn", "value": host}, {"key": "uri", "value": "/safe?private=1#secret"},
				{"key": "rule_name", "value": "native_rule:942100"}, {"key": "message", "value": "SQL injection"},
			}}},
		})
	}
	for i := 0; i < 300; i++ {
		add("NEIGHBOUR.EXAMPLE:443", now)
	}
	for i := 0; i < 5; i++ {
		add("TENANT.EXAMPLE:8443", now.Add(-time.Duration(i+1)*time.Minute))
	}
	raw, err := json.Marshal(alerts)
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir() + "/alerts.json"
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	stubAppsecBlocks(t, func(ctx context.Context, args []string) *exec.Cmd {
		calls.Add(1)
		want := []string{"alerts", "list", "-o", "json", "--since", "168h", "--limit", "5000", "--kind", "waf"}
		if !reflect.DeepEqual(args, want) {
			t.Errorf("args=%v", args)
		}
		return exec.CommandContext(ctx, "cat", path)
	})
	got := appsecBlocksCall(t, []string{"tenant.example"}, 200)
	if len(got.Blocks) != 5 || got.Scanned != 305 || got.ScanCapped || got.SinceHours != 168 {
		t.Fatalf("response=%+v", got)
	}
	for _, row := range got.Blocks {
		if row.Host != "tenant.example" || row.Path != "/safe" {
			t.Fatal(row)
		}
	}
	if !got.Blocks[0].Time.After(got.Blocks[4].Time) {
		t.Fatal("not sorted newest first")
	}
	next := appsecBlocksCall(t, []string{"neighbour.example"}, 2)
	if len(next.Blocks) != 2 || next.Blocks[0].Host != "neighbour.example" || calls.Load() != 1 {
		t.Fatalf("second response=%+v calls=%d", next, calls.Load())
	}
	tenantAppsecBlocksCache.mu.Lock()
	tenantAppsecBlocksCache.expires = time.Now().Add(-time.Second)
	tenantAppsecBlocksCache.mu.Unlock()
	appsecBlocksCall(t, []string{"tenant.example"}, 200)
	if calls.Load() != 2 {
		t.Fatal("expired cache was not refreshed")
	}
}

func TestAppsecBlocksConcurrentCache(t *testing.T) {
	var calls atomic.Int32
	stubAppsecBlocks(t, func(ctx context.Context, _ []string) *exec.Cmd {
		calls.Add(1)
		return exec.CommandContext(ctx, "sh", "-c", "sleep 0.05; printf '[]'")
	})
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := appsecBlocksHandler(context.Background(), json.RawMessage(`{"hosts":["tenant.example"]}`)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("single-flight made %d calls", calls.Load())
	}
}

func TestAppsecBlocksCallerCancellationDoesNotPoisonCache(t *testing.T) {
	raw := []byte(strings.ReplaceAll(`[{"created_at":"2026-12-01T17:00:00Z","events":[{"meta":[{"key":"target_fqdn","value":"tenant.example"},{"key":"uri","value":"/ok"},{"key":"rule_name","value":"native_rule:942100"}]}]}]`, "2026-12-01T17:00:00Z", recentAlertTime()))
	path := t.TempDir() + "/alerts.json"
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	stubAppsecBlocks(t, func(ctx context.Context, _ []string) *exec.Cmd {
		calls.Add(1)
		return exec.CommandContext(ctx, "sh", "-c", "sleep 0.1; cat "+path)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, _ = appsecBlocksHandler(ctx, json.RawMessage(`{"hosts":["tenant.example"]}`))
	<-ctx.Done()
	got := appsecBlocksCall(t, []string{"tenant.example"}, 200)
	if len(got.Blocks) != 1 || got.Blocks[0].Path != "/ok" || calls.Load() != 1 {
		t.Fatalf("blocks=%+v calls=%d", got, calls.Load())
	}
}

func TestAppsecBlocksSkipsOddAlerts(t *testing.T) {
	good := strings.ReplaceAll(`{"created_at":"2026-12-01T17:00:00Z","events":[{"meta":[{"key":"target_fqdn","value":"tenant.example"},{"key":"uri","value":"/good"},{"key":"rule_name","value":"native_rule:942100"}]}]}`, "2026-12-01T17:00:00Z", recentAlertTime())
	for _, tc := range []struct{ name, bad string }{
		{"mixed host", strings.ReplaceAll(`{"created_at":"2026-12-01T17:00:00Z","events":[
			{"meta":[{"key":"target_fqdn","value":"tenant.example"},{"key":"uri","value":"/a"},{"key":"rule_name","value":"native_rule:942100"}]},
			{"meta":[{"key":"target_fqdn","value":"other.example"},{"key":"uri","value":"/a"},{"key":"rule_name","value":"native_rule:942100"}]}]}`, "2026-12-01T17:00:00Z", recentAlertTime())},
		{"bad timestamp", `{"created_at":"not-a-time","events":[{"meta":[{"key":"target_fqdn","value":"tenant.example"},{"key":"uri","value":"/bad"},{"key":"rule_name","value":"native_rule:942100"}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, scanned, skipped, err := parseAppsecBlocks(strings.NewReader("["+tc.bad+","+good+"]"), false)
			if err != nil {
				t.Fatal(err)
			}
			if scanned != 2 || skipped != 1 {
				t.Fatalf("scanned=%d skipped=%d", scanned, skipped)
			}
			if len(rows) != 1 || rows[0].Path != "/good" {
				t.Fatalf("rows=%+v", rows)
			}
		})
	}
}

func TestAppsecBlocksVirtualPatchRule(t *testing.T) {
	raw := strings.ReplaceAll(`[{"created_at":"2026-12-01T17:00:00Z","events":[{"meta":[
		{"key":"target_fqdn","value":"tenant.example"},
		{"key":"uri","value":"/vpatch"},
		{"key":"rule_name","value":"crowdsecurity/vpatch-CVE-2023-1234"}
	]}]}]`, "2026-12-01T17:00:00Z", recentAlertTime())
	rows, _, skipped, err := parseAppsecBlocks(strings.NewReader(raw), false)
	if err != nil || skipped != 0 {
		t.Fatalf("rows=%+v skipped=%d err=%v", rows, skipped, err)
	}
	if len(rows) != 1 || len(rows[0].Rules) != 1 {
		t.Fatalf("rows=%+v", rows)
	}
	rule := rows[0].Rules[0]
	if rule.ID != "crowdsecurity/vpatch-CVE-2023-1234" || rule.Message != "Virtual patch" {
		t.Fatalf("rule=%+v", rule)
	}
}

func TestAppsecBlocksNeverReadsMessageMeta(t *testing.T) {
	raw := strings.ReplaceAll(`[{"created_at":"2026-12-01T17:00:00Z","events":[{"meta":[
		{"key":"target_fqdn","value":"tenant.example"},
		{"key":"uri","value":"/secret"},
		{"key":"rule_name","value":"native_rule:921180"},
		{"key":"message","value":"HTTP Parameter Pollution (SECRETPARAM)"}
	]}]}]`, "2026-12-01T17:00:00Z", recentAlertTime())
	rows, _, _, err := parseAppsecBlocks(strings.NewReader(raw), false)
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("SECRETPARAM")) {
		t.Fatalf("message meta leaked: %s", out)
	}
	if len(rows) != 1 || len(rows[0].Rules) != 1 || rows[0].Rules[0].Message != "Protocol attack" {
		t.Fatalf("rows=%+v", rows)
	}
}

func TestAppsecBlocksFallback(t *testing.T) {
	calls := 0
	stubAppsecBlocks(t, func(ctx context.Context, args []string) *exec.Cmd {
		calls++
		if calls == 1 {
			return exec.CommandContext(ctx, "sh", "-c", "printf 'unknown flag: --kind' >&2; exit 1")
		}
		if !strings.Contains(strings.Join(args, " "), "--scenario crowdsecurity/appsec-native") {
			t.Errorf("fallback args=%v", args)
		}
		return exec.CommandContext(ctx, "cat", "testdata/appsec_blocks_native.json")
	})
	rows, scanned, skipped, err := loadAppsecBlocks(context.Background())
	if err != nil || len(rows) != 4 || scanned != 1 || skipped != 0 || calls != 2 {
		t.Fatalf("rows=%d scanned=%d skipped=%d calls=%d err=%v", len(rows), scanned, skipped, calls, err)
	}
}

func TestAppsecBlocksEmptyAndErrors(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		fail         bool
	}{
		{"empty", "printf '[]'", false}, {"null", "printf null", false},
		{"no alerts exit", "printf 'No alerts found' >&2; exit 1", false},
		{"no alerts stdout exit", "printf 'No alerts found'; exit 1", false},
		{"no alerts with failure", "printf 'No alerts found'; printf 'LAPI unavailable' >&2; exit 1", true},
		{"failure", "printf 'LAPI unavailable' >&2; exit 1", true},
		{"bad JSON", "printf '{bad'", true}, {"wrong shape", "printf '{}'", true},
		{"trailing data", "printf '[] []'", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			stubAppsecBlocks(t, func(ctx context.Context, _ []string) *exec.Cmd {
				calls++
				return exec.CommandContext(ctx, "sh", "-c", tc.script)
			})
			out, err := appsecBlocksHandler(context.Background(), json.RawMessage(`{"hosts":["tenant.example"]}`))
			if (err != nil) != tc.fail {
				t.Fatalf("out=%+v err=%v", out, err)
			}
			if tc.fail {
				var ae *agentwire.AgentError
				if !errors.As(err, &ae) || ae.Code != agentwire.CodeInternal {
					t.Fatal(err)
				}
				_, err = appsecBlocksHandler(context.Background(), json.RawMessage(`{"hosts":["tenant.example"]}`))
				if err == nil || calls != 1 {
					t.Fatal("failures must remain errors and be cached")
				}
			} else if len(out.(appsecBlocksResponse).Blocks) != 0 {
				t.Fatal(out)
			}
		})
	}
	t.Run("timeout", func(t *testing.T) {
		stubAppsecBlocks(t, func(ctx context.Context, _ []string) *exec.Cmd { return exec.CommandContext(ctx, "sleep", "10") })
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if _, err := appsecBlocksHandler(ctx, json.RawMessage(`{"hosts":["tenant.example"]}`)); err == nil {
			t.Fatal("timeout returned success")
		}
	})
}

func TestAppsecBlocksBadHostsAndEmpty(t *testing.T) {
	stubAppsecBlocks(t, func(ctx context.Context, _ []string) *exec.Cmd {
		t.Error("must not run cscli")
		return exec.CommandContext(ctx, "false")
	})
	for _, host := range []string{"", "UPPER.example", "bad:443", "../other", "a..b", "-bad.example", "bad-.example", strings.Repeat("a", 64) + ".example", strings.Repeat("a.", 127) + "a", "a_b.example"} {
		t.Run(fmt.Sprintf("host=%q", host), func(t *testing.T) {
			raw, _ := json.Marshal(map[string]any{"hosts": []string{host}})
			_, err := appsecBlocksHandler(context.Background(), raw)
			var ae *agentwire.AgentError
			if !errors.As(err, &ae) || ae.Code != agentwire.CodeInvalidArgument {
				t.Fatalf("err=%v", err)
			}
		})
	}
	raw, _ := json.Marshal(map[string]any{"hosts": make([]string, 2001)})
	if _, err := appsecBlocksHandler(context.Background(), raw); err == nil {
		t.Fatal("too many hosts accepted")
	}
	if got := appsecBlocksCall(t, nil, 200); len(got.Blocks) != 0 || got.SinceHours != 168 {
		t.Fatal(got)
	}
}

func TestAppsecBlocksScanCappedAndRules(t *testing.T) {
	now := time.Now().UTC()
	// Keep this cache test independent of cscli's own retention implementation.
	tenantAppsecBlocksCache = appsecBlocksCache{rows: []appsecBlock{{Host: "tenant.example", Time: now, Rules: []appsecBlockRule{}, Action: "blocked"}}, scanned: 5000, expires: now.Add(time.Minute)}
	t.Cleanup(func() { tenantAppsecBlocksCache = appsecBlocksCache{} })
	if got := appsecBlocksCall(t, []string{"tenant.example"}, 200); !got.ScanCapped {
		t.Fatal(got)
	}
	row := appsecBlock{Rules: []appsecBlockRule{}}
	for _, id := range []string{"901340", "949110", "949111", "980170", "942100", "942100", "942190"} {
		addAppsecBlockRules(&row, map[string]string{"rule_name": "native_rule:" + id, "message": "safe"})
	}
	if len(row.Rules) != 2 || row.Rules[0].ID != "942100" || row.Rules[1].ID != "942190" {
		t.Fatal(row.Rules)
	}
	if got := appsecBlockPath("/hello#fragment?secret"); got != "/hello" {
		t.Fatal(got)
	}
}

func TestAppsecBlocksWindowAndBounds(t *testing.T) {
	now := time.Now().UTC()
	tenantAppsecBlocksCache = appsecBlocksCache{rows: []appsecBlock{
		{Host: "tenant.example", Time: now.Add(-time.Hour), Rules: []appsecBlockRule{}, Action: "blocked"},
		{Host: "tenant.example", Time: now.Add(-48 * time.Hour), Rules: []appsecBlockRule{}, Action: "blocked"},
	}, expires: now.Add(time.Minute)}
	t.Cleanup(func() { tenantAppsecBlocksCache = appsecBlocksCache{} })
	out, err := appsecBlocksHandler(context.Background(), json.RawMessage(`{"hosts":["tenant.example"],"since_hours":24,"limit":999}`))
	if err != nil {
		t.Fatal(err)
	}
	got := out.(appsecBlocksResponse)
	if len(got.Blocks) != 1 || got.SinceHours != 24 {
		t.Fatal(got)
	}
	out, err = appsecBlocksHandler(context.Background(), json.RawMessage(`{"hosts":["tenant.example"],"since_hours":999}`))
	if err != nil || out.(appsecBlocksResponse).SinceHours != 168 {
		t.Fatalf("out=%v err=%v", out, err)
	}
	for _, raw := range []string{`{"hosts":["tenant.example"],"since_hours":-1}`, `{"hosts":["tenant.example"],"limit":-1}`, `{bad`} {
		_, err := appsecBlocksHandler(context.Background(), json.RawMessage(raw))
		var ae *agentwire.AgentError
		if !errors.As(err, &ae) || ae.Code != agentwire.CodeInvalidArgument {
			t.Fatalf("params=%s err=%v", raw, err)
		}
	}
	buf := &appsecBlockBuffer{max: 3}
	if _, err := buf.Write([]byte("large")); err == nil {
		t.Fatal("unbounded cscli output accepted")
	}
}
