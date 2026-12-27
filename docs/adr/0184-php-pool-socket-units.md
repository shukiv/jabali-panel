# ADR-0184: systemd holds the PHP pool sockets

**Date**: 2026-12-25
**Status**: Proposed (the number is provisional: it is set at merge)
**Deciders**: shuki + Claude
**Related**: ADR-0025 (per-user systemd slices), GH #2680 (per-site pools
and dedicated masters). WebDAV already uses socket units
(`jabali-webdav@.socket`).

## Context

Every PHP pool (`jabali-fpm@<pool>.service`, where the pool is `<user>`,
`<user>-php<ver>` or `<user>-s<id>`) has an account socket `fpm.sock` and one
socket per site, `s-<ulid>.sock`, in `/run/php/jabali-<pool>/`. Until now the
pool's master bound them itself, so the directory had to be the pool user's,
and a root step after every start set the socket ACLs. While a master
restarted there was no socket, and nginx answered 502.

## Decision

systemd binds every pool socket, in a directory that belongs to root. The
master inherits the sockets. The socket paths do not change, so vhosts, app
templates and the panel's path checks stay as they are.

### Units and scripts

- `install/systemd/jabali-fpm@.socket` is the pool's account socket:
  `ExecStartPre=/usr/local/libexec/jabali/fpm-sockdir %i`,
  `ListenStream=/run/php/jabali-%i/fpm.sock`, `FileDescriptorName=fpm.sock`,
  `Backlog=511` (php-fpm's own default), `RemoveOnStop=yes`. No `[Install]`:
  the service pulls it in. `%i`, never `%I`, because pool names contain "-".
- One unit per site socket, written by the agent:
  `/etc/systemd/system/jabali-fpm-site-<pool>-<ulid>.socket`, with
  `Requires=` and `After=jabali-fpm@<pool>.socket`, `Service=` the pool's
  service and the same socket settings. A site socket gets its own unit so
  that adding a site never closes the other sockets. The agent finds a pool's
  units by the fixed 26-character ULID at the end of the name, never by a glob
  (pool `bob` and pool `bob-s` both match `jabali-fpm-site-bob-*`).
- `jabali-fpm@<pool>.service.d/sockets.conf` lists the pool's socket units in
  `Sockets=`. This root-owned file puts a pool on socket units; without it the
  scripts keep the old behaviour, so a pool works the same before and after
  its move.
- `fpm-sockdir <pool>` (root, run by the socket unit) keeps `/run/php`
  `root:root 0755` and makes the pool directory `root:www-data 0750`. A
  link or file in its place is removed; a directory not owned by root is
  moved aside and removed. Nothing in it is followed.
- `fpm-listen-fds <pool> <command...>` turns systemd's `LISTEN_FDS` and
  `LISTEN_FDNAMES` into php-fpm's `FPM_SOCKETS` (`<path>=<fd>,...`). It
  refuses unless `LISTEN_PID` is its own pid, the number of names equals
  `LISTEN_FDS`, every name is `fpm.sock` or `s-<ulid>.sock`, `fpm.sock` is
  there exactly once and no name repeats. It uses shell builtins only (it runs
  under the `jabali-fpm-app` AppArmor profile, which allows it `rix`).
- `fpm-exec` runs php-fpm through `fpm-listen-fds` when systemd passed
  sockets. `fpm-pre-start` leaves a moved pool's directory alone and refuses
  to start unless it is a `root:www-data 0750` directory. `fpm-post-start`
  does nothing for a moved pool.
- `jabali-fpm@.service` stops the master with `KillMode=mixed`,
  `KillSignal=SIGQUIT` and `TimeoutStopSec=30s`: the master finishes running
  requests (up to `process_control_timeout`, 10 s) while systemd queues new
  connections, and only the master gets the signal.
- Master configs have no `pid =` line: systemd tracks the master, and the
  pool directory is root's.
- For every installed PHP version, `/etc/tmpfiles.d/php<ver>-fpm.conf`
  holds `d /run/php 0755 root root -`. It takes the place of the package's
  file of the same name, so a package install or a boot leaves `/run/php`
  root's. install.sh writes it for the versions present, `php.version.install`
  for each new one.
- The phpMyAdmin/Adminer pool (`pma`) is moved by install.sh in the same way:
  no `pid =` line, its `ExecStart` runs through `fpm-listen-fds`, and its
  `sockets.conf` lists `jabali-fpm@pma.socket`.

### Who can connect

Every socket unit, the template and each site unit, sets
`SocketUser=www-data`, `SocketGroup=www-data` and `SocketMode=0600`: only the
www-data user (nginx) can connect to a pool socket, and no group can. The pool
directory, `root:www-data 0750`, is a second barrier. Go tests pin the three
keys in the site units, and a test checks that the template has the same
settings as the site units.

### Rules that stay true

- **No hosting account is a member of group www-data.** `user.create`
  leaves the account out of it (#430), and so does a restore that makes the
  account again on a new host. A Go test checks that no agent command adds an
  account to www-data by name (`useradd -G`, `usermod -aG`, `gpasswd -a`,
  `adduser`, `groupmems -a`), and `install/tests/test_fpm_socket_units.sh`
  checks that install.sh adds only the panel user. Group memberships a system
  restore copies from a backup are a separate step and are not covered by
  that scan.
- **The phpMyAdmin/Adminer pool keeps its exec lockdown and root-owned
  docroots.** Moving it to socket units changes only how its master gets its
  socket. `install/tests/test_pma_pool_exec_lockdown.sh` pins the lockdown.
- **Every `listen =` of a pool's configs on disk is a socket its
  `sockets.conf` lists.** A master that starts or restarts, for any reason,
  gets every socket its configs name.

### php.pool.apply

1. Steps that can fail (Xdebug, PHP Defense, OPcache ini, the versioned
   drop-in) run before the pool config is written.
2. The site units and `sockets.conf` are written for the union of the sockets
   the pool holds, the ones its configs on disk name and the ones the new
   config names; then `daemon-reload`. A failure here fails the apply before
   the config changes.
3. The pool config and the master config are written.
4. Restart when the pool was not on socket units, when a site socket was
   added, when the PHP version changed, when Xdebug or OPcache settings
   changed, or when one of the pool's socket units is not active; otherwise
   reload. Before it, failed socket units of the pool are reset.
5. Then the units of sites that left the pool are stopped (RemoveOnStop
   removes their socket files) and removed, `sockets.conf` shrinks to the new
   set, and `daemon-reload` runs. These steps are best effort: a leftover
   unit only keeps a socket nobody uses.

Another reload can run between steps 3 and 4 (a PHP extension change, for
example). php-fpm then misses the new socket on its re-exec and exits;
`Restart=on-failure` starts it again with the socket, because step 2 came
first, and systemd queues the connections meanwhile.

### Teardown

`stopPoolUnits(pool)` stops the service, the account socket and every site
socket in one `systemctl stop`, disables the service, removes the site units
and `sockets.conf`, and runs `daemon-reload`. `php.pool.remove`, the orphan
reaper and `user.slice.remove` call it before they remove anything else. A
user delete stops the account's pools before `userdel` removes the account,
so a socket never outlives its account. A Go test pins that order.

### Existing pools

When the agent starts, `BackfillFPMSockets` moves every pinned pool (except
`pma`, which install.sh moves) that has no `sockets.conf`: it takes the site
sockets from the `listen =` lines on disk, removes the `pid =` line, writes
the units and `sockets.conf`, runs one `daemon-reload` for all of them and
restarts the masters, at most 4 at a time. Each pool moves once; requests that
reach its old master while it stops may get a 502 once. A pool whose master
does not start stays on socket units and is logged as an error, and
`jabali repair --diagnose` names it. There is no automatic move back.
[docs/runbooks/php-fpm-pools.md](../runbooks/php-fpm-pools.md) section F has
the manual one.

### Trigger limits

Every socket unit sets `TriggerLimitIntervalSec=10s` and
`TriggerLimitBurst=20`. A pool socket starts the service only while the master
is not running, so it triggers at most once per master start, and the
service's own start limit (5 starts in 10 s) bounds the starts. 20 in 10 s, 4
times that burst in the same window, leaves room for restarts the agent asks
for, and ends a loop of starts that do not stay up: the socket goes to failed,
stops listening and stops waking pid 1. The limit is never 0 (no limit).
`PollLimit` (systemd's default for these sockets) slows a burst of
connections before that. The units of one pool depend only on that pool's
units, so a failed socket affects only its pool; `restartOrReloadUserFPM`
resets failed socket units before the next start.

## Consequences

**Positive**

- No root step acts on a path inside a directory the account can write.
- New connections wait in systemd's queue while a master restarts or
  crashes, instead of failing.
- The default ACL step and its restart window go away for moved pools.

**Negative**

- One unit per site socket: about one per web-enabled domain. Large hosts
  get many socket units.
- Adding a site restarts the pool's master: php-fpm's reload keeps only the
  sockets it already holds.
- Every pool restarts once when the agent first starts after the update.
- Going back to an older release needs the manual step in the runbook first.

## Alternatives considered

- **Link the socket into place after the master binds it** (`linkat` on an
  `O_PATH` fd, or a bind mount): a root step after every start and reload,
  the restart window stays, and it needs a compiled helper.
- **A root master, or a root `ExecStart` that binds and then drops to the
  pool user, or systemd's fd store**: a root master is ruled out; the other
  two need custom code, and a new socket would still need a restart.
- **One socket unit with many `ListenStream=` lines**: adding a site restarts
  the unit and closes every socket of the pool.

## Follow-up

The next release removes the scripts' branches for pools that are not on
socket units, `fpm-post-start`, the default ACL code and the `/run/php/** rw`
rule in the `jabali-fpm-app` profile.
