# Jabali Panel Runbook

Operational procedures for managing the panel in production.

## Per-feature runbooks

Topic-specific runbooks live in [`runbooks/`](runbooks/). The top-level
sections below cover cross-cutting ops (DB, services, upgrades,
emergencies); for one feature at a time start there.

<!-- AUTO-GENERATED:per-feature-runbooks — regenerate via /update-docs -->
| File | Topic |
|------|-------|
| [`runbooks/applications.md`](runbooks/applications.md) | Adding a new app to the M19 Applications registry. |
| [`runbooks/backup-format.md`](runbooks/backup-format.md) | M30 backup wire format reference (ADR-0075). |
| [`runbooks/dns-secondary-nameserver.md`](runbooks/dns-secondary-nameserver.md) | Configuring secondary nameservers for managed zones. |
| [`runbooks/dr-standby.md`](runbooks/dr-standby.md) | Disaster-recovery standby and manual promotion. |
| [`runbooks/ftp-accounts.md`](runbooks/ftp-accounts.md) | Tenant FTP and SFTP accounts. |
| [`runbooks/hotfix-release.md`](runbooks/hotfix-release.md) | Releasing a hotfix to stable servers. |
| [`runbooks/kratos-identity-attributes.md`](runbooks/kratos-identity-attributes.md) | Kratos identity attributes managed by the panel and users. |
| [`runbooks/m23-responsive.md`](runbooks/m23-responsive.md) | Responsive UI breakpoints + scroll-table contract (M23). |
| [`runbooks/m24-ip-manager-smoke.md`](runbooks/m24-ip-manager-smoke.md) | M24 IP Manager — smoke validation on a multi-IP VM. |
| [`runbooks/m30-cloud-destinations-smoke.md`](runbooks/m30-cloud-destinations-smoke.md) | M30 cloud backup destinations smoke (S3 / B2 / SFTP). |
| [`runbooks/m35-migration-importer.md`](runbooks/m35-migration-importer.md) | M35 cPanel/DirectAdmin/Hestia/WHM account migration importer. |
| [`runbooks/m49-audit-log.md`](runbooks/m49-audit-log.md) | M49 unified append-only audit log — operate / verify / retain (ADR-0106). |
| [`runbooks/nginx-layer.md`](runbooks/nginx-layer.md) | Nginx architecture and operations. |
| [`runbooks/panel-ssl.md`](runbooks/panel-ssl.md) | M32 Let's Encrypt cert for the panel hostname (ADR-0066). |
| [`runbooks/per-user-slices.md`](runbooks/per-user-slices.md) | Per-user PHP-FPM slice + cgroups layout. |
| [`runbooks/php-extensions.md`](runbooks/php-extensions.md) | M9.6 PHP extension management (ADR-0031). |
| [`runbooks/php-fpm-pools.md`](runbooks/php-fpm-pools.md) | M9 PHP-FPM pool manager (ADR-0023). |
| [`runbooks/security-advisory.md`](runbooks/security-advisory.md) | Security advisory feed operations. |
| [`runbooks/server-status.md`](runbooks/server-status.md) | M31 server-status aggregator (ADR-0065). |
| [`runbooks/stalwart-1.0-migration.md`](runbooks/stalwart-1.0-migration.md) | Stalwart 0.16 to 1.0 data migration. |
| [`runbooks/stalwart-sieve-delivery-verify.md`](runbooks/stalwart-sieve-delivery-verify.md) | Verify Stalwart Sieve delivery behavior. |
<!-- /AUTO-GENERATED -->

---

## 1. Database maintenance

### Backup & restore

**Backup:**
```bash
# Full database dump with timestamp
mysqldump -u root -p --databases jabali_panel jabali_kratos jabali_pdns \
  > /var/backups/jabali_panel_$(date +%Y%m%d_%H%M%S).sql
```

**Restore:**
```bash
# Restore from backup file
mysql -u root -p < /var/backups/jabali_panel_20260418_120000.sql
```

### Migration recovery (`schema_migrations` dirty)

`jabali-panel` runs `golang-migrate` on every boot. If a migration fails
mid-way, the binary refuses to start with:

```
Error: migrate up: Dirty database version <N>. Fix and force version.
```

The cause is in `journalctl -u jabali-panel` a few lines above the
"Dirty" line (usually a SQL error: errno 1553 — FK-referenced index drop —
is the most common surprise). Recover:

1. **Identify the partially-applied SQL** in the binary's embedded
   migrations: `panel-api/internal/db/migrations/<N>_*.up.sql`.
