# ADR-0085 — Narrow-scoped auditd as L3 forensic exec audit (M39)

**Status:** Accepted
**Date:** 2026-04-30
**Supersedes:** the L3 forensic audit role of the M33 Tetragon stack
(see ADR-0072 amendment 2026-04-30).
**Related:** ADR-0072 (malware detection stack), ADR-0084 (per-user
PHP-FPM egress firewall — kernel-layer enforcement at network plane).

## Context

After M33, the malware stack covered the user-docroot tier (LMD
inotify + YARA-X + signature-base) and the network plane (M34 nft +
cgroup v2). The remaining tier — "what binary did user X exec, when?"
— was supposed to be filled by Tetragon. In practice, Tetragon was a
poor fit for shared PHP hosting (see ADR-0072 amendment for the long
list); the L3 audit promise was never delivered (the relay-shim that
was meant to ingest Tetragon's JSON log was deferred indefinitely).

We need a replacement that:
- Runs on every Debian 13 host without BTF gymnastics.
- Tags events per real user (not per kernel thread / daemon).
- Has a high signal-to-noise ratio on a workload that legitimately
  spawns ImageMagick, Composer, wp-cli, Let's Encrypt probes etc.
- Is read-only forensic — operator triages from the panel UI.

## Decision

**auditd**, narrow-scoped to **suspicious-binary execve only**, with
a single tag key for ausearch pivots.

### Rule shape

`/etc/audit/rules.d/jabali-exec.rules` ships 11 rules — one per
suspicious binary — each with:

- `arch=b64` (Debian 13 64-bit only).
- `-S execve` syscall match.
- `-F path=<binary>` exact-path match (no wildcards; suspicious-binary
  list is closed-set, see below).
- `-F auid>=1000` to exclude system daemons.
- `-F auid!=4294967295` to exclude pre-PAM kernel threads.
- `-k jabali_susp_exec` (or `jabali_susp_exec_phpcli` for /usr/bin/php)
  — single key for `ausearch -k` / `aureport -k` pivots.

### Closed-set binary list

`/bin/{bash,sh,dash}` shells, `/usr/bin/{wget,curl,nc,ncat,socat}`
post-exploit network tools, `/usr/bin/{python3,perl}` interpreter
post-exploit toolkits, `/usr/bin/php` CLI (separate tag —
distinguishes legit cron from webshell-spawned PHP).

### NOT auditing blanket execve

`-a always,exit -S execve` without path filters is the standard
"audit everything" mistake. WordPress ImageMagick alone produces
thousands of execve events per minute. The closed-set + auid filter
is what makes the rule survivable on a busy LAMP host.

### Storage + read path

auditd's audit.log is the storage. Two agent commands shell out to
`ausearch -k jabali_susp_exec --raw`:

- `security.audit.recent` — most recent N events (default 100).
- `security.audit.by_user` — same, filtered by `-ua <auid>`.

panel-api forwards `/admin/security/malware/audit/recent` to the
recent command. panel-ui surfaces an "Exec audit" sub-tab on the
Malware tab — read-only AntD Table, 60s auto-poll, no notifications.

### NOT real-time alerting in v1

Operators read the ExecAudit card during incident response, not at
03:00. An M14 burst-source (`exec.audit.burst`) is sketched in the
plan as Step 7 but explicitly deferred until operator demand surfaces.

## Alternatives considered

### Blanket `-S execve`

Rejected — log volume on a busy LAMP host overwhelms the operator and
fills disk. Tetragon's default policies failed for the same reason.

### Tetragon (status quo before M39)

Removed — see ADR-0072 amendment for the full reasoning. Short
version: k8s-shaped, BTF-fragmented, default policies are noise
cannons, relay-shim deferred indefinitely.

### bpftrace one-shots

Useful as a complementary operator tool for ad-hoc forensic
spelunking, but doesn't surface in the panel UI and requires the
operator to know what to look for in advance. Keep available for
power users; not the default path.

### AppArmor

Out of scope for M39. AppArmor's job is enforcement (deny path/cap)
not audit (record-then-pivot). Daemon-confinement AppArmor profiles
are M40 (separate blueprint). User-PHP AppArmor was rejected on the
same FP-cliff grounds that killed Snuffleupagus and Tetragon defaults.

### sysmon / falco

Heavier daemon model. falco would duplicate maldet's inotify watch
+ Tetragon's eBPF surface. We already pay for both — adding a third
event-stream integrator pulls the malware stack back toward the
"installed-but-unused" failure mode that doomed Tetragon.

## Consequences

### Positive

- **Mature tooling.** auditd has been in mainline Linux since 2003;
  ausearch/aureport are operator-friendly and work without a panel.
- **No BTF dependency.** Runs on every Debian 13 cloud image.
- **Per-user via auid.** `auid` (loginuid) is set at PAM login and
  inherited by every child process; PHP-FPM child execs carry the
  pool's auid, not the daemon's. Answers "what did user X exec?"
  cleanly.
- **Closed-set list is fast to evolve.** Adding a binary is one line
  in `/etc/audit/rules.d/jabali-exec.rules` + `augenrules --load`.
  No CRD, no policy compiler, no eBPF program rebuild.

### Negative

- **Loses syscall-class breadth.** Tetragon could (in theory) catch
  weird ptrace / setns / chmod-x-on-docroot patterns. We only catch
  exec of named binaries. Accepted because we never used the breadth
  in practice — the relay-shim was deferred and the events were
  unread.
- **No real-time alerting.** Forensic-only by design; operator
  triages from the UI. M14 burst-source is deferred.
- **Path-based, not content-based.** A renamed `cp /bin/bash /tmp/x &&
  /tmp/x` evades the rule. Mitigation: maldet's inotify already
  watches user docroots for files getting +x bits. Layered defence.

### Risks accepted

- **audit.log fills disk on a runaway loop.** auditd's default
  `audisp-rotate` keeps 5 × 8 MB; operator can lift via
  `/etc/audit/auditd.conf`. Documented in runbook.
- **ausearch on a busy host can take seconds.** Agent command is
  bounded to 15s context; on a degraded host the UI shows a timeout
  and the operator falls back to direct SSH.

## Implementation

- `install.sh install_audit_exec()` writes
  `/etc/audit/rules.d/jabali-exec.rules`, calls `augenrules --load`,
  enables auditd. Idempotent — only re-renders + reloads if checksum
  changed.
- panel-agent `internal/commands/security_audit.go`:
  - `mwAuditRecentHandler` (security.audit.recent).
  - `mwAuditByUserHandler` (security.audit.by_user).
- panel-api `/api/v1/admin/security/malware/audit/recent`.
- panel-ui `ExecAuditCard` on the Malware sub-tabs.

### Live verification

End-to-end on a test server (target after M39 ship):
- `auditctl -l | grep jabali_susp_exec | wc -l` = 11.
- Real-user shell spawn produces a `key="jabali_susp_exec"` line
  with `auid=<user-uid>`.
- WordPress wp-cron over 5 minutes produces 0 rows (no FP).
- Webshell-style spawn (PHP invoking curl from a docroot) produces
  1 row tagged with the user's auid.

## 2026-12 lean

auditd is now safe to leave on, and a few high-value system changes are
recorded. Changes to the decisions above:

- **Bounded disk, never stops the box.** `install_audit_exec` calls
  `converge_auditd_conf`, which pins nine keys in `/etc/audit/auditd.conf`
  in place: `max_log_file = 32`, `num_logs = 8`, `max_log_file_action =
  ROTATE` (256 MB at most; this replaces the "5 x 8 MB" risk note),
  `space_left = 512` / `SYSLOG`, `admin_space_left = 256` / `SUSPEND`,
  `disk_full_action = SUSPEND`, `disk_error_action = SYSLOG`. No action is
  HALT, SINGLE or EXEC. It writes only on a difference (atomic rename, 0640)
  and reloads with `auditctl --signal reload`, never a restart (the unit
  refuses manual stop). Skipped in a container.
- **Rules stay updatable.** `zz-jabali-base.rules` sets `-b 16384`,
  `--backlog_wait_time 60000`, `-f 1`. Never `-f 2`, never `-e 2`; the
  converger warns, by file name, when another file in `rules.d` sets either.
- **Keyed watches** in `jabali-watch.rules`, rendered by
  `render_audit_watch_rules` (a `-w` on a missing path can make augenrules
  stop loading later rules, so only existing paths get a line; the one
  exception is `/etc/ld.so.preload`, normally absent, which is watched when
  `/etc` exists, because its creation is the signal): `jabali_identity`,
  `jabali_privilege`, `jabali_login_config`, `jabali_preload`,
  `jabali_cron`, `jabali_units`, `jabali_modules`, `jabali_tmp_exec`.
  `jabali_tmp_exec` filters on `uid`, not `auid`, because PHP-FPM workers
  have no login auid, and excludes the panel service user when its uid is
  1000 or higher. It is one rule per arch (b64 and b32), since `perm=` needs
  an arch; there is no `uid!=4294967295` (the unset value belongs to `auid`;
  the kernel rejects it for `uid`). A box test on audit 4.0.2 found the first
  version of these rules did not load, and `augenrules --load` failed without
  notice, so `check_auditd_rules_loaded` now warns, with both counts, when
  fewer `jabali_` rules are loaded than `jabali-*.rules` define. No `-S all`, no unfiltered open rule, no execve rule
  without a path, dir or uid filter.
- **The `jabali_susp_exec_phpcli` rule is dropped.** It duplicated the
  `jabali_php_bypass` rule from `install_audit_php_bypass`. `security.audit.recent`
  and `by_user` now also read `jabali_php_bypass`, so PHP CLI runs stay in the
  exec trail.
- **New read-only verb `security.audit.watch`** (agent) and
  `GET /api/v1/admin/security/malware/audit/watch` (panel-api, admin only).
  The agent parses audit.log with a field tokenizer: `comm`, `exe`, `cwd` and
  PATH names are tenant-controlled, so `key`, `uid`, `euid`, `auid`, `exe`,
  `success` and the event id come only from the SYSCALL record's own tokens
  and the record's leading `msg=audit(...)` token, never from a match inside
  the line. Each request scans at most 64 MiB (`truncated: true` when the cap
  stops it) and returns no raw log lines.
- **Why audit.log is read directly.** `ausearch` still prints
  `<no matches>` on audit 4.0.2 with ENRICHED logs, so the verb keeps its own
  tokenizer reader.
- **"Expected" label.** A heuristic for the reader, not a control: root
  (uid and euid 0) with no login session (auid unset) running one of a fixed
  list of system tools. A root login session is never expected.
- **UI.** A "System changes" card next to the exec table on Security >
  Malware > Exec audit.
- **A root-only record of the critical areas.** `auditd.conf` also pins
  `q_depth = 8192` and `overflow_action = SYSLOG`. An auditd plugin
  (`jabali-critical.conf`, written only when the installed agent answers
  `--audit-critical-filter --probe`) runs the agent as a filter that copies
  the events of the identity, privilege, login, preload, units and modules
  keys to `/var/log/jabali/audit-critical.log` (0600, root-owned, up to
  40 MB in 5 files, rotated by the filter). Only successful changes are
  copied: failed attempts are free for a tenant, so they stay in `audit.log`
  only (which a flood can rotate) and are neither written nor counted. Each
  account may add 5 events a minute per program; each program run by root 60
  a minute per area (critical key). Root and the other accounts have separate
  bucket maps, each with its own cap and overflow bucket, so many non-root
  keys cannot silence root. The rest are counted in one summary line per
  minute. The System changes card reads this file when `audit.log`
  no longer has an event, and keeps only the newest part of each file in
  memory.
- **Uninstall** also removes `jabali-watch.rules`, `zz-jabali-base.rules` and
  the plugin conf; `auditd.conf` is left alone.
- **Known limit: evidence can be flushed.** auditd keeps at most 256 MB
  (32 MB x 8). A tenant who triggers audited events in a loop can rotate the
  whole history out within minutes: measured on a 2-vCPU box, a tenant exec
  loop from `/tmp` wrote about 0.57 MB/s (10,500 execs in 30 s, about 17 MB),
  so 256 MB lasts about 7-8 minutes. Failed attempts are logged too (verified:
  failed writes to `/etc/passwd`, `/etc/sudoers.d` and `/etc/systemd/system`,
  and failed `init_module` / `finit_module` calls), so the low-volume keys can
  be flooded as well. The System changes view shows it (`truncated` when the
  64 MB scan cap is hit, `limited` when the limit cut results), but older
  events may be gone from the box. Accepted for this slice; a separate
  tamper-resistant record of the low-volume keys is planned as a follow-up.
