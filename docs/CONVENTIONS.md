# Jabali Conventions

Repo-wide patterns every contributor follows. These are descriptive: they codify what the codebase already does so new features slot in without bikeshedding. Deviations need an ADR.

If this file and a matching ADR disagree, the ADR wins — but open a PR to fix this file.

---

## Security over functionality — non-negotiable

Security hardening is never sacrificed to make a feature work. If a sandbox, drop-privilege, or namespace-isolation directive is blocking a workflow, **change the workflow**, do not loosen the hardening.

Concrete rules every contributor follows:

- **Do not remove `PrivateTmp=`, `ProtectSystem=`, `ProtectKernelTunables=`, `NoNewPrivileges=`, `CapabilityBoundingSet=`, `AmbientCapabilities=`, or any other systemd hardening already present on a unit** to unblock a feature. The `jabali-panel` unit has `PrivateTmp=true`; preserve it. The `jabali-agent` unit deliberately leaves `PrivateTmp`, `ProtectKernel*`, and `ProtectControlGroups` off because those settings break its D-Bus authentication with systemd. Agent app installers stage upstream tarballs in `/var/lib/jabali-agent-staging/` so the `systemd-run --uid` extraction command can read the files written by the installer (`panel-agent/internal/commands/staging_tmp.go`).
- **Do not widen a file's mode (0755 on a dir that should be 0700, `chmod a+r` on root-owned state) to let a handler work.** Re-evaluate who should own it and use the privilege-drop path (e.g. `systemd-run --uid=<user>`) with appropriately-scoped paths.
- **Do not add `-k`/`--insecure` to curl, `InsecureSkipVerify: true` to Go HTTP clients, or disable a firewall rule** "just to test". Production code ships with the production defaults.
- **Do not bypass install.sh's validator hard-fails** (`recursor.conf` loopback-only check, `pdns` bind addresses, UFW post-install SSH rule, etc.). If a validator fails legitimately, fix the *config* — the validator exists because we've been burnt by that configuration drifting.

When a hardening setting legitimately has to go, it requires:
1. An ADR explaining the threat model delta + mitigation,
2. A matching comment at the edit site pointing at that ADR,
3. Reviewer sign-off.

The agent unit's D-Bus requirements and the panel unit's existing hardening are distinct: preserve hardening already present on a unit, and stage agent-install tarballs where the transient extraction command can read them.

---

## Repository layout

```
panel-api/            Go + Gin HTTP server, reads/writes MariaDB via GORM
  cmd/server/         cobra-based entry (serve.go wires Deps into app.NewWithDeps)
  internal/api/       Gin route families, one file per resource
  internal/app/       app.NewWithDeps (Deps{} + route mount)
  internal/config/    BurntSushi/toml, defaults in config.Defaults()
  internal/db/        migrations/ + GORM open helper
  internal/eventsources/  in-process goroutines producing M14 envelopes
  internal/ginctx/    request-scoped Claims + RequestID helpers
  internal/ids/       NewULID()
  internal/middleware/  RequireAdmin/RequireKratosSession/RequireLocalhost/ratelimit
  internal/models/    GORM structs; one struct per table
  internal/notifications/  M14 dispatcher + senders
  internal/reconciler/  domain convergence loop
  internal/repository/  one file per aggregate; interface + gorm impl
panel-agent/          Go NDJSON unix-socket daemon (root-privileged)
  cmd/jabali-agent/   entry; flag-based config
  internal/commands/  one file per command; init() { Default.Register(...) }
  internal/server/    UDS listener
panel-ui/             React + Vite + AntD SPA
  src/apiClient.ts    axios instance + error envelope
  src/App.tsx         react-router route tree
  src/components/     cross-shell components (JabaliHeader, SearchableTable, NotificationBell)
  src/hooks/          useQueries (list/create/update/delete), useTableURL
  src/icons/          @icons shim over lucide-react (AntD-compatible Outlined names)
  src/nav.ts          adminNav + userNav arrays — single source for sidebar items
  src/shells/         AdminLayout.tsx + UserLayout.tsx
  src/shells/admin/<resource>/   one folder per admin feature
agentwire/            shared JSON types for panel↔agent wire contract
internal/             repo-root packages reused across panel-api + panel-agent
plans/                multi-step blueprints + runbooks (plans/<milestone>.md)
docs/
  adr/                Architecture Decision Records (0001 onward)
  runbooks/           operator-facing procedures
  BLUEPRINT.md        milestone catalogue (status table at bottom)
  CONTRIBUTING.md     dev setup + commit rules
  CONVENTIONS.md      this file
```