2. **Apply the remainder by hand** (or roll back the partial change) until
   the schema matches what the migration *would have* produced on success.
3. **Mark the version clean:**
   ```sql
   -- If the migration finished by hand:
   UPDATE schema_migrations SET version = <N>, dirty = 0;
   -- If you rolled back to before <N>:
   UPDATE schema_migrations SET version = <N-1>, dirty = 0;
   ```
4. **Restart the panel:** `systemctl restart jabali-panel`. It re-runs
   from the recorded version forward; if you set version=N-1, migration
   N runs again.

> **FK-referenced indexes:** MariaDB refuses to drop the only index
> supporting an FK (errno 1553). Pattern: add the replacement index
> first, then drop the old one. See migration 000045 for the canonical
> example.

---

## 2. Service restart & logs

### Restart panel-api

```bash
systemctl restart jabali-panel
journalctl -u jabali-panel -f  # tail logs
```

### Restart panel-agent

```bash
systemctl restart jabali-agent
journalctl -u jabali-agent -f
```

The `jabali-panel` unit requires `jabali-agent` and `redis-server`. Stopping
either one also stops `jabali-panel`, so start the panel again afterwards;
restarting either one restarts `jabali-panel` too.

Panel-api reads its environment from `/etc/jabali/panel.env` through the
unit's `EnvironmentFile=` setting. Its health endpoint is available through
nginx on port 8443 and directly on the Unix socket:

```bash
curl -fsS https://panel.example.com:8443/health
curl --unix-socket /run/jabali-panel/api.sock http://panel/health
```

### Check all services

```bash
systemctl status jabali-panel jabali-agent jabali-kratos mariadb nginx
```

---

## 3. phpMyAdmin SSO key rotation

**Purpose:** Rotate every panel-database value sealed with the SSO key. The configured key path defaults to `/etc/jabali-panel/sso.key`; the key is 32 raw bytes.

**Procedure:**

1. Stop the panel so it and its reconciler cannot write values with the old key:
   ```bash
   systemctl stop jabali-panel
   ```
2. Check every sealed database value with the configured key:
   ```bash
   jabali sso rotate-key --dry-run
   ```
3. Rotate with a file containing exactly 32 raw bytes, or ask the command to generate the new key:
   ```bash
   head -c 32 /dev/urandom > /root/new-sso-key
   jabali sso rotate-key --new-key /root/new-sso-key
   # Alternatively:
   jabali sso rotate-key --generate
   ```
   The command stages `<keypath>.new` and `<keypath>.pre-rotate-<UTC timestamp>`, rotates all registered columns in one transaction, then installs the new key at the configured key path.
4. Start the panel after the command reports that it installed the new key:
   ```bash
   systemctl start jabali-panel
   ```

Keep the `.pre-rotate-*` key for as long as pre-rotation database backups are retained; those backups contain values sealed with the old key.

**Rollback and recovery:** A failure before the database rotation changes nothing in the database. If the command reports `DATABASE ROTATION COMMITTED but key installation failed`, or the run was interrupted after the database step, install `<keypath>.new` (mode 0600, same owner) as the key before starting the panel. Do not start the panel until the configured key path contains the new key.

**Verification after rotation:** Sign in to the panel and open phpMyAdmin
for one database. A successful redirect to phpMyAdmin confirms SSO works
with the rotated key.

---

## 4. Database-user account revocation

If a database user's shadow MySQL account must be revoked (e.g., user deleted, password compromised):

```bash
# Connect to MariaDB
mysql -u root -p

# Drop the shadow account for user 'alice'
DROP USER IF EXISTS 'alice_mysqladmin'@'localhost';
FLUSH PRIVILEGES;

# Verify removal
SELECT User, Host FROM mysql.user WHERE User LIKE '%mysqladmin%';
```

If the MariaDB account is dropped while the panel user row still records its
shadow-account username, `EnsureShadow()` returns early and does not recreate
the account.

---

## 5. Upgrades

### Standard upgrade (`jabali update`)

`jabali update` runs as root and updates the installation in
`/opt/jabali-panel` to the configured release channel. By default it
downloads the channel's release tarball; `--from-source` builds the binaries
on the host. The stable channel requires a signed release. The update runs
pending database migrations and restarts services. The React UI is embedded
in the panel-api binary.

```bash
ssh root@<host>
jabali update
# To build from source on this host:
jabali update --from-source
```

Check service state and health after the update:

```bash
systemctl is-active jabali-panel jabali-agent jabali-kratos
curl -fsS https://panel.example.com:8443/health
```

