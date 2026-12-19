# jabali2 — Development Handoff

> Single-file orientation for a fresh session with zero prior context.
> Pairs with: [BLUEPRINT.md](BLUEPRINT.md) (milestone catalogue),
> [CONVENTIONS.md](CONVENTIONS.md) (code patterns + anti-patterns),
> [adr/README.md](adr/README.md) (ADRs through 0183), [RUNBOOK.md](RUNBOOK.md)
> (ops), [ENV.md](ENV.md) (env vars), [KNOWN_ISSUES.md](KNOWN_ISSUES.md),
> [CONTRIBUTING.md](CONTRIBUTING.md) (dev setup), [../CHANGELOG.md](../CHANGELOG.md)
> (stable releases), [site/](site/) (user-facing docs).
> Last refreshed against this branch (2026-12-17).

## 1. What this is

jabali2 is a self-hosted **web-hosting control panel** (a cPanel/Plesk
replacement) for a single Debian 13 server. One operator installs it with
`curl … | bash` (`bootstrap.sh` → `install.sh`); it then manages domains, DNS,
SSL, email, databases, PHP, cron, WordPress and other apps (PHP, Python,
Node.js, Docker), Git deploys, backups, file/SFTP/FTP/SSH access, migrations
from other panels, security (CrowdSec/AppSec, malware scanning, AppArmor) and
per-user resource limits — all from a React SPA + REST API, with a privileged
Go agent doing the root-level system mutations.

Single-box model: panel-api, panel-agent, MariaDB, nginx, PowerDNS, Stalwart
(mail), Bulwark (webmail), Kratos (identity) and CrowdSec all run on the same
host. A fresh install refuses anything but Debian 13
(`check_install_os` in `install.sh`); hosts already on Ubuntu 24.04 keep
updating. Install is modular (`JABALI_MODULES`): left unset it installs the
"Web host" profile `dns,security,quota`; `mail`, `docker`, `docker_apps`,
`python_apps`, `postgres` and `api` are opt-in (see
[site/installation.md](site/installation.md)).

## 2. Architecture

First-party components:

| Component | Lang | Runs as | Role |
|-----------|------|---------|------|
| **panel-api** (`panel-api/cmd/server`) | Go / Gin / GORM | `jabali` user, `jabali-panel.service` (confined by `aa-exec -p jabali-panel` when the profile applies) | REST API + reconciler + all CLI subcommands (`jabali <cmd>`). The control plane. Listens on a Unix socket behind nginx (panel on :8443). |
| **panel-agent** (`panel-agent/cmd/jabali-agent`) | Go | **root**, `jabali-agent.service` | Executes privileged system ops (nginx vhosts, certbot, useradd, systemd units, Stalwart JMAP, …) over a **Unix-socket NDJSON** RPC (`/run/jabali/agent.sock`). |
| **panel-ui** (`panel-ui/`) | React 19 + TanStack Query 5 + AntD 6 + react-router 7 + Vite | static, served by panel-api/nginx | The SPA. No Refine (dropped M21). |
| **agentwire** (`agentwire/`) | Go | — | Shared request/response types for the panel↔agent socket. |
| **installer** (`installer/cmd/jabali-installer`) | Go / Bubble Tea | at install time | Interactive front-end to `install.sh` (profile + module picker); skipped when `JABALI_MODULES` is set or there is no TTY. |
| Agent-side helpers (`panel-agent/cmd/`) | Go | various | `jabali-ssh-shell` (M13 bubblewrap SSH sandbox login shell), `jabali-webdav`, `jabali-mailhook`, `jabali-sendmail`. |

Operator-side services that do **not** run on a customer host:
`hostedsvc/` (the free-hostname service: registration, IP-derived labels,
ACME DNS-01 broker) and `support-claim/` (turns a diagnostic bundle's link +
password into a short claim code for support).

### Control-plane model (load-bearing — ADR-0002/0003/0004)

1. **The database is the single source of truth.** Filesystem/service
   state (nginx files, systemd units, DNS zones, htpasswd, etc.) is
   *derivative* and rebuilt from the DB.
