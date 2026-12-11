// Package api — server-status aggregator (M31, ADR-0065).
//
// One REST endpoint, GET /admin/server-status, returns the whole admin
// dashboard envelope in one shot. Backend fans out to the agent in
// parallel via errgroup with a hard cap on concurrent calls + a per-call
// timeout. A slow sub-call doesn't block the whole envelope — it gets
// flagged `timeout: true` in its slice and the rest still render.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/errgroup"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/fsusage"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// AdminServerStatusHandlerConfig holds dependencies.
type AdminServerStatusHandlerConfig struct {
	Agent agent.AgentInterface
	// ServerSettings gates which optional-module services appear in the
	// Services card: a disabled module's units (mail → jabali-stalwart/
	// jabali-webmail, dns → pdns) are dropped so operators don't see inactive
	// noise for features they turned off. Nil ⇒ no filtering (show all).
	ServerSettings repository.ServerSettingsRepository
	// Redis is optional; when supplied the envelope includes the M14
	// notification dispatcher queue depths (main stream, DLQ, pending
	// consumer-group count). Nil ⇒ Queues is omitted.
	Redis *redis.Client
	// AppArmorAcks holds the AppArmor profiles an administrator acknowledged
	// in complain mode (GH #2078); the AppArmor alert leaves them out. Nil ⇒
	// every non-enforcing profile is named.
	AppArmorAcks repository.AppArmorModeAckRepository
	// BackupSchedules and BackupDestinations feed the "no backups" alert: a
	// server with no enabled schedule or no enabled destination takes no
	// backups at all. Nil ⇒ no such alert.
	BackupSchedules interface {
		List(ctx context.Context) ([]models.BackupSchedule, error)
	}
	BackupDestinations interface {
		ListEnabled(ctx context.Context) ([]models.BackupDestination, error)
	}
}

// RegisterAdminServerStatusRoutes mounts GET /admin/server-status.
// RequireAdmin gates the route. M31, ADR-0065.
func RegisterAdminServerStatusRoutes(g *gin.RouterGroup, cfg AdminServerStatusHandlerConfig) {
	if cfg.Agent == nil {
		return
	}
	h := &adminServerStatusHandler{cfg: cfg, cache: newStatusCache()}
	grp := g.Group("/admin/server-status")
	grp.Use(middleware.RequireAdmin())
	grp.GET("", h.get)
	// JAB-373 AC #7: read-only per-slice cache counters. Same admin-gated
	// group, so it inherits RequireAdmin — no separate guard to keep in sync.
	grp.GET("/cache-metrics", h.cacheMetrics)
}

type adminServerStatusHandler struct {
	cfg AdminServerStatusHandlerConfig
	// cache is the JAB-373 per-slice TTL + singleflight cache. Created once
	// per handler (i.e. once per process at route registration), so it is
	// shared across every request and every admin tab/operator — that shared
	// scope is exactly what collapses the redundant agent fan-out.
	cache *statusCache
}

const (
	subCallTimeout = 5 * time.Second
	maxInFlight    = 8
)

// ServerStatusEnvelope is the shape returned to /admin/server-status. Sub-
// objects are pointers so a per-call failure can serialize as null
// rather than zero-valued (prevents the UI from rendering ghosts).
type ServerStatusEnvelope struct {
	AsOf       string               `json:"as_of"`
	Host       *json.RawMessage     `json:"host,omitempty"`
	CPU        *json.RawMessage     `json:"cpu,omitempty"`
	Network    *json.RawMessage     `json:"network,omitempty"`
	Services   *json.RawMessage     `json:"services,omitempty"`
	Processes  *json.RawMessage     `json:"processes,omitempty"`
	UserSlices *json.RawMessage     `json:"user_slices,omitempty"`
	Software   *json.RawMessage     `json:"software,omitempty"`
	Nginx      *json.RawMessage     `json:"nginx,omitempty"`
	Queues     *QueuesSlice         `json:"queues,omitempty"`
	Errors     map[string]string    `json:"errors,omitempty"`
	Meta       map[string]SliceMeta `json:"meta,omitempty"`
	Alerts     []ServerStatusAlert  `json:"alerts"`
}

