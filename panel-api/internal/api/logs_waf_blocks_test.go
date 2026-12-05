package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type wafLogDomains struct {
	repository.DomainRepository
	rows  []models.Domain
	err   error
	calls int
}

func (d *wafLogDomains) ListByUserID(_ context.Context, user string, opts repository.ListOptions) ([]models.Domain, int64, error) {
	d.calls++
	if d.err != nil {
		return nil, 0, d.err
	}
	rows := []models.Domain{}
	for _, row := range d.rows {
		if row.UserID == user {
			rows = append(rows, row)
		}
	}
	total := int64(len(rows))
	if opts.Offset >= len(rows) {
		return []models.Domain{}, total, nil
	}
	rows = rows[opts.Offset:]
	if opts.Limit > 0 && len(rows) > opts.Limit {
		rows = rows[:opts.Limit]
	}
	return rows, total, nil
}

type wafLogModes struct {
	repository.CRSHostModeRepository
	rows []models.CRSHostMode
	err  error
}

func (m wafLogModes) List(context.Context) ([]models.CRSHostMode, error) { return m.rows, m.err }

type wafLogAgent struct {
	raw   json.RawMessage
	err   error
	calls [][]string
}

func (a *wafLogAgent) Call(ctx context.Context, verb string, params any) (json.RawMessage, error) {
	if verb != "security.crowdsec.appsec.blocks" {
		return nil, fmt.Errorf("unexpected verb %s", verb)
	}
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > 61*time.Second {
		return nil, errors.New("missing bounded deadline")
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	var p struct {
		Hosts      []string `json:"hosts"`
		SinceHours int      `json:"since_hours"`
		Limit      int      `json:"limit"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.SinceHours != 168 || p.Limit != 200 {
		return nil, errors.New("unexpected window or limit")
	}
	a.calls = append(a.calls, p.Hosts)
	return a.raw, a.err
}

func wafConfig() (LogHandlerConfig, *wafLogAgent) {
	ag := &wafLogAgent{raw: json.RawMessage(`{"blocks":[],"since_hours":168}`)}
	return LogHandlerConfig{Domains: &wafLogDomains{rows: []models.Domain{
		{Name: "tenant-a.example", UserID: "A", CreatedAt: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)},
		{Name: "tenant-b.example", UserID: "B", CreatedAt: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)},
	}}, CRSHostModes: wafLogModes{}, Agent: ag}, ag
}
func wafGet(cfg LogHandlerConfig, user string, admin bool, query string) *httptest.ResponseRecorder {
	r := phpTailRouter(user, admin, cfg)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/logs/waf-blocks"+query, nil))
	return w
}
func wafBody(t *testing.T, w *httptest.ResponseRecorder) struct {
	Data        []wafBlock `json:"data"`
	Total       int        `json:"total"`
	Page        int        `json:"page"`
	PageSize    int        `json:"page_size"`
	DetectHosts []string   `json:"detect_hosts"`
	ScanCapped  bool       `json:"scan_capped"`
	SinceHours  int        `json:"since_hours"`
} {
	t.Helper()
	var body struct {
		Data        []wafBlock `json:"data"`
		Total       int        `json:"total"`
		Page        int        `json:"page"`
		PageSize    int        `json:"page_size"`
		DetectHosts []string   `json:"detect_hosts"`
		ScanCapped  bool       `json:"scan_capped"`
		SinceHours  int        `json:"since_hours"`
	}
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestWAFBlocksTenantIsolation(t *testing.T) {
	for _, admin := range []bool{false, true} {
		t.Run(fmt.Sprintf("admin=%v", admin), func(t *testing.T) {
			cfg, ag := wafConfig()
			ag.raw = json.RawMessage(`{"blocks":[
   {"time":"2026-12-01T17:00:00Z","host":"tenant-a.example","path":"/a","rules":[],"action":"blocked"},
   {"time":"2026-12-01T17:00:00Z","host":"tenant-b.example","path":"/b","rules":[],"action":"blocked"},
   {"time":"2026-12-01T17:00:00Z","host":"www.tenant-a.example","path":"/www","rules":[],"action":"blocked"}
  ],"scan_capped":true,"since_hours":168}`)
			w := wafGet(cfg, "A", admin, "")
			body := wafBody(t, w)
			if len(ag.calls) != 1 || !reflect.DeepEqual(ag.calls[0], []string{"tenant-a.example", "www.tenant-a.example"}) {
				t.Fatalf("agent hosts=%v", ag.calls)
			}
			if len(body.Data) != 2 || strings.Contains(w.Body.String(), "tenant-b.example") {
				t.Fatalf("tenant leak or missing rows: %s", w.Body.String())
			}
			if body.Page != 1 || body.PageSize != 2 || body.Total != 2 || !body.ScanCapped || body.SinceHours != 168 {
				t.Fatal(body)
			}
			before := len(ag.calls)
			empty := wafGet(cfg, "A", admin, "?host=")
			if empty.Code != 404 || len(ag.calls) != before {
				t.Fatalf("empty host broadened the scan: status=%d calls=%v", empty.Code, ag.calls)
			}
			w = wafGet(cfg, "A", admin, "?host=tenant-b.example")
			if w.Code != 404 || strings.TrimSpace(w.Body.String()) != `{"error":"not_found"}` || len(ag.calls) != before {
				t.Fatalf("foreign host: status=%d calls=%v body=%s", w.Code, ag.calls, w.Body.String())
			}
			w = wafGet(cfg, "A", admin, "?host=www.tenant-a.example")
			body = wafBody(t, w)
			if !reflect.DeepEqual(ag.calls[len(ag.calls)-1], []string{"www.tenant-a.example"}) || len(body.Data) != 1 || body.Data[0].Host != "www.tenant-a.example" {
				t.Fatalf("www narrowing: calls=%v body=%s", ag.calls, w.Body.String())
			}
		})
	}
}

func TestWAFBlocksHostParamNormalised(t *testing.T) {
	cfg, ag := wafConfig()
	ag.raw = json.RawMessage(`{"blocks":[{"time":"2026-12-01T17:00:00Z","host":"tenant-a.example","path":"/a","rules":[],"action":"blocked"}]}`)
	body := wafBody(t, wafGet(cfg, "A", false, "?host=%20Tenant-A.Example%20"))
	if len(ag.calls) != 1 || !reflect.DeepEqual(ag.calls[0], []string{"tenant-a.example"}) {
		t.Fatalf("agent hosts=%v", ag.calls)
	}
	if len(body.Data) != 1 || body.Data[0].Host != "tenant-a.example" {
		t.Fatalf("body=%+v", body)
	}
}

func TestWAFBlocksStrip(t *testing.T) {
	cfg, ag := wafConfig()
	ag.raw = json.RawMessage(`{"blocks":[{"time":"2026-12-01T17:00:00Z","host":"tenant-a.example","path":"/safe?id=1 UNION#secret","rules":[{"id":"942100","message":"SQL injection","data":"nested-secret"}],"action":"blocked","source_ip":"203.0.113.7","query":"private-query","data":"Matched Data","headers":{"user-agent":"private-agent"}}]}`)
	w := wafGet(cfg, "A", false, "")
	body := wafBody(t, w)
	if len(body.Data) != 1 || body.Data[0].Path != "/safe" {
		t.Fatal(w.Body.String())
	}
	for _, secret := range []string{"source_ip", "203.0.113.7", "query", "private-query", "data\":\"Matched", "Matched Data", "headers", "private-agent", "?id=", "UNION", "nested-secret"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Errorf("leaked %q in %s", secret, w.Body.String())
		}
	}
	ag.raw = json.RawMessage(strings.ReplaceAll(string(ag.raw), "/safe?id=1 UNION#secret", "/safe#fragment"))
	body = wafBody(t, wafGet(cfg, "A", false, ""))
	if body.Data[0].Path != "/safe" {
		t.Fatal("fragment was not stripped")
	}
}

func TestWAFBlocksDetect(t *testing.T) {
	cfg, ag := wafConfig()
	cfg.CRSHostModes = wafLogModes{rows: []models.CRSHostMode{
		{Host: "www.tenant-a.example", Mode: "detect"},
		{Host: "tenant-a.example", Mode: "detect"},
		{Host: "tenant-b.example", Mode: "detect"},
	}}
	ag.raw = json.RawMessage(`{"blocks":[
  {"time":"2026-12-01T17:00:00Z","host":"tenant-a.example","path":"/virtual-patch","rules":[{"id":"9500001","message":"Virtual patch"}],"action":"blocked"},
  {"time":"2026-11-30T17:00:00Z","host":"www.tenant-a.example","path":"/older-block","rules":[{"id":"942100","message":"SQL injection"}],"action":"blocked"},
  {"time":"2026-12-01T17:00:00Z","host":"tenant-b.example","path":"/foreign","rules":[],"action":"blocked"}
 ]}`)
	body := wafBody(t, wafGet(cfg, "A", false, ""))
	wantHosts := []string{"tenant-a.example", "www.tenant-a.example"}
	if !reflect.DeepEqual(body.DetectHosts, wantHosts) {
		t.Fatalf("detect hosts=%v", body.DetectHosts)
	}
	if len(ag.calls) != 1 || !reflect.DeepEqual(ag.calls[0], wantHosts) {
		t.Fatalf("detect hosts excluded from agent call: %v", ag.calls)
	}
	if len(body.Data) != 2 || body.Data[0].Path != "/virtual-patch" || body.Data[0].Rules[0].ID != "9500001" || body.Data[1].Path != "/older-block" {
		t.Fatalf("detect host blocks hidden: %+v", body.Data)
	}
}

func TestWAFBlocksAllDomains(t *testing.T) {
	for _, count := range []int{25, 225} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			cfg, ag := wafConfig()
			repo := &wafLogDomains{}
			want := []string{}
			for i := 0; i < count; i++ {
				name := fmt.Sprintf("site%03d.example", i)
				repo.rows = append(repo.rows, models.Domain{Name: name, UserID: "A"})
				want = append(want, name, "www."+name)
			}
			cfg.Domains = repo
			wafBody(t, wafGet(cfg, "A", false, ""))
			sort.Strings(want)
			if len(ag.calls) != 1 || !reflect.DeepEqual(ag.calls[0], want) {
				t.Fatalf("sent %d hosts, want %d", len(ag.calls[0]), len(want))
			}
			if count == 225 && repo.calls != 2 {
				t.Fatalf("repository pages=%d", repo.calls)
			}
		})
	}
}

func TestWAFBlocksNameReuse(t *testing.T) {
	cfg, ag := wafConfig()
	ag.raw = json.RawMessage(`{"blocks":[
  {"time":"2026-11-28T23:59:59Z","host":"tenant-a.example","path":"/old-owner","rules":[],"action":"blocked"},
  {"time":"2026-11-28T23:59:59Z","host":"www.tenant-a.example","path":"/old-www","rules":[],"action":"blocked"},
  {"time":"2026-11-29T00:00:01Z","host":"tenant-a.example","path":"/new-owner","rules":[],"action":"blocked"}
 ]}`)
	body := wafBody(t, wafGet(cfg, "A", false, ""))
	if len(body.Data) != 1 || body.Data[0].Path != "/new-owner" {
		t.Fatalf("old owner exposed: %+v", body.Data)
	}
}

func TestWAFBlocksErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*LogHandlerConfig, *wafLogAgent)
		status int
	}{
		{"no domains", func(c *LogHandlerConfig, _ *wafLogAgent) { c.Domains = nil }, 503},
		{"no modes", func(c *LogHandlerConfig, _ *wafLogAgent) { c.CRSHostModes = nil }, 503},
		{"no agent", func(c *LogHandlerConfig, _ *wafLogAgent) { c.Agent = nil }, 503},
		{"domain read", func(c *LogHandlerConfig, _ *wafLogAgent) {
			c.Domains = &wafLogDomains{err: errors.New("database unavailable")}
		}, 503},
		{"mode read", func(c *LogHandlerConfig, _ *wafLogAgent) {
			c.CRSHostModes = wafLogModes{err: errors.New("database unavailable")}
		}, 503},
		{"agent failure", func(_ *LogHandlerConfig, a *wafLogAgent) { a.err = errors.New("LAPI unavailable") }, 502},
		{"agent timeout", func(_ *LogHandlerConfig, a *wafLogAgent) { a.err = context.DeadlineExceeded }, 504},
		{"bad JSON", func(_ *LogHandlerConfig, a *wafLogAgent) { a.raw = json.RawMessage(`{bad`) }, 502},
		{"missing blocks", func(_ *LogHandlerConfig, a *wafLogAgent) { a.raw = json.RawMessage(`{}`) }, 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, ag := wafConfig()
			tc.change(&cfg, ag)
			w := wafGet(cfg, "A", false, "")
			if w.Code != tc.status || strings.TrimSpace(w.Body.String()) != `{"error":"waf_blocks_unavailable"}` {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}

func TestWAFBlocksRateLimit(t *testing.T) {
	cfg, ag := wafConfig()
	cfg.StrictRateLimit = func(c *gin.Context) { c.AbortWithStatusJSON(429, gin.H{"error": "rate_limited"}) }
	w := wafGet(cfg, "A", false, "")
	if w.Code != 429 || len(ag.calls) != 0 {
		t.Fatalf("status=%d calls=%v", w.Code, ag.calls)
	}
}

// Cross-test GH #2640: a domain the caller owns with waf_detect=1 must appear
// in detect_hosts as both its name and www.name. This drives the real
// CRSHostModeRepository.List union (stored rows + domain switches) over a
// sqlmock-backed GORM DB, not the wafLogModes fake.
func TestWAFBlocksDetectFromDomainSwitch(t *testing.T) {
	db, mock, raw := newCountsMockDB(t)
	defer raw.Close()
	mock.ExpectQuery("SELECT \\* FROM `crs_host_modes` ORDER BY host asc").
		WillReturnRows(sqlmock.NewRows([]string{"id", "host", "mode", "note", "created_at", "updated_at"}))
	mock.ExpectQuery("SELECT .*name.* FROM `domains` WHERE waf_detect = \\? ORDER BY name asc").
		WithArgs(true).
		WillReturnRows(sqlmock.NewRows([]string{"name"}).AddRow("tenant-a.example"))

	cfg, _ := wafConfig()
	cfg.CRSHostModes = repository.NewCRSHostModeRepository(db)
	body := wafBody(t, wafGet(cfg, "A", false, ""))
	want := []string{"tenant-a.example", "www.tenant-a.example"}
	if !reflect.DeepEqual(body.DetectHosts, want) {
		t.Fatalf("detect hosts from the domain switch=%v, want %v", body.DetectHosts, want)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
