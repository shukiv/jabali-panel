# GH #2680 phase 2: dedicated php-fpm master per site

Owner decisions (Shuki, 2026-12-03): admin only, per domain. Default CPU cap =
half the account's CPU quota, 100% when the account has none; the admin can change
it per site. The master runs inside the account's slice, so the account quota
stays the ceiling.

Implementation decisions (dispatcher, 2026-12-03, from the #2680 rule "package
limits stay the ceiling for the account as a whole"):

1. "Account CPU" = the EFFECTIVE quota (package + per-user override), which is what
   jabali-user-<u>.slice enforces. Default = max(1, eff/2), 100 when eff == 0. An
   explicit value is 1..eff (1..limits.MaxCPUQuotaPercent when eff == 0).
2. Worker total stays the package cap, through ONE pure allocation function:

       AllocateWorkers(poolCap uint32, sites []SiteReq) Allocation
       // SiteReq{DomainID, Dedicated bool, PkgSiteMax uint32, Override *uint32}
       // Allocation{AccountProcessMax uint32, Caps map[domainID]uint32, Rejected []domainID}

   - Dedicated sites are served first, in a deterministic order (domain ID):
     cap = SiteMaxChildren(poolCap, pkgSiteMax, override) (item 1's helper).
   - remaining = poolCap - sum(dedicated caps). The account master needs a floor
     of 4, because 2 cannot keep two min-2 sections apart. A dedicated site whose cap
     would push remaining below the floor is NOT given a dedicated master; it is
     listed in Rejected and stays a section. That is a defined result for every
     path that changes the inputs without the endpoint: tenant tuning lowering
     pm_max_children (applyToPool), an admin pool edit, a package cap /
     fpm_site_max_children change or package reassignment, item 1's php-limits on
     a dedicated domain, a restore pool overwrite. Surface Rejected in the GET and
     in the pool's last_error.
   - Account process.max = remaining. Section caps = SiteMaxChildren(remaining,
     ...), so isolation between the remaining sections holds (a section cap at or
     above process.max lets one site take everything).
   - Invariants, table-tested: sum(dedicated caps) + AccountProcessMax <= poolCap;
     AccountProcessMax >= 4 whenever poolCap >= 4; deterministic for the same input.
     If poolCap < 4 + 1, no site can be dedicated.
   - Used by PoolSites/AddPoolSites, DedicatedParams and the API validator. The
     endpoint's 422 is a courtesy check that runs the same function.
   - Timing: on enable, shrink the account's process.max only AFTER the vhost
     flipped to the dedicated socket (the same account re-apply that drops the
     section). On disable, raise the account's process.max BEFORE the vhost flips
     back (the re-apply that restores the section). The total may overshoot by one
     site cap during a drain window only. The box test asserts the steady-state
     total == the package cap.
   - At defaults (cap 20, site 10, floor 4) only one site per account can be
     dedicated. Tell Shuki; the GET exposes "workers left".
3. Manual downgrade: runbook step in docs/runbooks (`jabali domain php-dedicated
   set --all --off`, wait ~6 min). Normal downgrades are already blocked by
   guardSchemaDowngrade.
4. Restore never sets php_dedicated / php_cpu_quota_percent (not in
   MetadataDomain). A restored domain starts as a section.
5. Step 1 (agent slug grammar + reaper) ships in the same PR as anything that
   creates a dedicated master: the current orphan reaper would delete them.
6. Username collision: user create allows `-` (`^[a-z_][a-z0-9_-]{0,31}$`), but
   phpPoolUsernameRegex (`^[a-z][a-z0-9_]{0,31}$`) means such users never get a
   PHP pool. A user named `a-s<26-char ULID>` (29 chars, legal) is therefore NOT
   user `a`'s dedicated master. Every ownership check and every reap filter must
   compare `usernameForSlug(slug) == user` exactly, never a prefix or glob match
   alone. E.g. reapUserFPMPools("a-s<ULID>") must not remove `a-s<ULID>.conf`, which
   belongs to `a`. Table test with that exact collision.

## The idea

A dedicated master is one more pool slug through the existing php.pool.apply /
php.pool.remove (no sites, pm = ondemand) plus one new CPU drop-in. So it inherits
the template, fpm-exec, AppArmor, pre/post-start ACLs, per-slug ini, slowlog.

## 1. Unit identity

- Slug `<poolSlug>-s<lower domain ULID>` (`alice-s01j...`, `alice-php8.2-s01j...`).
  It follows the bound pool, so a per-domain version switch / owner change gives a
  new slug and runs as the same start -> flip -> drain sequence as enabling.
- Unit `jabali-fpm@<slug>`, master conf `/etc/jabali-panel/fpm/<slug>.conf`, pool
  file `/etc/php/<v>/fpm/pool.d/jabali-<slug>.conf`, pin
  `/etc/jabali-panel/user-phpver/<slug>`, run dir `/run/php/jabali-<slug>/`,
  socket `fpm.sock`, drop-ins `jabali-fpm@<slug>.service.d/{slice.conf,cpu.conf}`.
- Socket path max 94 bytes (< 108). Max slug 69 chars: widen phpPoolSlugRegex
  `{0,63}` -> `{0,79}`.
- Own run dir, NOT the account's: pruneSiteSockets deletes unknown `s-*.sock`
  after every account apply; removePoolRuntimeDir (pool remove, versioned reap,
  user delete) deletes the dir; fpm-exec reads phpver and the pid from it.
- Parsers/validators to change (panel-agent/internal/commands/):
  - php_fpm_reap.go: replace versionedSlugRe with
    `poolSlugRE = ^([a-z][a-z0-9_]{0,31})(?:-php\d+\.\d+)?(?:-s([0-9a-hjkmnp-tv-z]{26}))?$`;
    usernameForSlug returns group 1 (today the orphan reaper would reap every
    dedicated master); reapFPMPoolArtifacts isVersioned = slug !=
    usernameForSlug(slug) (else drop-in dir leaks); reapUserFPMPools globs
    `<user>-*.conf` filtered by owner (user delete, user.rename).
  - php_pool_apply.go: widen the slug regex; phpPoolApplyHandler rejects
    usernameForSlug(slug) != p.Username.
  - nextcloud_nginx.go: fpmSocketRE slug group gets `(?:-s[0-9a-hjkmnp-tv-z]{26})?`;
    domainFPMPool strips the `-s...` suffix first.
  - php_pins_snippets.go ownerPoolSocket: usernameForSlug(m[1]) == owner (else app
    snippets don't follow the vhost).
  - domain_create.go vhostFPMSocket: also accept
    `filepath.Dir(p.FPMSocket)+"-s"+lower(id)+"/fpm.sock"`, only if a live socket.
  - php_opcache_reset.go: ownership check via usernameForSlug.
  - wordpress_cache_probe_jab201.go userPoolConfs: glob `jabali-<u>-*.conf`, filter by owner.
  - php_admin_pins.go poolOpenBasedirForVhost: no change (fpm_socket stays the bound
    pool's; the dedicated socket travels in fpm_site_socket).
- Already fine: every `jabali-fpm@*` loop (ext reload, php.version.reload,
  snuffleupagus, install.sh 3946/18811/18993/20060, repair_fpm), fpmWorkerStatus,
  AppArmor globs, logrotate.
- Hard-coded to the account master, must loop over userFPMSlugs(user):
  wordpress_cache.go:202, migration_refresh.go:432, user_slice_ensure.go:125.

## 2. CPU cap

- Agent php_pool_dedicated.go:
  - `php.pool.cpu {username, masters:[{slug, cpu_quota_percent}]}`: slug must be
    dedicated and owned by username; 1..limits.MaxCPUQuotaPercent; write cpu.conf
    (`[Service]\nCPUQuota=N%`) only when changed, one daemon-reload; if
    `.../jabali-user-<u>.slice/jabali-fpm@<slug>.service/cpu.max` exists and fails
    cpuMaxMatches, `systemctl set-property --runtime ... CPUQuota=N%`
    (convergeLiveLimits pattern, no FPM reload).
  - `php.pool.dedicated.list` -> [{slug, username}] from the pin dir.
- Panel phppoolops.DedicatedCPUPercent(eff uint32, explicit *uint32) per decision 1.
- Recompute: ReconcileUserLimits already resolves plan.Effective each tick; after
  plan.Execute call php.pool.cpu for that user's dedicated domains (covers package
  edits, package changes, per-user overrides, drift).
- No per-unit memory/tasks limits; the account slice bounds them.

## 3. Lifecycle

- Enable (API): phppoolops.ApplyDedicated synchronously: php.pool.cpu first (starts
  capped), php.pool.apply with the dedicated slug, wait up to 2 s for the socket,
  then Schedule(domain). A cap-only change calls php.pool.cpu only (no reload).
- Disable: write DB, Schedule(domain) (vhost -> section socket if up, else the
  account fpm.sock), `go ReconcileViaAgent(pool)` so the section returns now; GC
  stops the dedicated master after the drain.
- Version switch / owner change / rename: new slug; sweep starts the new master
  (socket missing); old one via GC, or reapUserFPMPools(old) on rename.
- Domain delete / web-off: slug unwanted -> GC after the drain.
- User delete: fixed reapUserFPMPools, fixed orphan reaper as backstop.
- Suspend/unsuspend: no change.
- reapply-all, install.sh template SQL, DR promote: flip pools to pending ->
  applyPHPPool; a hook at the end of a successful applyPHPPool and
  ReconcileViaAgent calls ApplyDedicatedForPool (also carries ini overrides and
  disable_functions). No install.sh change. cPanel restore creates no dedicated
  domains.
- Reconciler: reconcileDedicatedFPM (after reconcileVersionedPHPPools) applies
  dedicated, web-on domains whose pool is live and whose dedicated socket is
  missing, 5-min backoff per domain. reapDedicatedFPM(allDomains) after the domain
  loop: php.pool.dedicated.list; keep a slug if still wanted or if the domain is
  live and its vhostSocket entry is missing or equals that slug's socket; else
  start a drain timer (releasableSince, 330 s + 30 s) then php.pool.remove
  {username, slug}. After a panel restart the timers start over (safe side).

## 4. No-downtime switch

- New `vhostSocket sync.Map` per domain = the socket the last successful
  domain.create sent (next to vhostPool, ~line 2871).
- createDomainOnAgent: dedicated domain -> fpm_site_socket = dedicated socket when
  socketReady, else today's section-or-nothing logic.
- Agent renderPoolSections: sites carry `dedicated` (one map key in PoolSites); a
  dedicated site keeps its section only while vhostPoolSocket(name) still points at
  the section socket. Safe across panel restarts with no extra state; old agents
  ignore the flag.
- activePoolSocketMissing: don't count a missing section socket of a dedicated
  site; new drift trigger: vhostSocket == dedicated socket and the section socket
  still exists -> account re-applies once (backoff) and the section leaves.
- Order: enable = master + socket up -> vhost and snippets move -> section
  dropped. Disable = reverse, through the section or account socket. A socket is
  removed only after nginx stopped pointing at it.

## 5. Model, API, UI, CLI

- Migration (next free number after the cap-override branch):
  `ALTER TABLE domains ADD php_dedicated TINYINT(1) NOT NULL DEFAULT 0, ADD php_cpu_quota_percent INT UNSIGNED NULL;`
- models/domain.go fields; repo UpdatePHPDedicated; keep both columns OUT of the
  generic Update allowlist; models/php_pool_slug.go DedicatedPoolSlug +
  DedicatedSocketPath mirroring the agent. Add the columns to the OmitHeavyColumns
  select list if the reconciler reads domains through it.
- phppoolops: extract basePoolParams from ReconcileViaAgent; DedicatedParams (same
  base; slug, additive:true, ondemand, pm_max_children = process_max = site cap,
  sites:[]); ApplyDedicated; ApplyDedicatedForPool; account process_max per
  decision 2; optional LimitOverrides on ReconcileDeps.
- API: sibling route GET/PUT `/admin/domains/:id/php-dedicated` (same RequireAdmin
  group as item 1's `php-limits`, whose PUT requires max_children). Body
  {enabled, cpu_quota_percent|null}. 422 when the
  domain has no PHP, is web-off, a proxy or docker app, CPU outside decision 1, or
  decision 2's floor. Audit event. GET returns cpu_default, cpu_max,
  socket_ready. Sync apply failure -> restore old values, 500 with detail.
  Tenant structs (updateDomainRequest, automation) never get the fields; test it.
- Opcache: resetPoolOpcache uses the dedicated slug for a dedicated domain; the
  per-version reset also restarts the pool's dedicated masters.
- UI: admin DomainEdit PHP section (Switch + InputNumber with the default as
  placeholder), next to the cap override if that branch added one.
- CLI: cmd/server/domain_php_dedicated_cmd.go:
  `jabali domain php-dedicated show|set <domain> --on|--off [--cpu N|default]`,
  plus `--all --off`; same validation; the sweep converges within a tick.

## 6. Rollback

guardSchemaDowngrade refuses builds older than the migration. A hand swap: the
old reconcileOrphanFPMPools reaps dedicated masters (502 until the same tick
re-renders vhosts; app snippets stay on the dead socket); leftover drop-in dirs are
harmless (no pin -> ExecCondition skips). Runbook step per decision 3.

## 7. Security invariants (all from the same php.pool.apply base params)

user/group/chdir/open_basedir/sendmail_path (template); disable_functions
(AddPoolDisableFunctions); PHP Defense (applyPoolPHPDefense(slug)); ini overrides
(SplitIniOverrides + agent allowlists); exec gating (AppArmor jabali-fpm-app on
fpm-exec); unit User/Group/Slice (ensureVersionedFPMDropin); socket ACL
(fpm-pre-start 0750 owner:www-data + default ACL, fpm-post-start); vhost
open_basedir pin (bound pool's file). Test: render the section and the dedicated
pool from the same params and diff; only [name], listen and pm lines may differ.

## 8. Build order (failing-first tests per step)

1. Agent slug grammar (section 1): usernameForSlug table; reap-orphans keeps a live
   user's dedicated slug; reapUserFPMPools/reapFPMPoolArtifacts remove the dedicated
   drop-in; ownerPoolSocket/fpmSocketRE accept own dedicated socket, reject another
   account's; apply rejects a foreign slug.
2. Agent vhostFPMSocket + renderPoolSections keep/drop.
3. Agent php_pool_dedicated.go: cpu.conf content, idempotence, set-property, list
   (fake runCmd + JABALI_SYSTEMD_ROOT).
4. Panel migration/model/repo; slug/socket helpers match the agent; tenant PATCH
   with php_dedicated changes nothing; restore never sets it.
5. phppoolops: DedicatedCPUPercent table, DedicatedParams shape, account
   process_max shrink + floor, hook in ReconcileViaAgent.
6. Reconciler: createDomainOnAgent prefers the dedicated socket; drift check; sweep
   backoff; GC drain/in-use incl. unknown-after-restart; CPU call in
   ReconcileUserLimits.
7. API/CLI: tenant 403; 422 bounds, above quota, below the account floor; cap-only
   change calls only php.pool.cpu.
8. UI section + test.

## Box test (.13)

- Enable on site A: `systemctl show -p Slice` = jabali-user-<u>.slice; cpu.max of
  jabali-fpm@<slug>.service right; php-fpm -t on both master confs; after the vhost
  moves, the account pool file has no section for A and s-<id>.sock is gone; the
  account master's process.max shrank by A's cap.
- Load: CPU loop via `ab -c 20` on A: systemd-cgtop holds the service at the cap,
  cpu.stat nr_throttled rises; a trivial page on site B keeps its time_total.
- Ping loop (10/s, count non-200) through enable, cap change, disable, per-domain
  version switch, package CPU change: all 0. During the cap change the account
  master's journal shows no reload.
- kill -9 the dedicated master; reboot: socket back, still capped.
- Domain delete / disable: unit + files gone ~6 min later. User delete: no pin left.
## Hand prototype on .13 (2026-12-03, removed after; files named for the slug only)

Dedicated master for itflow14.test (`s49u-s01m8vp1fn0hdymv0hq2j5p7bq0`) built by
hand as planned: pin, master conf (copy of the account's with pid/log/include/
process.max swapped), the site section with listen moved, slice.conf copied from
the account's drop-in, cpu.conf `CPUQuota=50%`.
- First start: Slice = jabali-user-s49u.slice, cpu.max `50000 100000` at once,
  socket up 4 ms after `systemctl start` returned (ExecStartPost), www-data ACL
  inherited, php-fpm -t ok, disable_functions + open_basedir carried.
- Load: 6 parallel 4 s CPU burns used 4054 ms CPU in 8091 ms = 50.0 % of one core,
  nr_throttled +81. Two other sites of the account answered in 0.045 s / 0.012 s.
- Cap change: drop-in + daemon-reload alone did NOT change the running unit
  (still 50 %); `systemctl set-property --runtime ... CPUQuota=25%` did, at once.
  So php.pool.cpu needs both: the drop-in (persists) + set-property (live).
- USR2 reload: same PID, cpu.max kept, socket back in 2 ms.
- kill -9: systemd restarted it in 6 s (RestartSec=5s), cap kept (drop-in). One
  502 in the ~2 s gap between "Started" and FPM listening, because the dead
  master's socket file was still there. The account master has the same gap
  today. The enable flow never sees it: a new run dir has no stale socket.
- Memory peak with 6 workers: 39.3 MB.