// SliceMeta is the per-slice freshness envelope (JAB-373 AC #5). ObservedAt is
// when the served body was fetched from the agent (RFC3339). Stale is true when
// the body is a last-good value served because the most recent refresh failed;
// Error then carries that refresh's error. It is populated for every served
// slice — a fresh slice reports its observed_at with stale=false, which is the
// signal TTL tuning (migration step 5) reads. Stale bodies are display-only:
// they never feed alert synthesis.
type SliceMeta struct {
	ObservedAt string `json:"observed_at"`
	Stale      bool   `json:"stale,omitempty"`
	Error      string `json:"error,omitempty"`
}

// QueuesSlice is the M31.1 dispatcher-queue snapshot. All counters are
// best-effort; Redis hiccups surface as zeros + an entry in `errors`.
type QueuesSlice struct {
	NotificationsQueue   int64 `json:"notifications_queue"`
	NotificationsDLQ     int64 `json:"notifications_dlq"`
	NotificationsPending int64 `json:"notifications_pending"`
}

// ServerStatusAlert is one synthesized warning / critical row. Kind
// drives the UI icon; detail is human-readable. Step 4 will add link
// fields ("link": "/jabali-admin/updates") when applicable.
type ServerStatusAlert struct {
	Level  string `json:"level"` // "warning" | "critical"
	Kind   string `json:"kind"`  // "disk" | "service" | "load" | ...
	Detail string `json:"detail"`
}

