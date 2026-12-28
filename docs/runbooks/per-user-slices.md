# Per-user systemd slices — operator runbook

Every hosting user on a Jabali box runs inside a nested systemd slice:

```
jabali.slice                       (cgroup root for the panel)
└─ jabali-user.slice               (shared memory cap — 80% of host RAM)
   └─ jabali-user-<user>.slice     (per-user container)
      └─ jabali-fpm@<user>.service (PHP-FPM master running as <user>)
         └─ pool worker(s)
```

See [ADR-0025](../adr/0025-per-user-systemd-slices.md) for the design rationale.

## What's captured

These processes end up inside `jabali-user-<user>.slice`, so CPU/memory
accounting, cgroup limits, and slice-wide kills work:

- **PHP-FPM master + workers** — started by `jabali-fpm@<user>.service`,
  placed in the slice via the unit drop-in at
  `/etc/systemd/system/jabali-fpm@<user>.service.d/slice.conf`.
- **Panel cron jobs** — system units `jabali-cron-<id>.service` with
  `User=<user>` and `Slice=jabali-user-<user>.slice`.

## What's NOT captured

- **Interactive shells** — SSH logins, `su <user>`, `sudo -u <user>`:
  logind places them in `user-<uid>.slice/session-N.scope`, not in
  `jabali-user-<user>.slice`. Accounts run no per-user systemd manager:
  `user.slice.ensure` disables linger, masks `user@<uid>.service` to
  `/dev/null` and removes the old drop-in
  `/etc/systemd/system/user@<uid>.service.d/jabali.conf`.
- **Traditional crontabs** — lines under `/var/spool/cron/crontabs/<user>`
  are executed by `cron.service` (part of `system.slice`), not by a
  panel cron unit. They run as `<user>` for permissions but escape the
  slice hierarchy, so their memory/CPU usage counts against system.slice
  instead.
- **CGI / mod_php processes** — Jabali doesn't run these, but if you bolt
  on Apache or a custom runtime that forks under a non-systemd parent,
  those children land wherever the parent is.

## Moving a user's crontab into the panel

Add each line as a panel cron job (Cron page, or the `jabali cron add` CLI —
see `jabali cron add --help` for flags), then remove the line from the
crontab (`crontab -u <user> -e`). Only commands on the cron allowlist are
accepted; see [cron.md](../site/cron.md).

## Troubleshooting

### `systemctl is-active jabali-fpm@<user>.service` → `activating (auto-restart)`

Check `journalctl -u jabali-fpm@<user>.service -n 30`. Common causes:

- **`Permission denied` writing `/var/log/php-fpm-<user>.log`** —
  `fpm-pre-start` should pre-create + chown this. Re-run
  `jabali-panel update` to re-sync the shim, then restart the service.
- **`unable to bind listening socket` on `/run/php/jabali-<user>/fpm.sock`** —
  directory missing. `fpm-pre-start` creates it; again, re-sync the shim.
  On a pool that systemd holds the sockets for (it has
  `jabali-fpm@<user>.service.d/sockets.conf`), the master never binds: a
  socket its config names is missing from that file. Save the account's PHP
  settings in the panel to rewrite both, or see
  [php-fpm-pools.md, section F](php-fpm-pools.md#f-pool-sockets-held-by-systemd).
- **`failed to chown() the socket`** — on a pool that still binds its own
  sockets, the socket's group cannot be set. Restart the agent
  (`systemctl restart jabali-agent`): it moves the pool to systemd's sockets.
  Do not add the hosting user to the `www-data` group: hosting accounts are
  never members of it.

### `loginctl user-status <user>` says `Linger: no`

Hosting accounts run no per-user systemd manager. `user.slice.ensure`
calls `loginctl disable-linger <user>` and masks `user@<uid>.service`
to `/dev/null`. Linger is deliberately off.

### Shell session escapes the slice

Verify:

```
ls -l /etc/systemd/system/user@$(id -u <user>).service
```

The file must be a symlink to `/dev/null` (masked). The per-user
slice is set on `jabali-fpm@<user>.service` via its drop-in at
`/etc/systemd/system/jabali-fpm@<user>.service.d/slice.conf`. If it
doesn't, re-run the reconciler — `user.slice.ensure` writes it.

## Cutover rollback

If `jabali-panel admin slice-cutover` fails probes and auto-rollback
didn't work, manually:

```
for v in 8.5 8.4 8.3 8.2 8.1 8.0 7.4; do
  systemctl unmask  php${v}-fpm.service 2>/dev/null
  systemctl enable  php${v}-fpm.service 2>/dev/null
  systemctl start   php${v}-fpm.service 2>/dev/null
done
```

Per-user units stay harmlessly running on their own sockets. After
fixing the root cause (usually a missing healthcheck file or a user
without a bound PHP domain), re-run cutover.
