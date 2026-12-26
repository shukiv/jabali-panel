# PHP-FPM Pools

Operational runbooks for managing Jabali's per-user PHP-FPM pools.

## A. Adding a new PHP version post-install

### Symptom
You need to support a new PHP version (e.g., 8.4) after initial install.

### Diagnosis
1. Check what versions are currently installed:
   ```bash
   systemctl list-units --type=service --pattern='php*-fpm'
   ```

2. Check Sury's available versions:
   ```bash
   apt-cache search php | grep "^php[0-9]" | awk '{print $1}'
   ```

### Fix

**Option 1: Via admin UI (recommended)**

1. Log in to Jabali Panel with admin privileges.
2. Navigate to **PHP Versions** in the admin sidebar (previously labeled "PHP Pools").
3. Find the PHP version you want to install (e.g., 8.4) in the table.
4. Click the **Install** button.
5. Wait for the installation to complete (this may take 1-2 minutes).
6. Verify the status shows "Installed" and "Running" when complete.

**Option 2: Via CLI**

If the UI is unavailable, use the manual approach:

1. Set the env var and re-run install.sh with only PHP install step:
   ```bash
   JABALI_PHP_VERSIONS="7.4 8.2 8.5" bash install.sh
   ```
   The install script reads `JABALI_PHP_VERSIONS` and installs missing versions via `apt`.

2. Verify all FPM services started:
   ```bash
   systemctl status php7.4-fpm php8.2-fpm php8.5-fpm
   ```

3. Verify socket files exist:
   ```bash
   ls /run/php/php8.*.sock
   ```

### Verification
1. Check each service is active:
   ```bash
   systemctl is-active php8.4-fpm
   ```

2. Test FPM responds on the socket:
   ```bash
   echo -e "GET / HTTP/1.0\r\n" | nc -U /run/php/php8.4-fpm.sock
   ```

---

## B. Removing a PHP version

### Symptom
You want to EOL a PHP version (e.g., 8.1 is no longer supported).

### Diagnosis
1. Check if any pools still use this version:
   ```bash
   mysql -u panel -p jabali_panel -e "SELECT COUNT(*) FROM php_pools WHERE php_version = '8.1';"
   ```

### Fix
**Prerequisite:** The query above must return `0`. If pools exist, delete them first via the API.

1. Remove the FPM service and packages:
   ```bash
   systemctl stop php8.1-fpm
   systemctl disable php8.1-fpm
   apt remove php8.1-fpm php8.1-* -y
   ```

2. If this was the last PHP version from Sury, clean up the Sury GPG key and sources list:
   ```bash
   systemctl list-units --type=service --pattern='php*-fpm' | wc -l
   ```
   If the output is 0:
   ```bash
   rm /etc/apt/trusted.gpg.d/deb-sury-org-php.gpg
   rm /etc/apt/sources.list.d/sury-php.list
   apt update
   ```

### Verification
1. Confirm the service is gone:
   ```bash
   systemctl list-units --type=service --pattern='php*-fpm'
   ```

2. Re-verify no pools reference the deleted version:
   ```bash
   mysql -u panel -p jabali_panel -e "SELECT * FROM php_pools WHERE php_version = '8.1';"
   ```

---

## C. Diagnosing a stuck pool

### Symptom
A domain served by a PHP pool returns 502 (Bad Gateway) or 504 (Gateway Timeout); PHP code doesn't execute.

### Diagnosis
1. Check the FPM service is running:
   ```bash
   systemctl status php8.5-fpm  # replace 8.5 with the pool's php_version
   ```

2. Check FPM logs for errors:
   ```bash
   journalctl -u php8.5-fpm -n 100
   ```

3. Check the pool config exists and is valid:
   ```bash
   cat /etc/php/8.5/fpm/pool.d/jabali-<username>.conf
   php-fpm8.5 -t -y /etc/php/8.5/fpm/pool.d/jabali-<username>.conf
   ```

4. Verify the socket is listening:
   ```bash
   ls -la /run/php/php8.5-fpm.sock
   ```

### Fix
**Option 1: Restart the FPM service**
```bash
systemctl restart php8.5-fpm
```

**Option 2: Trigger reconciliation via API**
```bash
curl -X POST http://localhost:8080/api/v1/reconcile/php-pools \
  -H "Authorization: Bearer <admin-token>" \
  -H "Content-Type: application/json"
```

The reconciler will re-write the pool config and reload FPM.

### Verification
1. Check FPM is running again:
   ```bash
   systemctl is-active php8.5-fpm
   ```

2. Test a simple PHP file:
   ```bash
   echo '<?php echo "OK";' > /home/<user>/<domain>/test.php
   curl -sS http://<domain>/test.php
   ```

3. Clean up test file:
   ```bash
   rm /home/<user>/<domain>/test.php
   ```

---

## D. Manual E2E verification

### Symptom
You want to verify that PHP-FPM pool binding works end-to-end without automated tests.

### Diagnosis & Fix
1. Pick a test domain bound to a PHP pool (or create one).