func (h *adminServerStatusHandler) get(c *gin.Context) {
	ctx := c.Request.Context()
	now := time.Now().UTC()
	// JAB-373: the fixed Health projection. The admin header (mounted on EVERY
	// admin page, polling every 30s) renders only the synthesized alerts, which
	// derive solely from host/services/apparmor/nginx — NOT processes, software,
	// or user_slices. `?view=health` skips those three expensive slices
	// (system.processes walks every PID with a 200ms sample; software; user
	// slices), so the header never pays for data it doesn't show. Full Adapters
	// (Dashboard, Server Status page) omit the param and get everything; the
	// per-slice cache dedupes the shared slices across both.
	health := c.Query("view") == "health"

	type slot struct {
		name string
		data json.RawMessage
		err  error
	}

	// errgroup runs the sub-calls in parallel and waits for all to
	// finish (or fail). We don't actually want errors to abort siblings
	// — every fan-out has its own deadline + we record the error per
	// slot rather than escalating, so the final envelope has every
	// available slice plus an `errors` map.
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(maxInFlight)

	var (
		mu sync.Mutex
		// results holds every displayable slice body — fresh AND stale
		// last-good (AC #5) — and feeds the envelope's slice fields. fresh
		// holds ONLY freshly-fetched bodies and is the map alert synthesis
		// reads, so a stale last-good value is shown but never drives an
		// alert. meta carries each served slice's observed_at / stale / error.
		results = map[string]json.RawMessage{}
		fresh   = map[string]json.RawMessage{}
		errMap  = map[string]string{}
		meta    = map[string]SliceMeta{}
	)

	// JAB-373: each slice goes through the process-wide per-slice TTL +
	// singleflight cache. A slice fresh within its ttl serves the last
	// snapshot with zero agent calls; concurrent misses for the same slice
	// collapse to one refresh. The agent call runs on a detached (background)
	// context so a cancelled poller cannot abort a refresh that other pollers
	// are blocked on — the per-call deadline still bounds it.
	call := func(name, cmd string, params any, ttl time.Duration) {
		g.Go(func() error {
			res := h.cache.get(name, ttl, func() (json.RawMessage, error) {
				subCtx, cancel := detachedTimeout(subCallTimeout)
				defer cancel()
				return h.cfg.Agent.Call(subCtx, cmd, params)
			})
			mu.Lock()
			defer mu.Unlock()
			// Hard failure — the refresh failed AND there was no last-good
			// value inside the stale window. Keep the pre-JAB-373 best-effort
			// contract exactly: slice absent, error recorded, no meta.
			if res.err != nil && !res.stale {
				if errors.Is(res.err, context.DeadlineExceeded) {
					errMap[name] = "timeout"
				} else {
					errMap[name] = res.err.Error()
				}
				return nil
			}
			// Fresh or stale last-good: the body is displayable. A stale body
			// ALSO keeps its error entry, so `errors` and alert synthesis
			// behave exactly as before (the failed refresh still surfaces).
			// Only fresh bodies go into `fresh`, which alert synthesis reads —
			// stale data is display-only and must never invent or mask an alert.
			m := SliceMeta{ObservedAt: res.observedAt.UTC().Format(time.RFC3339), Stale: res.stale}
			if res.stale {
				if errors.Is(res.err, context.DeadlineExceeded) {
					errMap[name] = "timeout"
				} else {
					errMap[name] = res.err.Error()
				}
				m.Error = errMap[name]
			} else {
				fresh[name] = res.raw
			}
			results[name] = res.raw
			meta[name] = m
			return nil
		})
	}

	call("host", "system.info", nil, ttlHost)
	call("cpu", "system.cpu_usage", nil, ttlCPU)
	call("network", "system.network", nil, ttlNetwork)
	if !health {
		call("processes", "system.processes", nil, ttlProcesses)
	}
	call("services", "system.service_details", nil, ttlServices)
	if !health {
		call("user_slices", "system.user_slices", nil, ttlUserSlices)
		call("software", "system.software", nil, ttlSoftware)
	}
	// nginx.status, NOT nginx.test: this envelope is polled every few
	// seconds from any open admin tab, and `nginx -t` recompiles every
	// vhost plus the whole CrowdSec AppSec/CRS rule set (~19s at >60% CPU
	// on such hosts) — so the poller alone kept a core busy. nginx.status
	// asks systemd for the unit state instead (sub-50ms) and is the verb
	// that was added for exactly this caller. It is also the semantically
	// correct check: the alert below says "nginx service not running",
	// which is liveness, while nginx.test answers config validity — a
	// config typo used to raise a misleading "not running" critical.
	// nginx.test remains the gate for nginx.reload, where it belongs.
	call("nginx", "nginx.status", nil, ttlNginx)

	// JAB-379: lightweight AppArmor profile-mode summary (no audit scrape) so
	// synthesizeAlerts can warn when a jabali profile is complain/missing/
	// unconfined rather than enforce. security.apparmor.summary is the cheap
	// verb built for this poller — the full security.apparmor.status scrapes an
	// 8MB audit tail and must not run on the 5s dashboard cadence.
	call("apparmor", "security.apparmor.summary", nil, ttlAppArmor)

	// M31.1 — Redis queue depths run in parallel with the agent calls.
	// Three XLEN/XPending pipelines, each with its own short timeout so
	// a Redis hiccup never delays the whole envelope.
	var queues *QueuesSlice
	if h.cfg.Redis != nil {
		g.Go(func() error {
			subCtx, cancel := context.WithTimeout(gctx, subCallTimeout)
			defer cancel()
			pipe := h.cfg.Redis.Pipeline()
			qLen := pipe.XLen(subCtx, notifications.StreamQueue)
			dlqLen := pipe.XLen(subCtx, notifications.StreamDLQ)
			pending := pipe.XPending(subCtx, notifications.StreamQueue, notifications.ConsumerGroup)
			// NOGROUP (missing consumer group / stream) is not a real error to
			// surface: it just means the notifications queue is uninitialized —
			// a fresh box, or a Redis wipe that Publish/Read self-heal. XLen
			// tolerates the missing key (returns 0); only XPending errors. Treat
			// it like redis.Nil and report zeros instead of a scary status banner.
			if _, err := pipe.Exec(subCtx); err != nil && !errors.Is(err, redis.Nil) && !strings.Contains(err.Error(), "NOGROUP") {
				mu.Lock()
				errMap["queues"] = err.Error()
				mu.Unlock()
				return nil
			}
			slice := &QueuesSlice{
				NotificationsQueue: qLen.Val(),
				NotificationsDLQ:   dlqLen.Val(),
			}
			if pending.Err() == nil && pending.Val() != nil {
				slice.NotificationsPending = pending.Val().Count
			}
			mu.Lock()
			queues = slice
			mu.Unlock()
			return nil
		})
	}

	_ = g.Wait()

	env := ServerStatusEnvelope{
		AsOf:   now.Format(time.RFC3339),
		Alerts: []ServerStatusAlert{},
	}
	if len(errMap) > 0 {
		env.Errors = errMap
	}
	if len(meta) > 0 {
		env.Meta = meta
	}
	if v, ok := results["host"]; ok {
		raw := v
		env.Host = &raw
	}
	if v, ok := results["cpu"]; ok {
		raw := v
		env.CPU = &raw
	}
	if v, ok := results["network"]; ok {
		raw := v
		env.Network = &raw
	}
	if v, ok := results["processes"]; ok {
		raw := v
		env.Processes = &raw
	}
	if v, ok := results["services"]; ok {
		raw := h.filterModuleServices(ctx, v)
		env.Services = &raw
	}
	if v, ok := results["user_slices"]; ok {
		raw := v
		env.UserSlices = &raw
	}
	if v, ok := results["software"]; ok {
		raw := v
		env.Software = &raw
	}
	if v, ok := results["nginx"]; ok {
		raw := v
		env.Nginx = &raw
	}
	if queues != nil {
		env.Queues = queues
	}

	// A failed or stopped unit of a feature an administrator turned off
	// raises no alert (GH #2749). Settings that can't be read keep them all.
	if v, ok := fresh["services"]; ok && h.cfg.ServerSettings != nil {
		if s, err := h.cfg.ServerSettings.Get(ctx); err == nil {
			fresh["services"] = dropFeatureOffServices(v, s)
		}
	}

	// AC #5 invariant: alert synthesis reads `fresh` (freshly-fetched slices),
	// never `results` (which now also carries stale last-good bodies). Stale
	// data is display-only — feeding it here would let a 3-minute-old snapshot
	// raise a phantom outage or paper over a real one. The failed refresh still
	// reaches alerts through errMap, exactly as before.
	env.Alerts = synthesizeAlerts(fresh, errMap, h.appArmorAcks(ctx, fresh["apparmor"]))
	if queues != nil {
		// Queue-depth alerts: a permanently-growing main stream means the
		// dispatcher is stuck; a DLQ above zero means at least one
		// envelope hit retry cap. Thresholds are intentionally low —
		// admins want to notice these immediately on the dashboard.
		if queues.NotificationsDLQ > 0 {
			noun := "entries"
			if queues.NotificationsDLQ == 1 {
				noun = "entry"
			}
			env.Alerts = append(env.Alerts, ServerStatusAlert{
				Level: "warning", Kind: "queue",
				Detail: "notification DLQ has " + formatInt64(queues.NotificationsDLQ) + " " + noun,
			})
		}
		if queues.NotificationsQueue > 1000 {
			env.Alerts = append(env.Alerts, ServerStatusAlert{
				Level: "critical", Kind: "queue",
				Detail: "notification queue backlog > 1000 (dispatcher stuck?)",
			})
		}
	}
	if a := h.backupAlert(ctx); a != nil {
		env.Alerts = append(env.Alerts, *a)
	}
	// JAB-179: the public demo must not expose the host fingerprint — hostname,
	// internal IP, kernel, CPU model, disk sizes, exact software versions (a
	// ready-made CVE list), or the process/user-slice lists. Rebuild an
	// ALLOWLISTED envelope keeping only service health, alerts and queue
	// counts, so a slice added later is dropped by default (fail closed).
	if DemoRedactionEnabled() {
		env = ServerStatusEnvelope{
			AsOf:     env.AsOf,
			Services: env.Services,
			Queues:   env.Queues,
			Alerts:   env.Alerts,
			Errors:   env.Errors,
		}
	}
	c.JSON(http.StatusOK, env)
}