---

## Go — panel-api

### Route family pattern

Every admin-only route and Automation API route must have a `Server` or `Users` class in `authz.RouteClasses`. `TestRouteClasses` rejects missing and stale entries. Handlers must not inspect `IsAdmin` inline: `TestGuard_NoInlineAdminDecisions` enforces use of `authz.CanActOnUser`, `authz.CanActOnResource`, `authz.ListScope`, or `authz.CanManageServer` for authorization decisions (ADR-0183). Add each new route to the OpenAPI spec; `TestOpenAPICoverage` is a ratchet that pins the undocumented-route gap, so new undocumented routes fail.

One file per resource under `panel-api/internal/api/<resource>.go` exporting `RegisterXxxRoutes(g *gin.RouterGroup, cfg XxxHandlerConfig)`.

```go
type XxxHandlerConfig struct {
    Repo            repository.XxxRepository
    Agent           agent.AgentInterface  // optional — handler checks nil
    Log             *slog.Logger
    StrictRateLimit gin.HandlerFunc       // optional — wire from rl.Strict()
}

func RegisterXxxRoutes(g *gin.RouterGroup, cfg XxxHandlerConfig) {
    if cfg.Repo == nil {
        panic("api.RegisterXxxRoutes: cfg.Repo is nil")
    }
    h := &xxxHandler{cfg: cfg}
    admin := g.Group("/admin/xxx", middleware.RequireAdmin())
    admin.GET("", h.list)
    admin.POST("", h.create)
    admin.PATCH("/:id", h.update)
    admin.DELETE("/:id", h.delete)
}
```

- Required deps: panic at boot (programmer error, not a 500).
- Optional deps: check `nil` at handler time, degrade gracefully.
- Mount from `app.go` — add the call inside `NewWithDeps` guarded by the specific dep being present.
- Admin-only routes: `middleware.RequireAdmin()` on the sub-group, and class the route in `authz.RouteClasses`.
- Localhost-only (agent → panel-api): `middleware.RequireLocalhost()` on the sub-group, register **off `r` (root)** not `v1` so `RequireKratosSession` doesn't block the agent.

### List response envelope

Every paginated list returns:

```json
{
  "data":      [...],
  "total":     123,
  "page":      1,
  "page_size": 50
}
```

**Not** `{items,total}`. Panel-ui's `useListQuery` reads the response's `data` field.

