package cyberpanel

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/textcut"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate"
)

var remoteCpmovePath = regexp.MustCompile(`^/tmp/cpmove-[A-Za-z0-9._-]+$`)

// BackupUserTimeout caps the source-side synthesize. Dominated by the
// mysqldump(s); 60 min matches the other sources for very large databases.
const BackupUserTimeout = 60 * time.Minute

// BackupUser synthesizes a cpanel-cpmove-shaped tarball on the CyberPanel
// source so the shared cpanel restore writers consume it unchanged — the same
// approach cloudpanel/directadmin take. This first step covers the web + data
// subset (DNS zones + mailboxes land in a follow-up step):
//
//	unique /tmp/cpmove-XXXXXXXXXX file (owner-only)
//	└── cpmove-<domain>/
//	    ├── cp/<domain>           (USER + CONTACTEMAIL + primary-domain DNS line)
//	    ├── mysql/<db>.sql         (one per site database)
//	    ├── cron/<domain>          (the externalApp user's crontab)
//	    ├── domains-paths.txt      (<domain>\t<docroot> for the restore rsync)
//	    └── homedir/.ssh/authorized_keys
//
// cp/ is archived FIRST so cpanel.ParseTarball detects the cpmove-<domain>/
// wrapper before any area entry (its wrapper detection is lazy on the first
// cp/ segment; an area seen earlier would be misclassified + silently dropped).
//
// The CyberPanel account IS the primary domain (the Linux user that owns
// /home/<domain>/ is externalApp). Inventory is read from the CyberPanel MySQL
// database (read-only SELECTs); the only write-shaped command is mysqldump to a
// scratch file. Requires a root SSH user (MySQL access + read of
// /home/<domain>/ + the externalApp crontab).
//
// The output is a unique /tmp/cpmove-XXXXXXXXXX file (owner-only), and the work folder is a unique mktemp -d folder.
func (d *Discoverer) BackupUser(ctx context.Context, raw interface{}, account string) (string, error) {
	s, ok := raw.(*session)
	if !ok || s == nil {
		return "", errors.New("BackupUser: bad session")
	}
	if !domainRe.MatchString(account) {
		return "", fmt.Errorf("BackupUser: invalid account %q", account)
	}

	subctx, cancel := context.WithTimeout(ctx, BackupUserTimeout)
	defer cancel()

	acct := shellSingleQuote(account)
	dbn := shellSingleQuote(s.dbName)
	// One inline script (single ssh exec). `set -e` aborts on hard failure so
	// partial tarballs don't leak; every conditional uses explicit if/fi (never
	// a bare `[ ] && cmd`, which aborts the whole script when the test is false
	// under set -e). externalApp is re-validated in-shell against the same
	// allow-list before it reaches `crontab -u`.
	script := fmt.Sprintf(`set -e
ACCT=%s
DBN=%s
umask 077
TMP=""
OUT=""
cleanup() {
  rc=$?
  if [ -n "$TMP" ]; then rm -rf "$TMP"; fi
  if [ "$rc" -ne 0 ] && [ -n "$OUT" ]; then rm -f "$OUT"; fi
}
trap cleanup EXIT
trap 'exit 129' HUP INT TERM
TMP=$(mktemp -d /tmp/jabali-migrate-cyber-XXXXXXXXXX)
OUT=$(mktemp /tmp/cpmove-XXXXXXXXXX)
MYQ(){ mysql -N -B "$DBN" -e "$1"; }

BASE="$TMP/cpmove-$ACCT"
mkdir -p "$BASE/cp" "$BASE/mysql" "$BASE/cron" "$BASE/homedir/.ssh"

# Resolve the website's id (for db/domain queries) + externalApp (Linux user
# that owns /home/<domain> + holds the crontab).
WID=$(MYQ "SELECT id FROM websiteFunctions_websites WHERE domain='$ACCT'")
EXTAPP=$(MYQ "SELECT externalApp FROM websiteFunctions_websites WHERE domain='$ACCT'")
ADMINEMAIL=$(MYQ "SELECT adminEmail FROM websiteFunctions_websites WHERE domain='$ACCT'" 2>/dev/null || true)
if [ -z "$WID" ]; then echo "ERROR: no website row for $ACCT" >&2; exit 3; fi

# 1. cp/<domain> — USER + CONTACTEMAIL + primary-domain DNS line.
echo "USER=$ACCT" > "$BASE/cp/$ACCT"
echo "DNS=$ACCT" >> "$BASE/cp/$ACCT"
if [ -n "$ADMINEMAIL" ]; then echo "CONTACTEMAIL=$ADMINEMAIL" >> "$BASE/cp/$ACCT"; fi

# 2. mysql/<db>.sql — dump every database owned by this website. CyberPanel's
#    root MySQL auth is ambient for the SSH root user (same as discover's mysql
#    queries), so no credential args are passed.
MYSQL_OK=""
if mysql -N -e "SELECT 1" >/dev/null 2>&1; then MYSQL_OK=1; fi
if [ -z "$MYSQL_OK" ]; then echo "WARN: no MySQL access — skipping DB dumps" >&2; fi
MYQ "SELECT dbName FROM databases_databases WHERE website_id=$WID" | while read -r db; do
  if [ -z "$db" ]; then continue; fi
  if [ -n "$MYSQL_OK" ]; then
    if ! mysqldump --skip-lock-tables --single-transaction "$db" > "$BASE/mysql/$db.sql" 2>/dev/null; then
      echo "WARN: mysqldump $db failed" >&2
      rm -f "$BASE/mysql/$db.sql"
    fi
  fi
done

# 3. domains-paths.txt — <domain>\t<docroot> for the restore-stage rsync.
#    Primary + child + alias domains; CyberPanel docroot = /home/<domain>/public_html.
printf '%%s\t/home/%%s/public_html\n' "$ACCT" "$ACCT" >> "$BASE/domains-paths.txt"
MYQ "SELECT domain FROM websiteFunctions_childdomains WHERE master_id=$WID" | while read -r cd; do
  if [ -z "$cd" ]; then continue; fi
  printf '%%s\t/home/%%s/public_html\n' "$cd" "$ACCT" >> "$BASE/domains-paths.txt"
done
MYQ "SELECT aliasDomain FROM websiteFunctions_aliasdomains WHERE master_id=$WID" | while read -r ad; do
  if [ -z "$ad" ]; then continue; fi
  printf '%%s\t/home/%%s/public_html\n' "$ad" "$ACCT" >> "$BASE/domains-paths.txt"
done

# 3b. dnszones/<domain>.db — BIND zone per domain from CyberPanel's PowerDNS
#     records (gmysql backend). Emit one record line per row:
#       "<name>. <ttl> IN <type> [<prio> ]<content>"  (TXT content quoted).
#     cpanel.ParseTarball classifies dnszones/ into ZoneFiles; cpanel.ImportDNS
#     parses each + overlays the records onto the bootstrapped jabali zone
#     (apex SOA/NS are filtered there — pdns owns them — so SOA is skipped
#     here). No $ORIGIN/$TTL needed: ImportDNS derives the origin from the .db
#     filename and each record carries its own FQDN name + TTL.
mkdir -p "$BASE/dnszones"
if [ -f "$BASE/domains-paths.txt" ]; then
  cut -f1 "$BASE/domains-paths.txt" | while read -r DOM; do
    if [ -z "$DOM" ]; then continue; fi
    MYQ "SELECT CONCAT(name, '. ', ttl, ' IN ', type, ' ', IF(type IN ('MX','SRV'), CONCAT(prio, ' '), ''), IF(type = 'TXT', CONCAT(CHAR(34), content, CHAR(34)), content)) FROM records WHERE domain_id = (SELECT id FROM domains WHERE name = '$DOM') AND type <> 'SOA' AND (disabled = 0 OR disabled IS NULL) ORDER BY type" > "$BASE/dnszones/$DOM.db" 2>/dev/null || true
    if [ ! -s "$BASE/dnszones/$DOM.db" ]; then rm -f "$BASE/dnszones/$DOM.db"; fi
  done
fi

# 3c. mail-paths.txt — <address>\t<abs Maildir> for the restore-time Maildir
#     sync into the staging mail tree (parity with Plesk's mail-paths.txt).
#     CyberPanel stores mail at /home/vmail/<domain>/<local>/Maildir;
#     e_users.email is the full address, e_domains maps the mail domain to the
#     website (domainOwner_id = WID). The Maildir rsync + ImportMailboxes push
#     into Stalwart land in a follow-up step; this manifests the inventory.
#     Two columns (mysql -N -B tab-separates) so the tab is real, not escaped.
MYQ "SELECT u.email, CONCAT('/home/vmail/', SUBSTRING_INDEX(u.email, '@', -1), '/', SUBSTRING_INDEX(u.email, '@', 1), '/Maildir') FROM e_users u JOIN e_domains d ON u.emailOwner_id = d.domain WHERE d.domainOwner_id = $WID" > "$BASE/mail-paths.txt" 2>/dev/null || true
if [ ! -s "$BASE/mail-paths.txt" ]; then rm -f "$BASE/mail-paths.txt"; fi

# 4. cron/<domain> — the externalApp user's crontab. Guard externalApp against
#    the same allow-list the Go side enforces before it reaches crontab -u.
if printf '%%s' "$EXTAPP" | grep -Eq '^[a-z_][a-z0-9._-]{0,63}$'; then
  crontab -u "$EXTAPP" -l > "$BASE/cron/$ACCT" 2>/dev/null || true
  if [ ! -s "$BASE/cron/$ACCT" ]; then rm -f "$BASE/cron/$ACCT"; fi
fi

# 5. homedir/.ssh/authorized_keys — CyberPanel keeps the site home at
#    /home/<domain>/; copy the account's authorized_keys if present.
if [ -r "/home/$ACCT/.ssh/authorized_keys" ]; then
  cp "/home/$ACCT/.ssh/authorized_keys" "$BASE/homedir/.ssh/authorized_keys"
fi
if [ ! -s "$BASE/homedir/.ssh/authorized_keys" ]; then rm -f "$BASE/homedir/.ssh/authorized_keys"; fi

# 6. tar it up. cp/ FIRST (ParseTarball wrapper detection — see above), then
#    the areas that exist. Last stdout line = the path the caller reads.
TARARGS="cpmove-$ACCT/cp"
for d in mysql dnszones cron homedir domains-paths.txt mail-paths.txt; do
  if [ -e "$BASE/$d" ]; then TARARGS="$TARARGS cpmove-$ACCT/$d"; fi
done
tar -czf "$OUT" -C "$TMP" $TARARGS
rm -rf "$TMP"
echo "$OUT"
`, acct, dbn)

	out, err := s.run(subctx, BackupUserTimeout, script)
	if err != nil {
		return "", fmt.Errorf("cyberpanel synthesize cpmove: %w (stdout=%q)", err, truncForLog(string(out), 1024))
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	path := strings.TrimSpace(lines[len(lines)-1])
	if path == "" {
		return "", errors.New("cyberpanel synthesize cpmove: empty tarball path")
	}
	return path, nil
}

// PullFile streams a source-side file to a local path over the session's SSH
// client (shared migrate helper).
func (d *Discoverer) PullFile(ctx context.Context, raw interface{}, remotePath, localPath string) (int64, error) {
	s, ok := raw.(*session)
	if !ok || s == nil {
		return 0, errors.New("PullFile: bad session")
	}
	return migrate.PullFileViaSSH(ctx, s.client, remotePath, localPath)
}

// RemoveRemote deletes the synthesized source-side tarball after it's pulled
// (JAB-50). Allowlist: only /tmp/cpmove-* with no .. traversal — a full account
// archive must not linger on a possibly-shared source host.
func (d *Discoverer) RemoveRemote(ctx context.Context, raw interface{}, path string) error {
	s, ok := raw.(*session)
	if !ok || s == nil {
		return errors.New("RemoveRemote: bad session")
	}
	if !remoteCpmovePath.MatchString(path) || strings.Contains(path, "..") {
		return fmt.Errorf("RemoveRemote: refuses non-cpmove path %q", path)
	}
	_, err := s.run(ctx, 30*time.Second, "rm -f -- "+shellSingleQuote(path))
	return err
}

// truncForLog bounds stderr/stdout surfaced in error messages.
func truncForLog(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return textcut.Bytes(s, n) + "...[truncated]"
}