// backupAlert warns when the server takes no backups: no enabled schedule, or
// no enabled destination to send them to. A list that can't be read raises
// nothing, so a database hiccup is never reported as missing backups.
func (h *adminServerStatusHandler) backupAlert(ctx context.Context) *ServerStatusAlert {
	if h.cfg.BackupSchedules == nil || h.cfg.BackupDestinations == nil {
		return nil
	}
	dests, err := h.cfg.BackupDestinations.ListEnabled(ctx)
	if err != nil {
		return nil
	}
	schedules, err := h.cfg.BackupSchedules.List(ctx)
	if err != nil {
		return nil
	}
	scheduled := false
	for _, s := range schedules {
		if s.Enabled {
			scheduled = true
			break
		}
	}
	if scheduled && len(dests) > 0 {
		return nil
	}
	return &ServerStatusAlert{
		Level:  "warning",
		Kind:   "backup",
		Detail: "no backups are scheduled — add a destination and a schedule under Backups",
	}
}

// cacheMetrics serves GET /admin/server-status/cache-metrics (JAB-373 AC #7):
// a read-only snapshot of the per-slice Host Observation Snapshot cache
// counters — hit, miss, refresh, stale_serve, and refresh latency
// (count/total/last/max ms) per slice. This is the in-process source of truth
// for cache behaviour and what migration step 5 tunes the TTLs from. A
// Prometheus /metrics export is a separate maintainer decision and is not
// built here.
func (h *adminServerStatusHandler) cacheMetrics(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"slices": h.cache.snapshot()})
}