If a migration fails after a binary swap, `jabali update` attempts to restore
the pre-update binaries. For a fix between releases, follow the
[hotfix release runbook](runbooks/hotfix-release.md).

---

## 6. Emergency procedures

### Panel-api is crashing (error loop)

1. Check logs: `journalctl -u jabali-panel -n 100`
2. Common causes:
   - Invalid `DATABASE_URL` — verify in `systemctl show -p Environment jabali-panel`
   - Corrupted database — restore backup
   - Disk full — `df -h /var/log /var/lib/mysql`
3. If the update failed during migration, inspect the update output for the
   binary rollback result, then use §5 for the next update action.

### Panel-agent is not responding

1. Check socket: `ls -la /run/jabali/agent.sock`
2. Restart agent: `systemctl restart jabali-agent`
3. Check for errors: `journalctl -u jabali-agent -n 50`
4. If socket is missing or stale, manually remove: `rm /run/jabali/agent.sock && systemctl start jabali-agent`

### Database is locked (timeouts)

1. Check active connections: `SHOW PROCESSLIST;`
2. Kill long-running query: `KILL <connection_id>;`
3. If the reconciler is stuck, inspect its logs: `journalctl -u jabali-panel -n 100`.

### phpMyAdmin SSO not working

1. Verify shadow account exists:
   ```sql
   SELECT User, Host FROM mysql.user WHERE User LIKE '%mysqladmin%';
   ```
2. Check the configured SSO key is readable (normally `/etc/jabali-panel/sso.key`):
   ```bash
   test -r /etc/jabali-panel/sso.key && echo "Key readable" || echo "Key not readable"
   ```
3. Check token table for stale tokens:
   ```sql
   SELECT COUNT(*) FROM phpmyadmin_sso_tokens WHERE expires_at < NOW();
   ```
   If needed, manually purge expired tokens:
   ```bash
   jabali sso prune-tokens
   ```
   The panel also provides `POST /api/v1/admin/sso/prune-tokens`; it requires
   an admin session.
4. Check logs: `journalctl -u jabali-panel | grep sso_phpmyadmin`

---

## 7. SSL certificate lifecycle

Every domain with `ssl_enabled=1` (the default on creation) gets a
certificate, always. The reconciler enforces:

1. **On domain create** — try Let's Encrypt (ACME) once, inline.
2. **On any ACME failure** (LE outage, DNS not pointing at the box yet,
   `server_settings.admin_email` not yet set) — generate a self-signed
   cert in `/etc/ssl/jabali-selfsigned/<domain>/` so HTTPS keeps
   working. The vhost serves whichever cert exists on disk.
3. **Retry ACME with backoff:** waits are 5 minutes, 15 minutes, 45
   minutes, then 2 hours, followed by 3 hours for later attempts. At 20
   failures the certificate becomes `failed`; the SSL retry ticker picks
   up due `pending_acme_retry` rows.
4. **On ACME success** — status flips to `issued`, the LE cert
   replaces the self-signed in the vhost on the next reconciler tick.

Reference: [ADR-0017](adr/0017-ssl-try-acme-then-selfsigned-with-backoff.md).

### Inspecting cert state

```sql
SELECT d.name, d.ssl_enabled, c.status, c.retry_count,
       c.cert_path IS NOT NULL AS has_cert,
       c.last_error, c.next_retry_at
FROM   domains d LEFT JOIN ssl_certificates c ON c.domain_id = d.id
WHERE  d.name = '<domain>'\G
```

| `c.status` | What it means |
|------------|---------------|
| `pending` | Waiting for issuance or an operator-requested retry. |
| `issuing` | An ACME issuance is in progress. |
| `issued` | ACME issuance succeeded. |
| `renewing` | An ACME renewal is in progress. |
| `self_signed` | A self-signed certificate is installed while ACME is retried. |
| `pending_acme_retry` | ACME failed and a retry is scheduled for `next_retry_at`. |
| `failed` | Issuance failed or exhausted its retry budget; the SSL UI's Retry action can start another attempt. |
| `custom` | An operator-supplied certificate is installed. |
| `revoked` | SSL was disabled and the certificate was revoked. |

The hourly `ssl_resurrect` pass re-arms exhausted certificates for
SSL-enabled domains after an hour, allowing two more attempts per pass.

### Force a retry now

```sql
UPDATE ssl_certificates
SET    status = 'pending', retry_count = 0,
       next_retry_at = NULL, last_error = NULL
WHERE  domain_id = '<ULID>';
```