2. **One write path: the API.** CLI subcommands (`jabali …`) are thin
   HTTP/in-process clients, not peers. The SPA and the CLI both go
   through panel-api.
3. **The reconciler owns convergence.** A loop in panel-api reads DB
   desired-state and calls agent verbs to make the host match. It must
   be **idempotent per tick** — gate side-effects (reload, setquota,
   SIGHUP) behind a no-change compare, or you get reload storms.
4. **No PHP agent, ever (ADR-0001).** All privileged ops go through the
   Go agent over the socket. Agent commands are registered in `init()`
   via `Default.Register("verb", handler)` in
   `panel-agent/internal/commands/*.go`.
5. **Authorization lives in one place (ADR-0183).** Package
   `panel-api/internal/authz` answers "may this caller act on this
   user/resource" and "may it manage the server"; handlers call it
   instead of inline `IsAdmin || row.UserID == …` checks. Reseller status
   is carried in claims, with customer access limited to the reseller's
   attached accounts.

### panel-api internal packages (`panel-api/internal/`)

`api` (HTTP handlers, one file per resource) · `app` (Deps + route mount) ·
`reconciler` · `repository` (GORM data access) · `models` (GORM structs) ·
`db/migrations` (golang-migrate SQL) · `authz` · `auth` (Kratos) ·
`middleware` · `config` · `eventsources` + `notifications` · `agent`
(socket client). Business logic shared by handlers and the CLI lives in
`*ops` packages (`domainops`, `userops`, `mailboxops`, `cronops`,
`phppoolops`, `backupscheduleops`, `packageops`, `suspendops`, …). Feature
packages include `apps` (app registry), `dockerapp`, `pyframeworks`,
`nodeversions`, `gitdeploy`, `composerrun`, `backupmetadata`/
`backupscheduler`/`backupfinalizer`, `migrate/<source>` (cPanel, Plesk,
DirectAdmin, CyberPanel, HestiaCP, CloudPanel, IMAP, WordPress, Jabali),
`dnscompile`, `nginxrules`, `sso`/`ssoadmin`/`webmailsso`, `stalwartadmin`,
`mailscan`.

Repo-root `internal/` holds cross-binary shared packages (Go "internal"
rule): e.g. `appseccfg`, `backup`, `cronvalidate`, `dnsverify`,
`kratosclient`, `limits`, `phpext`, `releasesig`, `systemjobs`.

## 3. Key decisions & why (ADR digest)

Full set in `docs/adr/` (numbered through 0183; 0133–0140 were never
written; some, e.g. 0131 and 0180–0183, are still Proposed). The README
index has no rows for 0162–0171: read those files directly. The
load-bearing ones:

- **0001** Go agent over NDJSON Unix socket — no PHP, ever.
- **0002/0003/0004** DB is truth · one write path (API) · reconciler-driven convergence.
- **0005** GORM + golang-migrate (SQL migrations, **not** AutoMigrate).
- **0014** panel on :8443, user sites on :443.
- **0017** SSL: try ACME → fall back to self-signed → retry with backoff.
- **0034** Kratos is the **only** auth source (M20 removed the legacy stack; 2FA is Kratos-native per M20.1).
- **0023/0025** Per-user PHP-FPM: global `php<v>-fpm.service` is **masked**; real workers are `jabali-fpm@<user>.service`, version pinned per user (an admin can opt a site into a dedicated master, GH #2680).
- **0036→0038** M16 Hydra/OIDC **rolled back** (PKCE incompat); replaced by M22.
- **0040** M22 panel→WP-admin SSO = self-deleting `jabali-sso-*.php` file (Installatron pattern), NOT magic-link/HMAC.
- **0042/0045** Mail: Stalwart with an **SQL directory** — `jabali_panel.mailboxes` rows ARE the principals (Stalwart re-reads on auth/SMTP). This is why mail accounts restore from DB rows alone.
- **0050** M25 localhost hardening: Kratos/panel/Stalwart admin on Unix sockets; MariaDB `skip-networking`.
- **0102** Authenticated admin API exempt from the AppSec WAF (Kratos-gated control plane).
- **0066/0105** Let's Encrypt cert for the panel hostname; split hostname/mail certs.
- **0122** Account-restore does **NOT** run `stalwart-cli apply` (redundant with the DB path + a destroy-all blast radius).
- **0123** Per-user mail **message** backup/restore via JMAP Maildir export/import.
- **0124** jabali CRS "before" plugin for AppSec false-positive exclusions.
- **0127/0129** SSH sandbox: scoped AppArmor `userns` profile for `jabali-ssh-shell`; every host converges on one classic `ssh.service` (ssh.socket masked), on install and on update.
- **0128** Admin impersonation is an effective-user override ("act as").
- **0132** M51 mailbox groups: DB-as-truth groups projected into Stalwart.
- **0144** User API tokens can carry scopes; enforced fail-closed in one middleware; empty scopes = full access.
- **0146** Tenant PHP: command-exec functions disabled in the pool template; cloud-metadata egress always blocked.
- **0149** The root PTY broker checks the peer with `SO_PEERCRED` (defense-in-depth behind panel-api's gate).
- **0151** Migration connectors and rsync restore pin the source's SSH host key.
- **0154** panel-api runs under its AppArmor profile via `aa-exec` (falls back to plain exec where it can't apply).
- **0157/0164/0165** Automation API: write endpoints + write scopes; billing account lifecycle; one-time login via Kratos recovery links.
- **0162** Releases are signed (minisign, Ed25519, key kept offline, never in CI); `internal/releasesig` verifies `.minisig` before a stable update installs.
- **0163** certbot's timer owns certificate renewal; the panel observes and reports.
- **0170** A tenant domain goes live only after ownership proof (`domains.ownership_status`; mail queries require `verified`).
- **0172** System jobs come from a fixed catalog.
- **0175/0131** Node.js and Python apps run on the Application Manager (0131: native per-user systemd + nginx proxy, not Passenger).
- **0176/0178** Composer runs and Git deploys from the panel.
- **0179** Stalwart 0.16 → 1.x migration: a 1.x binary never starts on a 0.16 store. The current pin is `STALWART_VERSION` in `install.sh`.

## 4. Schema

- Find the next migration number by taking the highest
  `panel-api/internal/db/migrations/NNNNNN_*.up.sql` number plus one, after
  rebasing on main. `TestEmbeddedMigrationsComplete`
  (`panel-api/internal/db/migrations_completeness_test.go`) already fails CI
  on a duplicate number or a gap.
  Applied by golang-migrate on every panel-api boot; a failed migration
  leaves the schema dirty and the panel refuses to boot. CI's
  `migrations-gate.yml` applies the full chain to a real MariaDB on every PR
  and before every release. A migration may change existing rows (CHANGELOG
  lists those under "Changing rows"), but must never seed from an
  app-populated table (see §9).
- Core tables: `users`, `domains`, `dns_records`, `ssl_certificates`,
  `panel_certificate` (singleton), `databases`/`database_users`,
  `php_pools`, `cron_jobs`, `mailboxes`/`email_forwarders`/
  `email_autoresponders`/`mailbox_shares`/`mail_groups`,
  `application_installs` (one row per app), `python_apps`, `docker_apps`,
  `ssh_keys`, `ftp_accounts`, `backup_*`, `notification_*`, `audit_events`,
  `server_settings` (app-populated first-boot), `hosting_packages`,
  `managed_ips`, `user_limit_overrides`, `user_egress_policies`,
  `automation_tokens`/`user_api_tokens`.
- Added since mid-2026 (examples): `domain_teardowns`, `port_allocations`,
  `web_domain_aliases`, `dns_templates`/`web_templates`,
  `crs_rule_exclusions`/`crs_host_modes`, `uploaded_backups`,
  `domain_git_repos`/`domain_git_deployments`, `composer_runs`,
  `mail_group_external_members`, `scan_drops`, `wp_integrity_runs`,
  `reseller_packages`/`reseller_quotas` (reseller lite); domain ownership
  columns on `domains`.
- Live inspection: read-only `mysql jabali_panel` queries on a test box to
  verify a migration ran or check live data instead of guessing.

## 5. Services jabali ships (systemd)

Unit files live in `install/systemd/`; `install.sh` writes the rest.
Core: `jabali-panel.service` (api) · `jabali-agent.service` (root agent) ·
`jabali-kratos.service`. Per-user PHP: `jabali-fpm@<user>.service`.
Slices: `jabali.slice`, `jabali-user.slice`, `jabali-maintenance.slice`.
`jabali-notify@.service` is the `OnFailure=` hook for critical units.

Module-dependent services: `jabali-stalwart`, `jabali-webmail`,
`jabali-mailhook` (mail); `jabali-mailrelay` (website mail through the
operator's smarthost, ADR-0174); `jabali-webdav@` (socket activated) +
`jabali-webdav-auth`; `jabali-docker-port-firewall.path` (docker).

Timers are installed from `install/systemd/` and `install/hostname/`, or
generated by `install.sh`; module selection determines which are enabled:
`jabali-aide-check.timer`, `jabali-apparmor-flip-mature.timer`,
`jabali-backup-retention.timer`, `jabali-cache-doctor.timer`,
`jabali-crowdsec-hub-refresh.timer`, `jabali-disk-maintenance.timer`,
`jabali-hostname-heartbeat.timer`, `jabali-malware-quarantine-purge.timer`,
`jabali-maldet-scan-daily.timer`, `jabali-maldet-update-signatures.timer`,
`jabali-migration-secrets-reap.timer`, `jabali-node-runtime.timer`,
`jabali-per-user-egress-flip.timer`, `jabali-retention-sweep.timer`,
`jabali-security-feed.timer`, `jabali-signature-base-update.timer`,
`jabali-spam-rules-update.timer` and `jabali-sso-reaper.timer`.
ClamAV/freshclam, goaccess, firehol-blocklists, pmf-update and Tetragon are
gone: `install.sh` only tears them down on older hosts.

`install.sh` is the **source of truth** for required services/perms/group
membership — NOT a separate runbook.

## 6. Milestones (summary — see BLUEPRINT.md for detail)

BLUEPRINT's milestone table runs to 2026-08 (M1–M55 + JAB-190). In short:
domains/nginx/redirects, DNS (+DNSSEC, secondary NS), SSL/LE, Kratos
identity + 2FA, email (Stalwart + Bulwark) with groups and shared
resources, MariaDB + PostgreSQL, cron, per-user PHP-FPM + extensions,
Applications Framework (WordPress and other PHP apps, Python apps),
File Manager, SFTP, SSH sandbox, notifications, resource limits, IP
manager, Unix-socket hardening, Security tab (CrowdSec/AppSec/UFW),
backups (destinations + schedules), malware scanning (LMD + YARA-X),
per-user egress firewall, AIDE, automation API tokens, migration
importers (M35; M15 renumbered), Docker apps, audit log, directory
privacy, Updates/Repair Center, username login, billing automation.

Since then work is tracked by GitHub issue rather than milestone. Large
items, each with an ADR: release signing (0162), domain ownership proof
(0170), Node.js apps (0175), Composer runs (0176), Git deploy (0178),
Stalwart 1.x (0179), and central authorization with reseller accounts
(0183). Resellers can manage attached customers from their panel; admins
manage reseller roles, quotas, packages and attachments. Per-site PHP pools
(GH #2680) have no ADR; their plan is `plans/2680-per-site-php-pools.md`.
CHANGELOG.md lists every stable release since October 2026.

ROLLED BACK: **M16** (Hydra/OIDC). PLANNED in BLUEPRINT: **M17** diagnostic
reports — a different diagnostic bundle exists instead
(`panel-agent/internal/diagnostic` + `support-claim/`).

## 7–8. Where current work lives

(Merges the former "in progress" and "open TODOs" sections; dated session
logs no longer live here.)

- **Tracker:** GitHub issues and PRs on `shukiv/jabali-panel`. Reference
  `GH #<n>` in commits and PRs. Commits and ADRs also cite `JAB-<n>` ids
  from an internal tracker (see CONTRIBUTING.md).
- **Release lanes** ([site/admin/server-updates.md](site/admin/server-updates.md#release-channels-and-signatures)):
  - *Development*: the development channel follows weekly releases from
    `main`; `.github/workflows/release.yml` schedules a build each Monday at
    06:00 UTC and also runs on pushes to `main`.
  - *Stable*: the `stable` tag moves once a month, on the 1st, and in
    between only for a hotfix ([runbooks/hotfix-release.md](runbooks/hotfix-release.md)).
    A stable box installs a release only when it carries the release
    signature (`.minisig`, ADR-0162). Every move gets a CHANGELOG.md entry.
  - Security fixes reach both channels through a signed hotfix release and
    the signed advisory feed.
- **Deferred bugs:** [KNOWN_ISSUES.md](KNOWN_ISSUES.md).
- **Plans and runbooks:** `plans/` (blueprints, `<milestone>-runbook.md`)
  and `docs/runbooks/`.

## 9. Gotchas (hard-won; ignore at your peril)

The short list of repeat offenders is the
[anti-patterns table in CONVENTIONS.md](CONVENTIONS.md#anti-patterns-already-learnt)
(wire envelope, icon shim, migration seeds, `--legacy-peer-deps`, 502/504
behind Cloudflare, `%w` wrapping, …) and its
[security rules](CONVENTIONS.md#security-over-functionality--non-negotiable).
Read both. The rest:

**Process / workflow**
- **Verify on a box.** build+vet+unit green ≠ working, especially for
  reconciler/agent/restore/wire features. Many bugs this codebase shipped
  were caught ONLY by a live round-trip.
- **`jabali update` sources install.sh and calls `provision_new_software`**
  (`update.go`), plus its own steps for units, AppArmor profiles and
  helpers; install.sh's `main()` does not run. A step added only to the
  fresh-install path never reaches existing hosts. The checkout on a box
  is `/opt/jabali-panel`.

**GORM / DB**
- **`default:N` tag substitutes for zero values on INSERT** — `Enabled:false`
  on a `default:1` field silently writes 1. Drop the gorm default *tag*
  (keep the DB column DEFAULT).
- **`Select`-allowlist on Update silently drops** fields not listed —
  use dedicated per-column update methods (see `domain_repository.go`).
- **Migrations never seed from an app-populated table** (e.g.
  `server_settings`): fresh installs brick with "Dirty database version N".
  Seed from the app. `server_settings` sits near InnoDB's row-size ceiling,
  so a new `TEXT` column can fail with ERROR 1118. Audit migration numbering
  after every merge (collisions + ALTERs referencing not-yet-created tables).

**Mail / Stalwart (SQL directory)**
- The `jabali_panel.mailboxes` row IS the account (auth + SMTP routing).
  No separate principal store to restore.
- `Email/import` does **not** dedup on Message-ID — the importer dedups
  itself (`migration_import_mailboxes.go`).
- Creating an existing account can return `primaryKeyViolation` rather
  than `alreadyExists`; treat both as "exists".
- Reserved (RFC 6761) TLDs can't take mail; the panel-hostname setup
  disables email for them.

**AppSec / CrowdSec**
- CRS false-positives are fixed in the jabali CRS before-plugin
  (`/var/lib/crowdsec/data/crs-plugins/jabali/jabali-before.conf`, written
  by `jabali appsec render-config`). **`ctl:ruleRemoveById` is the only
  removal that works** in CrowdSec's Coraza engine;
  `ruleRemoveTargetById`/`…ByTag` parse and load but do nothing. Narrowness
  comes from a tight URI match. A path-allow stays banned (see
  `internal/appseccfg/appseccfg.go`).
- Enabled `appsec-rules` are symlinked FLAT into `/etc/crowdsec/appsec-rules/`
  (no `crowdsecurity/` subdir).

**Reconciler / agent**
- `pdns_control purge <zone>$` after any DNS backend write (PowerDNS
  caches survive SQL writes).
- A typed-nil pointer boxed in an interface is `!= nil` → guards pass →
  SIGSEGV on call. Match CLI `PreRunE` to the call graph
  (`requireDBAndAgent` if the command calls the agent) + a reflect-IsNil
  guard in deps validators (see `cronops`).
- `systemd User=X Group=<other>` drops X's primary group — pair with
  `SupplementaryGroups=X` if reading `root:X 0640` files (see the
  `jabali-panel` unit in `install.sh`).
- Account-restore re-chowns the home to `<user>:<user>`, which clobbers
  the `www-data` docroot group → 403; restore re-applies it.
- Account deletion keeps its panel row when required cleanup cannot be
  listed or completed. Fix the cause and retry; failed database cleanup
  names the affected objects, and Docker teardown failures identify the
  affected apps.
- Uncapped accounts have their previously quota-suspended domains and
  databases restored by quota reconciliation.
- SSO key rotation re-seals every registered sealed database value before
  the new key is installed.
- **Agent→panel file handoff can't go through `/tmp`** (GH #756):
  `jabali-panel` runs `PrivateTmp=yes`, so a file `jabali-agent` writes
  to `/tmp` is invisible to panel-api (`os.Open` → ENOENT, not a perms
  error). Stage such files in a shared `/var/lib/jabali-*` dir that's in
  panel-api's `ReadWritePaths` + AppArmor (e.g. `/var/lib/jabali-uploads`);
  agent writes + chowns to `jabali:jabali`, panel-api reads + unlinks.

**Install / build**
- Every system package must be added to `install.sh` (never assume).
  `install.sh` logs through `_log/_ok/_warn/_err` (`_die` to abort).
- nginx is **Debian-native**; PHP comes from sury.
- vite OOMs on small VMs — `install.sh` caps `NODE_OPTIONS=--max-old-space-size`
  by host RAM.
- `panel-ui`: vitest does not type-check. Run `npm run build`
  (`tsc -b && vite build`) before pushing.
- PHP version selection checks that the requested version is installed.
- CLI commands close their database connection before exiting.

## 10. Dev workflow

- **Build/test:** `make build` (panel, agent, installer and webdav
  binaries), `make test` (race suite + authorization sweeps), `make test-ui`
  (vitest), `make test-e2e` (Playwright, builds SPA first), `make lint`
  (golangci-lint + `tools/lint-install-sh.sh`). `make test-integration`
  needs `JABALI_TEST_DATABASE_URL` (real MariaDB). `make help` lists all.
- **CI:** GitHub Actions (`.github/workflows/`). `ci.yml` runs on every PR
  (Go tests + vet, govulncheck, gitleaks, migrations gate, install.sh lint,
  vitest, Playwright E2E, …); `release.yml` builds and publishes on every
  push to `main`; `nightly.yml`, `monthly-deps.yml`, `catalog-bump.yml`
  and `release-hotfix.yml` cover the rest.
- **Patterns:** read [CONVENTIONS.md](CONVENTIONS.md) before a new
  handler/page/hook (route families, SearchableTable, Drawer for
  create+edit, list envelope `{data,total,page,page_size}`, rate limits).
  Wire contracts: read the real `panel-api/internal/api/*.go` envelope,
  don't trust a blueprint schema.
- **Git:** GitHub (`shukiv/jabali-panel`) is the canonical remote. Branch
  per change (never commit to `main` from an agent), PR on GitHub, merge
  when CI is green. Rebase onto `origin/main` + re-test before any final
  report.
- **Code discovery:** for "what calls X", impact analysis, route↔handler
  mapping or architecture questions, use the **GitNexus** graph tools
  first (`query`, `context`, `impact`, `route_map`; `detect_changes`
  before commit). Grep/Read are the fallback.
- **MCP first:** Context7 for library APIs, chrome-devtools/claude-in-chrome
  for UI verification, antd/shadcn for components.

## 11. Environments

- **Test VM:** a Debian 13 VM on the development channel is the primary
  functional test box. Ask the maintainer for access.
- **Docker:** docker-app validation needs a host with a Docker engine (the
  `docker` and `docker_apps` modules).
- **Repo:** GitHub `shukiv/jabali-panel` (public). Installs and release
  tarballs are served from its GitHub Releases.