// synthesizeAlerts turns raw sub-results into operator-visible alerts.
// Threshold rules are intentionally conservative — Step 1 ships a
// minimum that catches obvious failures; Step 4 will extend with
// service-specific rules and a link to the relevant remediation page.
//
// INVARIANT (JAB-373 Health projection): alerts must derive ONLY from the
// host, services, apparmor and nginx slices. The admin header badge fetches
// `?view=health`, which OMITS the processes, software and user_slices slices
// to stay cheap on every admin page. If you add an alert sourced from one of
// those three (e.g. a zombie-process or pending-update alert), the header will
// silently never show it — add it to the Health projection's slice set in
// get() (server_status.go) too, or the badge and the full-page banner diverge.
//
// acked maps an AppArmor profile to the mode an administrator acknowledged it
// in (GH #2078). A profile in complain mode with a complain acknowledgement is
// left out of the AppArmor alert; nothing else is. nil means none.
func synthesizeAlerts(results map[string]json.RawMessage, errMap map[string]string, acked map[string]string) []ServerStatusAlert {
	// Init non-nil: a HEALTHY server produces no alerts, and a nil slice marshals
	// as JSON `null`, not `[]` (feedback_go_nil_slice_json_null_spa_crash). The SPA
	// guards `alerts` with `?? []`, but non-SPA API clients (jabali-mcp,
	// integrations, curl) get `null` and break on a list operation. Return `[]`.
	alerts := []ServerStatusAlert{}

	for name, msg := range errMap {
		if name == "nginx" {
			// nginx unit isn't "active" — either crashed, masked, or
			// stuck reloading. Whole-vhost outage on the box. Self-heal
			// path: `jabali repair --auto` (nginx-service-down detector).
			alerts = append(alerts, ServerStatusAlert{
				Level:  "critical",
				Kind:   "nginx",
				Detail: "nginx service not running — run `jabali repair --auto`: " + msg,
			})
			continue
		}
		if name == "apparmor" {
			// JAB-379: degraded-observability must fail SILENT. A missing
			// security.apparmor.summary verb (agent/panel version skew, trimmed
			// update path) would otherwise raise a persistent false "agent
			// sub-call failed" banner every 5s until both binaries align. Don't
			// alert on the alerting mechanism's own unavailability.
			continue
		}
		alerts = append(alerts, ServerStatusAlert{
			Level:  "warning",
			Kind:   "agent",
			Detail: "agent sub-call '" + name + "': " + msg,
		})
	}

	// JAB-379: degraded-AppArmor alert. Warn (not critical — nothing is down)
	// when a jabali profile is loaded but NOT enforcing: a fresh install still
	// in its complain soak, or a profile the flip-mature timer hasn't promoted
	// (or was blocked from promoting by a denial). Excluded on purpose:
	//   - enforce      — the desired state
	//   - kernel-gated — working-as-designed on kernels without unix mediation;
	//                    the agent already labels these, alerting is a false alarm
	//   - enabled=false — a no-AppArmor host would otherwise show a permanent,
	//                     unactionable banner
	if rawAA, ok := results["apparmor"]; ok {
		var payload struct {
			Enabled  bool `json:"enabled"`
			Profiles []struct {
				Name string `json:"name"`
				Mode string `json:"mode"`
			} `json:"profiles"`
		}
		if err := json.Unmarshal(rawAA, &payload); err == nil && payload.Enabled {
			degraded := []string{}
			for _, p := range payload.Profiles {
				switch p.Mode {
				case "complain", "missing", "unconfined":
					if appArmorAcknowledged(p.Mode, acked[p.Name]) {
						continue
					}
					degraded = append(degraded, p.Name+" ("+p.Mode+")")
				}
			}
			if len(degraded) > 0 {
				sort.Strings(degraded) // deterministic order for the banner + tests
				noun := "profiles"
				if len(degraded) == 1 {
					noun = "profile"
				}
				alerts = append(alerts, ServerStatusAlert{
					Level: "warning", Kind: "apparmor",
					Detail: formatInt64(int64(len(degraded))) + " AppArmor " + noun +
						" not enforcing: " + strings.Join(degraded, ", "),
				})
			}
		}
	}

	// Failed services → critical. Inactive services → critical only if
	// the unit is meant to be running on this host (UnitFileState ∈
	// {enabled, enabled-runtime, static, alias}). Lazy-started units
	// (e.g. jabali-webmail starts on the first domain.email_enable)
	// stay disabled until needed; flagging them inactive-critical
	// shows a permanent red banner on hosts with no mail domains.
	if rawSvc, ok := results["services"]; ok {
		var payload struct {
			Services []struct {
				Unit          string `json:"unit"`
				Active        string `json:"active"`
				LoadState     string `json:"load_state"`
				UnitFileState string `json:"unit_file_state"`
			} `json:"services"`
		}
		if err := json.Unmarshal(rawSvc, &payload); err == nil {
			for _, svc := range payload.Services {
				if svc.LoadState == "masked" {
					continue
				}
				if svc.Active == "failed" {
					alerts = append(alerts, ServerStatusAlert{
						Level: "critical", Kind: "service",
						Detail: svc.Unit + " is failed",
					})
					continue
				}
				if svc.Active == "inactive" && unitShouldBeRunning(svc.UnitFileState) {
					alerts = append(alerts, ServerStatusAlert{
						Level: "critical", Kind: "service",
						Detail: svc.Unit + " is inactive",
					})
				}
			}
		}
	}

	// Disk usage thresholds: >= 80% warning, >= 95% critical, of df's Use%
	// (fsusage.UsedPercent, GH #2029). Disk data lives inside system.info →
	// host.partitions.
	if rawHost, ok := results["host"]; ok {
		var payload struct {
			Partitions []struct {
				MountPoint string `json:"mount_point"`
				TotalBytes uint64 `json:"total_bytes"`
				UsedBytes  uint64 `json:"used_bytes"`
				FreeBytes  uint64 `json:"free_bytes"`
			} `json:"partitions"`
			LoadAvg  [3]float64 `json:"load_avg"`
			CPUCount int        `json:"cpu_count"`
		}
		if err := json.Unmarshal(rawHost, &payload); err == nil {
			for _, p := range payload.Partitions {
				if p.TotalBytes == 0 {
					continue
				}
				pct := fsusage.UsedPercent(p.UsedBytes, p.FreeBytes)
				switch {
				case pct >= 95:
					alerts = append(alerts, ServerStatusAlert{
						Level: "critical", Kind: "disk",
						Detail: p.MountPoint + " is full (≥95%)",
					})
				case pct >= 80:
					alerts = append(alerts, ServerStatusAlert{
						Level: "warning", Kind: "disk",
						Detail: p.MountPoint + " over 80% used",
					})
				}
			}
			if payload.CPUCount > 0 && payload.LoadAvg[0] > float64(payload.CPUCount)*2 {
				alerts = append(alerts, ServerStatusAlert{
					Level: "warning", Kind: "load",
					Detail: "1m load avg exceeds 2× CPU count",
				})
			}
		}
	}

	return alerts
}