2. Create a PHP info file:
   ```bash
   echo '<?php phpinfo();' > /home/<user>/<domain>/phpinfo.php
   ```

3. Fetch and check the PHP version:
   ```bash
   curl -sS http://<domain>/phpinfo.php | head -20 | grep "PHP Version"
   ```
   Verify the version matches the pool's `php_version` (from the admin panel or `SELECT php_version FROM php_pools WHERE id = '<pool-id>';`).

4. Re-bind the domain to a different PHP pool via the UI or API:
   ```bash
   curl -X POST http://localhost:8080/api/v1/domains/<domain-id>/php-pool \
     -H "Authorization: Bearer <token>" \
     -H "Content-Type: application/json" \
     -d '{"php_version":"<other-version>"}'
   ```

5. Fetch phpinfo again and confirm the new version:
   ```bash
   curl -sS http://<domain>/phpinfo.php | head -20 | grep "PHP Version"
   ```

6. Clean up the test file:
   ```bash
   rm /home/<user>/<domain>/phpinfo.php
   ```

### Verification
The version shown in the phpinfo output changes after rebinding. If it doesn't, check that the nginx vhost config is using the new pool's socket (`systemctl reload nginx` may help).

## E. Downgrade: turn off dedicated PHP masters before an older build

A dedicated PHP master (GH #2680) is a php-fpm process per domain. An older
build does not know about it, and its orphan reaper would stop the masters
while vhosts still point at them (502s until the vhosts move back). Normal
downgrades are refused by the schema guard, so this step is only for a
hand-installed older build.

### Symptom

After installing an older build by hand, sites answer 502 and
`/run/php/jabali-<user>-s<id>/fpm.sock` is missing.

### Diagnosis

```bash
jabali domain php-dedicated show <domain>
systemctl list-units 'jabali-fpm@*' --no-legend
```

### Fix

Before installing the older build, turn every dedicated domain off:

```bash
jabali domain php-dedicated set --all --off
```

Then wait about 6 minutes: the sweep returns each section and the drain
removes the masters. Install the older build after that.

### Verification

`jabali domain php-dedicated show <domain>` reports `dedicated=false` for every
domain, and `systemctl list-units 'jabali-fpm@*'` lists only the account masters,
not a per-domain `jabali-fpm@<user>-s<id>`.

## F. Pool sockets held by systemd

systemd binds every pool's sockets (ADR-0184): `jabali-fpm@<pool>.socket` for
the account socket `fpm.sock`, and one `jabali-fpm-site-<pool>-<ulid>.socket`
per site socket. They live in `/run/php/jabali-<pool>/`, a `root:www-data
0750` directory, and are `www-data:www-data 0600`: only nginx's user can
connect. A pool is on socket units when
`/etc/systemd/system/jabali-fpm@<pool>.service.d/sockets.conf` exists. The
agent moves every pool when it starts.

### Symptom

- Sites of one account answer 502 or wait and then 504, and
  `systemctl status jabali-fpm@<pool>.socket` (or a site's socket unit) shows
  `failed`.
- `jabali repair --diagnose` lists a pool under `fpm-masters-down` with
  "[failed]" or "its master binds its own sockets".

### Diagnosis

```bash
systemctl list-units 'jabali-fpm@*.socket' 'jabali-fpm-site-*.socket' --all --no-legend
systemctl status 'jabali-fpm@<pool>.service' 'jabali-fpm@<pool>.socket'
journalctl -u 'jabali-fpm@<pool>.service' -u 'jabali-fpm@<pool>.socket' -n 50
journalctl -u jabali-agent | grep -i 'socket'   # why a pool did not move
```

A socket unit goes to `failed` when its pool's master keeps failing to start
(its trigger limit is 20 starts in 10 s; the service's start limit is 5 in
60 s). The master's own journal names the reason: usually a bad pool setting.

### Fix

Fix the reason in the master's journal first. Then:

```bash
systemctl reset-failed 'jabali-fpm@<pool>.service' 'jabali-fpm@<pool>.socket' 'jabali-fpm-site-<pool>-*.socket'
systemctl restart 'jabali-fpm@<pool>.service'
```

A pool the agent did not move moves at the next agent start
(`systemctl restart jabali-agent`) or at the next PHP settings save for the
account.

#### A pool that cannot start

Before the agent starts, restarts or reloads a pool's master it runs
`php-fpm<version> -t` on the pool's config. A pool that fails the test is not
started:

- If its master is running, it is left as it is and keeps serving with its old
  config. If the failing config came from a settings save, the agent puts the
  previous files back, so what is on disk passes the test.
- If its master is not running, the agent stops the pool's sockets, so its
  sites answer 502 at once and do not wait for a timeout.

The pool then shows status `error` in the panel, with the first `ERROR:` line
of the test as its message. Fix the setting and save the pool again: the apply
tests the config and starts the pool. A master that systemd gave up on
(`failed`) is started again by an apply at most once every 10 minutes; a
call inside that time returns "php-fpm master failed recently; next retry
after <time>" and starts nothing. To test by hand, test as the pool's user,
not as root: a test run as root would create the log files the config names.
The pool's error log, `/var/log/php-fpm-<pool>.log`, must exist first (it does
once the pool has started; otherwise create it the way fpm-pre-start does).

```bash
runuser -u <pool user> -- env -i PATH=/usr/sbin:/usr/bin \
  PHP_INI_SCAN_DIR=":/etc/php/<version>/jabali-ext/<pool>" \
  /usr/sbin/php-fpm<version> -t --fpm-config /etc/jabali-panel/fpm/<pool>.conf
```

#### A rules push that left pools on the old rules

The PHP Defense push writes `/etc/jabali/snuffleupagus/active.rules`, then
reloads each pool through the config test. A pool that fails it keeps the old
rules. The panel records the new rules as applied (the file is on disk), sets
the failed pool's row to status `error` with "security rules not applied:
<first line of the reason>", and sends one `reconciler.error` notification
listing up to 10 pools. It does not push to every pool again. A pool with an
`error` row is applied again by the pool reconciler (restart through the config
test), which loads the rules on disk and clears the row.

A system pool (`pma`, phpMyAdmin and Adminer) has no row and no automatic
retry; the notification names it ("system pool pma: ..."). Fix it by hand:

```bash
# the unit runs as www-data; test as that user
sudo -u www-data /usr/sbin/php-fpm<version> -t --fpm-config /etc/jabali-panel/fpm/pma.conf
systemctl reload-or-restart jabali-fpm@pma
systemctl status jabali-fpm@pma
```

To push the rules to every pool again, set the current mode once more:
`jabali php-defense mode <off|simulation|enforce>`.

#### Rollback: take the pools off socket units

Only before installing an older release by hand: older releases do not know
the socket units, and their php-fpm would find the systemd socket in place and
fail to start. Run as root right before the older install, because a new agent
that starts moves the pools back. This covers every pool, `pma` included;
for one pool, replace the loop's glob with that pool's `sockets.conf`.

```bash
cd /etc/systemd/system || exit 1
for dropin in jabali-fpm@*.service.d/sockets.conf; do
  [[ -f "$dropin" ]] || continue
  pool=${dropin#jabali-fpm@}
  pool=${pool%.service.d/sockets.conf}
  # The pool's site units: its name, "-" and a 26-character ID. The length
  # check keeps pool "bob" off pool "bob-s"'s units.
  site_units=()
  for unit in "jabali-fpm-site-$pool-"*.socket; do
    [[ -f "$unit" && ${#unit} -eq $(( ${#pool} + 50 )) ]] && site_units+=("$unit")
  done
  systemctl stop "jabali-fpm@$pool.service" "jabali-fpm@$pool.socket" "${site_units[@]}"
  rm -f -- "${site_units[@]}" "$dropin"
done
systemctl daemon-reload
for pin in /etc/jabali-panel/user-phpver/*; do
  [[ -f "$pin" ]] && systemctl restart "jabali-fpm@${pin##*/}.service"
done
```

The pools then bind their own sockets again. `pma`'s master starts again when
the older release's install writes its drop-in back.

### Verification

After an update to a release with socket units, on a host with AppArmor and
auditd and on one without, each updated from the previous stable release:

1. After a start, a restart and a reload of every pool: `/run/php` is
   `root:root 0755`, every pool directory is `root:www-data 0750`, every
   socket is `www-data:www-data 0600`, no pool directory holds `phpver` or
   `fpm.pid`, and every pool has `sockets.conf`.
2. Only the www-data user can connect to a pool socket.
3. Each pool directory is root's: the account can't create, rename, link or
   list anything in it, or rename it, and the same holds for `/run/php` and
   the `pma` directory. This still holds after
   `apt-get install --reinstall php8.4-fpm` and after a reboot.
4. Every site (default pool, per-site socket, versioned pool, dedicated
   master, phpMyAdmin and Adminer) answers without a 502 or 504 across a pool
   restart, reload, site add, site remove, PHP version switch, OPcache reset
   and Xdebug toggle. A PHP request that sleeps 5 s during a restart returns
   200. After `kill -9` of a master only its running requests fail; new ones
   wait and are served.
5. Adding a site logs no "already active, refusing" for its socket unit, and
   the master logs that it uses the inherited socket. Removing a site removes
   its socket file and its unit.
6. After a pool remove and after a user delete no pool socket remains: no
   `jabali-fpm*` unit is left for the pool, and its directory is gone.
7. A failing pool's sockets leave other pools serving. A master that keeps
   failing to start takes its own socket units to `failed` (after its trigger
   or start limit) and `jabali repair --diagnose` lists them; after
   `systemctl reset-failed` and a restart of the fixed pool they listen
   again.
8. A PHP 7.4 pool and a PHP 8.5 pool serve. A pool restarted before the agent
   moved it serves. After the rollback above, the older release serves.
9. On the host with AppArmor, a pool with about 200 sites starts and serves
   every site, and the audit log shows no denial for `fpm-listen-fds`.