The next SSL retry ticker pass will attempt ACME.

### "HTTPS is 403 but `/jabali-healthcheck.php` works"

Symptom: a domain serves fine on `http://`, but `https://<domain>/`
returns the panel's default 403. Means the vhost has no 443 server block
because no cert exists. Either the cert row is `pending` (ticker hasn't
fired yet) or `failed` (manual recovery needed — see above).

---

## 8. DNS resolvers (panel-managed `systemd-resolved` drop-in)

The panel's **Server Settings → DNS → DNS Resolvers** card writes a
drop-in at `/etc/systemd/resolved.conf.d/jabali.conf` and restarts
`systemd-resolved`. During installation, Jabali may seed that file with
upstream resolvers when none are configured or migrate resolvers from the
existing `/etc/resolv.conf`. When the PowerDNS recursor is installed,
`install.sh` also writes `zz-jabali-recursor.conf` to route resolver queries
through `127.0.0.1`.

### Where the state lives

- **Panel-managed:** `/etc/systemd/resolved.conf.d/jabali.conf` —
  written atomically (`*.tmp` + rename) by the `system.resolver.set`
  agent command. Contains `[Resolve]` + `DNS=` + optional `Domains=`.
- **Source of truth:** on-disk file. The DB does not store resolvers. The
  installer may initially seed this file as described above.
- **GET handler** reports `source: "drop-in"` when the file exists,
  `"none"` otherwise (the UI then shows the form empty).
- **SET handler** is a single transaction: validate → write drop-in →
  `systemctl restart systemd-resolved.service` → poll up to 5s for
  `is-active=active`. On restart failure, the previous drop-in
  content (or absence) is restored and a second restart attempts
  recovery; the API returns 409 `failed_precondition`.

### Revert to unmanaged (remove panel-owned drop-in)

```bash
rm -f /etc/systemd/resolved.conf.d/jabali.conf
systemctl restart systemd-resolved.service
resolvectl status | head -20   # confirm upstream DNS
```

The panel UI will then show `Source: none` and the form will be empty
until the admin saves something new.

### Sanity checks

```bash
# Is the service running?
systemctl is-active systemd-resolved.service

# What's /etc/resolv.conf pointing at? (stub = panel-managed takes effect)
readlink -f /etc/resolv.conf

# What resolved sees right now (upstream + per-link)
resolvectl status

# Our drop-in content
cat /etc/systemd/resolved.conf.d/jabali.conf 2>/dev/null || echo "no drop-in"
```

### Troubleshooting

**"Save Resolvers" returns 409 with `"systemd-resolved restart failed …"`**
- The drop-in was rejected or the service is wedged. Check
  `journalctl -u systemd-resolved.service -n 50`. Common causes:
  syntax error from a manually-edited sibling drop-in, missing
  package (rare — `install.sh` installs it), or a locked DNSSEC
  trust anchor.
- Rollback has already happened; the previous config is back in
  place. Investigate, then retry from the UI.

**Admin saved resolvers but host still resolves via the old server**
- Check `/etc/resolv.conf`: if it's a plain file (not a symlink to
  `stub-resolv.conf`), it does not use the `systemd-resolved` stub. To
  point it at the stub:
  ```bash
  ln -sf ../run/systemd/resolve/stub-resolv.conf /etc/resolv.conf
  ```

**`resolvectl status` shows `DNS=` from a different drop-in**
- Package-installed drop-ins (NetworkManager, cloud-init, etc.) can
  coexist. `systemd-resolved` concatenates all `*.conf` under
  `resolved.conf.d/`. List them:
  ```bash
  ls -la /etc/systemd/resolved.conf.d/ /run/systemd/resolve/resolv.conf.d/ 2>/dev/null
  ```
  If an operator drop-in is fighting `jabali.conf`, either move it
  aside or widen the panel's `DNS=` line to include its entries.

---

## Appendix: CLI command reference

### SSO commands

- `jabali sso rotate-key --dry-run` — check all SSO-sealed database values
- `jabali sso rotate-key --new-key /path/to/32-raw-bytes` or `jabali sso rotate-key --generate` — rotate the SSO key
- `jabali sso prune-tokens` — manually purge expired tokens (normally automatic every 5 minutes)
- `POST /api/v1/admin/sso/prune-tokens` — admin-session endpoint to purge expired tokens

### Health check

- `curl https://panel.example.com:8443/health` — returns `{"status":"ok"}` if healthy
- `curl --unix-socket /run/jabali-panel/api.sock http://panel/health` — checks panel-api directly