// formatInt64 keeps queue alert detail text dependency-free.
func formatInt64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := false
	if n < 0 {
		neg = true
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// unitShouldBeRunning returns true when a systemd unit's UnitFileState
// indicates the operator expects it to be active. "disabled" /
// "indirect" / "" all signal a unit that's intentionally idle (in this
// repo, the reconciler enables it lazily on first use, e.g.
// jabali-webmail on the first domain.email_enable).
func unitShouldBeRunning(unitFileState string) bool {
	switch unitFileState {
	case "enabled", "enabled-runtime", "static", "alias":
		return true
	}
	return false
}

// moduleGatedUnits maps an optional-module systemd unit to the ServerSettings
// flag that must be ON for it to appear in the Services card (JAB request: hide
// disabled modules' services). Everything not listed here is core → always shown.
var moduleGatedUnits = map[string]func(*models.ServerSettings) bool{
	"jabali-stalwart.service": func(s *models.ServerSettings) bool { return s.MailEnabled },
	"jabali-webmail.service":  func(s *models.ServerSettings) bool { return s.MailEnabled },
	"pdns.service":            func(s *models.ServerSettings) bool { return s.DNSEnabled },
}

// filterModuleServices drops services whose owning module is disabled. Relays
// the raw payload unchanged when settings can't be loaded or nothing is gated,
// so a settings hiccup never blanks the Services card.
func (h *adminServerStatusHandler) filterModuleServices(ctx context.Context, raw json.RawMessage) json.RawMessage {
	if h.cfg.ServerSettings == nil {
		return raw
	}
	settings, err := h.cfg.ServerSettings.Get(ctx)
	if err != nil || settings == nil {
		return raw
	}
	var payload struct {
		Services []map[string]any `json:"services"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return raw
	}
	kept := payload.Services[:0]
	for _, svc := range payload.Services {
		unit, _ := svc["unit"].(string)
		// Capability-aware: a unit that isn't installed on this host, or was
		// masked because its module is off (e.g. pdns on a no-DNS install —
		// GH #447), shouldn't be reported as a failed/down service. Matches
		// the dashboard health path (normalizeServiceHealth in automation.go).
		if ls, _ := svc["load_state"].(string); ls == "masked" || ls == "not-found" {
			continue
		}
		if gate, ok := moduleGatedUnits[unit]; ok && !gate(settings) {
			continue // owning module is off — hide it
		}
		kept = append(kept, svc)
	}
	payload.Services = kept
	out, err := json.Marshal(payload)
	if err != nil {
		return raw
	}
	return out
}

// dropFeatureOffServices removes from a system.service_details payload the
// units of features turned off (models.ServerSettings.UnitFeatureOff), for
// alert synthesis. Relays the payload unchanged when it can't be parsed.
func dropFeatureOffServices(raw json.RawMessage, s *models.ServerSettings) json.RawMessage {
	var payload struct {
		Services []map[string]any `json:"services"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return raw
	}
	kept := payload.Services[:0]
	for _, svc := range payload.Services {
		if unit, _ := svc["unit"].(string); !s.UnitFeatureOff(unit) {
			kept = append(kept, svc)
		}
	}
	payload.Services = kept
	out, err := json.Marshal(payload)
	if err != nil {
		return raw
	}
	return out
}

// appArmorAcks returns the acknowledged AppArmor profiles that still hold for
// the freshly read summary (GH #2078); see currentAppArmorAcks.
func (h *adminServerStatusHandler) appArmorAcks(ctx context.Context, summary json.RawMessage) map[string]string {
	return currentAppArmorAcks(ctx, h.cfg.AppArmorAcks, summary)
}