A list read from a Redis SCAN (the tenant key browser, GH #2165) has no page or total: Redis can't count without scanning everything. It returns `{data, next_cursor}`, with `next_cursor` `""` at the end, and the UI pages with `useInfiniteQuery`.

### Repository pattern

One file per aggregate at `panel-api/internal/repository/<aggregate>_repository.go`.

```go
type XxxRepository interface {
    Create(ctx context.Context, x *models.Xxx) error
    Update(ctx context.Context, x *models.Xxx) error
    Delete(ctx context.Context, id string) error
    FindByID(ctx context.Context, id string) (*models.Xxx, error)
    ListAll(ctx context.Context, opts ListOptions) ([]models.Xxx, int64, error)
}

type xxxRepo struct{ db *gorm.DB }

func NewXxxRepository(db *gorm.DB) XxxRepository { return &xxxRepo{db: db} }
```

- `ListOptions` (shared: `repository/list_options.go`) carries Offset/Limit/Search/Sort/Order. `applyListOptions` whitelists sort columns.
- Aggregate-specific filters → new method on the repo, not another field on `ListOptions` (M18's narrow-iface approach).
- GORM `ErrRecordNotFound` must be wrapped to `repository.ErrNotFound`.
- Every repo has a `_test.go` with sqlmock coverage for the SQL shape.

### Identifiers

- Use `ids.NewULID()` for new primary keys — 26-char CHAR(26) ULID.
- Never string-concat SQL. GORM parameters only.

### Validation

- Validate at system boundaries (handler, agent command, envelope deserialise). Don't re-validate internally.
- Return 422 for domain-rule violations (known kind, required field, range).
- Return 400 for malformed JSON.
- Never trust the agent just because it's localhost — mirror the allowlist on the panel-api side (M14 defense-in-depth).

### Errors

```go
if err != nil {
    return fmt.Errorf("create user: %w", err)
}
```

- Always `%w` so callers can `errors.Is` / `errors.As`.
- Log at info+ with `slog`; never use `log.Println`.
- Sentinel errors: package-level `var ErrXxx = errors.New("pkg: xxx")`; callers use `errors.Is`.

### Testing

- `go test -race ./panel-api/...` must be clean.
- Table-driven tests where the input varies.
- Prefer narrow interfaces that fakes can implement with 3–5 methods (see `eventsources.SSLCertLister`) over implementing the full repo interface in tests.
- Integration tests use miniredis for Redis and sqlmock for DB. The migrations CI job also starts MariaDB 11.8 and applies the migration chain against it.

---

## Go — panel-agent

### Command handler pattern

One file per command at `panel-agent/internal/commands/<command>.go`:

```go
func xxxHandler(ctx context.Context, params json.RawMessage) (any, error) {
    if len(params) == 0 {
        return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "params required"}
    }
    var p xxxParams
    if err := json.Unmarshal(params, &p); err != nil {
        return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse params: %v", err)}
    }
    // ... validate p ...
    return result, nil
}

func init() {
    Default.Register("xxx.verb", xxxHandler)
}
```

- `Default.Register` in `init()` — no centralised switch statement.
- Wire contract lives in `agentwire/` — both panel-api and panel-agent depend on it.
- Return `*agentwire.AgentError` (typed) for known failure modes; any other error is mapped to `CodeInternal`.
- The agent calls panel-api over `/run/jabali-panel/api.sock` for panel operations and some commands make outbound HTTPS requests directly, such as app installers downloading upstream release archives (`panel-agent/internal/commands/nextcloud_install.go`).

---

## TypeScript — panel-ui

### Framework stack (ADR-0037)

- **React 19** + **Vite 6** + **TypeScript strict**
- **AntD 6** for every primitive — never hand-roll a button/modal. Use the AntD documentation for component APIs and demos; don't guess prop shapes.
- **TanStack Query v5** for server state (no Redux, no Zustand)
- **react-router 7** — route tree in `App.tsx`
- **lucide-react** icons via the `@icons` shim — **never import from `@ant-design/icons`**

### Icon shim

All icons imported from `@icons` (alias for `src/icons/index.tsx`):

```tsx
import { BellOutlined, EditOutlined, PlusOutlined } from "@icons";
```

- Names match AntD's old `*Outlined` form so existing code reads the same.
- Strokes use `strokeWidth={1.5}` in `shim()`.
- Adding a new icon: import the lucide component in `icons/index.tsx`, wrap with `shim()`, export as `XxxOutlined`.
- Adding the lucide component also requires adding it to the import list at the top of `icons/index.tsx` — the shim file has a flat list, not path imports.
- ESLint enforces this rule with `no-restricted-imports`.

### Admin shell route

New admin page:

1. Create `panel-ui/src/shells/admin/<resource>/<ResourceList>.tsx`.
2. Import + mount in `App.tsx` under `<Route path="/jabali-admin">`.
3. Add entry to `adminNav` in `src/nav.ts` — `{key, label, icon: navIcon(XxxOutlined), path}`; navigation labels are i18n keys such as `nav.admin.dashboard`.
4. The sidebar and drawer pick it up automatically via `AdminLayout.tsx`.

Same 4 steps for user shell routes under `<Route path="/jabali-panel">` + `userNav`.

### Page heading and tabs (GH #2251)

References: `AdminSecurityPage.tsx`, `AdminBackupsPage.tsx`, `admin/logs/LogsPage.tsx`.

- Every page opens with `<Typography.Title level={3}>` carrying the page's sidebar icon from `nav.ts` (`<FileTextOutlined /> Logs & Statistics`). Page actions go on the same row, right-aligned.
- A page with tabs puts them in the tab bar of one card under the heading: `<Card tabList activeTabKey onTabChange>`, not a bare `<Tabs>`. Each tab is `<Space size={6} style={{ whiteSpace: "nowrap" }}>{icon}{label}</Space>` so two-word labels stay on one line at phone width. Keep the tab in the URL (`useTabParam`, `?tab=`).
- A tab's body sits in that card directly: no heading that repeats the tab label, no card that only frames a table. A tab with several distinct sections may keep titled small cards for them.
- A component that renders a whole tab's body (the PHP Settings cards, `DomainEnvVarsCard bare`) brings no card of its own, so the tab's body isn't a card inside the card.
- Exceptions, on purpose: the app marketplaces (Applications, Docker Apps, Python Apps) keep a plain `<Tabs>` around their catalog grids; Server Settings keeps its vertical side tabs (too many sections for a tab bar); the dashboards, File Manager and Terminal are workspaces with no page heading.

### List page pattern

Copy `src/shells/admin/ips/AdminIPList.tsx` as the reference. Key pieces:

```tsx
const query = useTableURL<Row>({
  resource: "admin/xxx",        // panel-api path; hooks build /api/v1/ prefix
  defaultSort: "created_at",
  defaultOrder: "desc",
});
const deleteMutation = useDeleteMutation({ resource: "admin/xxx" });

<SearchableTableStringQ<Row>
  rowKey="id"
  loading={query.isLoading}
  dataSource={query.items}
  initialSearch={query.params.q}
  searchPlaceholder="Search …"
  onSearchChange={(q) => query.setParams({ q, page: 1 })}
  pagination={{
    current: query.params.page,
    pageSize: query.params.pageSize,
    total: query.total,
  }}
  scroll={{ x: "max-content" }}  // mandatory on every Table (ADR-0046 responsive)
>
  <Table.Column dataIndex="name" title="Name" />
  …
</SearchableTableStringQ>
```

- **Children are `<Table.Column>` elements.** Not a `columns` prop. The wrapper hoists them.
- `query.items` + `query.total` — don't dig into `.data.data`.
- Always set `scroll={{ x: "max-content" }}` so tables stay usable on mobile (M23 lesson).
- Row click that edits: `render={(name, row) => <a onClick={() => openEdit(row)}>{name}</a>}`.

### Drawer for create + edit

```tsx
<Drawer
  title={isEdit ? `Edit ${existing.name}` : "Add xxx"}
  open={open}
  onClose={onClose}
  width={isDesktop ? 520 : undefined}   // fullscreen <lg per ADR-0046
  placement="right"
  destroyOnClose
>
  <Form<FormValues> form={form} layout="vertical" onFinish={handleSubmit} />
</Drawer>
```

- `destroyOnClose` — avoids stale form state between create + edit.
- Shared drawer for create + edit (pass `existing?: Row` prop).
- Use `Grid.useBreakpoint()` + `screens.lg !== false` for the desktop check, same as AdminLayout.

### Destructive action pattern

- `<Popconfirm title="Delete X?" onConfirm={...}>` wrapping the Delete button.
- `message.success` / `message.error` for mutation outcomes — never `alert()` or silent failures.

### Explanatory alerts (GH #2242)

- An alert that explains something and reads the same on every load (guidance, a caution) is a `<CollapsibleAlert storageKey="area.name">` from `src/components/CollapsibleAlert.tsx`, not a bare `<Alert>`. It folds to its title behind an arrow at the right end of the title (no text; "Show details" / "Hide details" for screen readers), and the browser remembers each alert's state.
- Plain notes start folded. Safety cautions pass `defaultOpen`: shown in full on the first visit, folded for good once an admin folds them.
- A button the admin must act on goes in `action`: it stays visible while the alert is folded. Don't use AntD's own `action` slot for this — at phone width it squeezes the text to a column of single words.
- An alert with an X is `dismissible`, so closing it lasts past the next load.
- One `storageKey` per variant that should open again by itself (e.g. `dashboard.os-security.off` vs `.reboot`).
- When an alert's text changes in a way every admin must read again, give it a new key (e.g. `updates.caution.v2`). An old key keeps the alert folded for everyone who folded it.
- Standing warnings about how the server is set up (updates pending, OS auto-updates off) are cautions: `defaultOpen`, one key per state, title and button always visible.
- Alerts that report what just happened or a failure in progress (a failed operation, a service down, a form error) stay a plain `<Alert>`: they must not fold while the problem lasts.

### Row action buttons (Tables → "Actions" column)

- A row with more than one action uses `<RowActions>` (`src/components/RowActions.tsx`): the most important action is the button and the other actions go in the "…" menu; destructive menu actions pass `confirm`.
- Use `<RowActionButton icon={...}>Label</RowActionButton>` from `src/components/RowActionButton.tsx` for non-destructive row actions (Edit, View, DNS, Open in PMA, Clone, …). Filled style, default `color="primary"`. Icon required.
- Use `<RowDeleteButton ... />` (or `<RowActionButton danger icon={<DeleteOutlined/>}>Delete</RowActionButton>` inside a Popconfirm for compound flows) for destructive actions. Filled style, `color="danger"`.
- DO NOT use `type="text"` or `type="link"` for row actions. They render visually inconsistent across light/dark themes, blend into the row background, and produced the M-period of "are these clickable?" UX bugs.
- Toolbar buttons (above the table — Create, Refresh, Bulk Actions) keep `type="primary"` / default outlined style. Only the per-row column standardizes on filled.

### Hooks

All CRUD flows through `src/hooks/useQueries.ts`:

| Hook | Purpose |
|---|---|
| `useListQuery<T>({resource, params?, enabled?})` | GET list; returns query state plus `items` and `total` |
| `useOneQuery<T>({resource, id, enabled?})` | GET one |
| `useCreateMutation<T>({resource})` | POST |
| `useUpdateMutation<T>({resource})` | PATCH |
| `useDeleteMutation({resource})` | DELETE |

Wrapper pattern: cross-resource side effects (e.g. "after domain create, invalidate SSL list") go in the component's `onSuccess` callback, not a new hook.

### Showing a time

Every timestamp a person reads goes through the panel clock (GH #2164): the Server Settings timezone and date format, which GET /me hands to `setPanelClock`.

- In markup: `<Timestamp value={ts} />` (`seconds` for logs, `dateOnly` for days). It shows the UTC instant on hover.
- Where markup can't go (template strings, Select labels, tooltips): `shortDateTime` / `shortDateTimeSeconds` / `shortDate` / `shortTime` from `utils/datetime`.
- Never `toLocaleString()`, `toLocaleDateString()`, `Intl.DateTimeFormat` or `dayjs(ts).format(...)` on a timestamp: they use the browser's zone and locale. Relative times (`dayjs(ts).fromNow()`) are fine; give them the exact time in a tooltip.
- The API keeps UTC ISO 8601. Backup crons and the tenant backup window are read on the panel clock (`internal/paneltime`).

### Responsive

- Every admin/user table: `scroll={{ x: "max-content" }}`.
- AdminLayout swaps Sider → Drawer below lg breakpoint automatically.
- `Grid.useBreakpoint()` inside components that need finer control.
- Test mobile/tablet in Playwright before merging framework bumps.

### Responsive Drawer width

- Desktop: 520px standard. Tables-in-drawer: 800px.
- Mobile: omit `width` so AntD defaults to 100vw.

---

## Patterns + decisions by feature

| Concern | Convention | Reference |
|---|---|---|
| Auth source | Kratos only (panel-api never stores passwords post-M20) | ADR-0034 |
| Ingress | nginx → panel-api unix socket `/run/jabali-panel/api.sock` | ADR-0050 |
| Panel↔agent wire | NDJSON over unix socket `/run/jabali/agent.sock`, one request per connection | ADR-0001, `agentwire/` |
| DB access | GORM; migrations via golang-migrate; next free migration number grep `panel-api/internal/db/migrations/` | ADR-0005 |
| Primary keys | ULID (`CHAR(26)`), generated via `ids.NewULID()` | — |
| Background jobs | In-process goroutines tied to `ctx.Done()`. No external queue for per-panel work. | — |
| Event pub/sub | M14 Redis Streams (`jabali:notifications:*`) | ADR-0056 |
| Rate limiting | Shared `middleware.RateLimiter` (per-IP) + per-resource bucket where user identity matters (M14 broadcast per-admin) | — |
| Secrets | DB or `/etc/jabali/panel.env`. Never logged, never echoed in list/get responses (`json:"-"` on struct fields) | — |
| HMAC outbound | `hmac.New(sha256.New, secret)` → `sha256=<hex>` in `X-Jabali-Signature` | ADR-0056 / senders/webhook.go |
| Web Push | VAPID via SherClockHolmes/webpush-go; keys on `server_settings`; subscriptions per-browser | ADR-0057 |
| Mobile/tablet | Sider → Drawer <lg; `scroll={{ x: "max-content" }}` on every table | ADR-0046 |
| Icons | lucide-react via `@icons` shim — no `@ant-design/icons` imports | — |
| Commits | PR title becomes squash-merge subject: `<Area>: <plain sentence saying what changes for the user>`; add `(GH #N)` for issue work; no `Co-Authored-By` trailers | CONTRIBUTING.md |
| Git flow | Feature branch → pull request → CI → squash merge | CONTRIBUTING.md |
| Automation API auth | HMAC-SHA256 over `METHOD || PATH || ts || sha256(BODY)`, 5-min skew window, scope-checked per route via `RequireScope` | ADR-0093 / `middleware/automation_hmac.go` |
| Per-row denormalized stats | List handler does ONE batch lookup (e.g. `BWDaily.SumByDomainIDs`) and writes the result onto each list-row struct field. Avoid N+1 fetches and per-row `useQuery` calls. | M13.1 `domains.go` list path |
| AppArmor profiles | Author against AA 4.x rules verified by `make aa-smoke` (per-profile `aa-exec` + socket dial probe). Never ship a profile that hasn't passed the harness. | ADR-0086 amendment / `tools/aa-smoke/` |

---

## When adding a new milestone / large feature

1. **Plan first**: write `plans/<issue>-<slug>.md`.
2. **ADRs**: open `docs/adr/00XX-<slug>.md` for any decision future maintainers will second-guess.
3. Review the plan before executing.
4. Keep the plan current as the work progresses.
5. **BLUEPRINT update**: flip status in the milestone table + the prose block at the top of the milestone's section.
6. **Runbook**: if operator actions are non-obvious, add it under `docs/runbooks/`.

---

## Anti-patterns already learnt

These have bitten us. Don't repeat:

| Don't | Because | Source |
|---|---|---|
| Import from `@ant-design/icons` | We use lucide via `@icons` shim — M21 swap | — |
| Use `{items, total}` envelope | Handler emits `{data, total, page, page_size}`; UI will silently render empty | — |
| Seed data from migrations referencing app-populated tables | Migration 000057 broke fresh installs | — |
| Add `--legacy-peer-deps` to npm flows | Produces a lockfile `npm ci` rejects in prod | — |
| Skip `scroll={{ x: "max-content" }}` on a Table | Mobile truncation; M23 regression | — |
| Use `@icons` and inline `@ant-design/icons` in the same file | Import confusion; every icon goes through the shim | — |
| Register an internal route off `v1` | `RequireKratosSession` blocks the agent; internal routes mount off root `r` | M14 Step 4 |
| Dispatch sub-agents for well-specified work | Drift from plan contracts; rework cost > just doing it | — |
| Format a timestamp with `toLocaleString()` / `dayjs(ts).format()` | Shows the viewer's browser zone and locale, so an admin and a tenant read different times for the same event | GH #2164 |
| Use a bare `<Navigate>` as an index route's element | It fires once, on mount. A second navigation to the same route (sign-in navigates to the shell root twice) leaves it mounted with the same target, so it never fires again and the page stays blank. Use `IndexRedirect`, which is keyed on the location; `IndexRedirect.test.tsx` checks App.tsx | blank dashboard after sign-in |
| Commit directly to `main` | Use the feature branch → pull request → CI → squash merge flow | — |
| Skip the pre-merge rebase | Merge conflicts can surface during integration | — |
| Hand-roll a SQL query string | GORM parameters only; any `WHERE ... = '" + id + "'"` fails code review | — |
| Hand an agent-written file to panel-api via a `/tmp` path | `jabali-panel` has `PrivateTmp=true`; a file staged by another service in its `/tmp` namespace is not available there. Use a shared path available to both services, with the required service permissions | GH #756 |
| Wrap a typed error with `%v` when a caller needs `errors.As` | `fmt.Errorf("%w: %v", ErrSentinel, typedErr)` keeps `errors.Is(ErrSentinel)` working but severs `typedErr` from the chain, so `errors.As` fails silently — a structured `Code`/detail the API meant to surface is dropped and the client gets the opaque wrapped string. Use multi-`%w` (`"%w: %w"`, Go 1.20+) when both must survive | GH #1686 (cronops validation codes) |
| Answer a failed check of a remote (a connection test, a probe, an SSH connect) with 502 or 504 | Cloudflare replaces an origin's 502 or 504 with its own error page, so behind it the admin sees "invalid or incomplete response" instead of the `detail` that says what to fix. Answer 422 with the same body when a check of an outside service failed (destination test, migration connect, channel test), or 500 when the panel's own change failed and the body says why or what state it left. An agent failure with a message answers 500 (`translateAgentError`; a timeout stays 504). A 502/504 body may hold only a literal `error` code (`respondAgentErr`); `TestBadGatewayBodiesCarryOnlyACode` enforces it, including a 502/504 kept in a variable | GH #2077 |

---

## CI advisory jobs

These jobs run on every PR (and some on a schedule) but never block the build — findings are reported in the job summary. They are advisory; making any of them a gate is a separate decision.

| Job | When | What it reports |
|---|---|---|
| govulncheck | every PR + workflow_dispatch | reachable Go stdlib + module vulnerabilities |
| sast (gosec, Semgrep) | every PR + workflow_dispatch | Go SAST (gosec) + Go/TypeScript/React SAST (Semgrep); PR-added lines | 
| Trivy catalog images | catalog PRs, monthly on the 1st, workflow_dispatch | CRITICAL/HIGH CVEs with a fixed version in pinned Docker-apps catalog images |

All three jobs use `continue-on-error: true` (or equivalent) and never fail on findings.

---

## Pointers

- ADR index: `docs/adr/README.md`
- Milestone status: `docs/BLUEPRINT.md` (table at the bottom)
- Runbooks: `docs/runbooks/`
- Contributor context: `CLAUDE.md` at repo root
