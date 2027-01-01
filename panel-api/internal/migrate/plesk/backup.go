package plesk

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

// BackupUserTimeout bounds the source-side metadata build. The tarball is
// SMALL (meta + DB dumps only — docroots and Maildirs are manifested for
// separate rsync, never bundled), so this is generous.
const BackupUserTimeout = 60 * time.Minute

// BackupUser synthesises a cpanel-cpmove-shaped METADATA tarball on the
// Plesk source so the existing cpanel restore writers (migration.import_run)
// consume it unchanged — the same approach the directadmin importer uses.
//
// CRITICAL: the homedir (docroots) and Maildirs are NOT bundled. Bundling a
// multi-GB production account into /tmp would batter a live source box. We
// emit `domains-paths.txt` (docroot manifest) + `mail-paths.txt` (Maildir
// manifest); the restore stage rsyncs those directly source→dest so a
// transient failure resumes instead of re-tarring gigabytes.
//
// Produced layout (in a unique mktemp -d work folder): unique /tmp/cpmove-XXXXXXXXXX file (owner-only; a few KB — metadata only)
//
//	cpmove-<slug>/
//	  cp/<slug>            CONTACTEMAIL / USER / DNS meta
//	  databases.txt        <db name> per line (dumped + streamed at restore)
//	  domains-paths.txt    <domain>\t<abs docroot>  (rsynced at restore)
//	  mail-paths.txt       <address>\t<abs Maildir> (rsynced at restore)
//	  dnszones/<dom>.db    stub per domain (ImportDomains needs the name)
//	  cron                 the subscription sysuser's crontab (GH #429:
//	                       top-level `cron` FILE = cPanel full-backup-wizard
//	                       layout, which cpanel.ParseTarball classifies into
//	                       CronFiles and the shared cpanel.ImportCron
//	                       consumes at import — rows land Enabled=false for
//	                       operator review). Absent when the subscription
//	                       has no sysuser or an empty crontab.
//
// DB dumps are NOT bundled: a live production database can be many GB (a
// real box carried a 6.9 GB WordPress DB), so bundling a mysqldump into a
// /tmp tarball would batter the source and blow its disk. The restore stage
// streams each dump directly (mysqldump | ssh dest). Read access needs root
// (Plesk admin DB creds live at /etc/psa/.psa.shadow).
func (d *Discoverer) BackupUser(ctx context.Context, raw interface{}, account string) (string, error) {
	s, ok := raw.(*session)
	if !ok || s == nil {
		return "", errors.New("BackupUser: bad session")
	}
	if !looksLikePleskSubscription(account) {
		return "", fmt.Errorf("BackupUser: invalid subscription %q", account)
	}

	subctx, cancel := context.WithTimeout(ctx, BackupUserTimeout)
	defer cancel()

	acct := shellQuote(account)
	slug := pleskSlug(account)
	script := fmt.Sprintf(`set -e
SUB=%s
SLUG=%s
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
TMP=$(mktemp -d /tmp/jabali-migrate-plesk-XXXXXXXXXX)
OUT=$(mktemp /tmp/cpmove-XXXXXXXXXX)
VHOST=/var/www/vhosts/$SUB
MAILNAMES=%s

mkdir -p "$TMP/cpmove-$SLUG/cp" "$TMP/cpmove-$SLUG/dnszones" "$TMP/cpmove-$SLUG/userdata"

# 1. cp/<slug> — meta the cpanel PeekAccountMeta reader expects.
{
  echo "USER=$SLUG"
  echo "DNS=$SUB"
  OWNER_EMAIL=$(plesk db -Ne "SELECT c.email FROM domains d JOIN clients c ON d.cl_id=c.id WHERE d.name='$SUB' LIMIT 1" 2>/dev/null || true)
  [ -n "$OWNER_EMAIL" ] && echo "CONTACTEMAIL=$OWNER_EMAIL"
} > "$TMP/cpmove-$SLUG/cp/$SLUG"

# 2. databases.txt — MANIFEST only (one db name per line). The dumps are
#    streamed directly at restore (mysqldump | ssh dest); bundling a
#    multi-GB dump into this /tmp tarball would batter the source. We only
#    validate that admin DB creds resolve so restore won't surprise-fail.
if [ -r /etc/psa/.psa.shadow ] && MYSQL_PWD="$(cat /etc/psa/.psa.shadow)" mysql -uadmin -BN -e "SELECT 1" >/dev/null 2>&1; then
  :
elif mysql -uroot -BN -e "SELECT 1" >/dev/null 2>&1; then
  :
else
  echo "WARN: no MySQL admin creds (tried /etc/psa/.psa.shadow, root) — restore DB dumps will be skipped" >&2
fi
# GH #429: emit the engine as a second tab-separated column. Plesk records
#    PostgreSQL databases in this same table, and dumping one with mysqldump
#    fails at restore with a bare exit status 2 that names no cause.
plesk db -Ne "SELECT db.name, db.type FROM data_bases db JOIN domains d ON db.dom_id=d.id WHERE d.name='$SUB'" 2>/dev/null \
| awk 'NF' > "$TMP/cpmove-$SLUG/databases.txt" || true

# 3. domains-paths.txt — every domain of the subscription + its docroot,
#    for restore-time rsync (NOT bundled here).
plesk db -Ne "SELECT name FROM domains WHERE name='$SUB' OR webspace_id=(SELECT id FROM domains WHERE name='$SUB' LIMIT 1)" 2>/dev/null \
| while read -r DOM; do
    [ -z "$DOM" ] && continue
    # GH #429: the docroot is NOT always /var/www/vhosts/<dom>/httpdocs. Plesk
    # puts a whole subscription under ONE vhost dir keyed by the main domain,
    # and a subdomain/addon has a custom root under it (e.g. .../<main>/site1);
    # a no-hosting (mail/parked) domain has none. Read the real root from psa
    # hosting.www_root — the JOIN yields nothing for no-hosting domains, so they
    # are skipped. (Validated on Plesk Obsidian 18.0.79: shop.demolab.test ->
    # /var/www/vhosts/demolab.test/site1, second-demolab.test -> NULL.)
    DR=$(plesk db -Ne "SELECT h.www_root FROM domains d JOIN hosting h ON d.id=h.dom_id WHERE d.name='$DOM'" 2>/dev/null)
    [ -n "$DR" ] && [ -d "$DR" ] && printf '%%s\t%%s\n' "$DOM" "$DR" >> "$TMP/cpmove-$SLUG/domains-paths.txt"
    touch "$TMP/cpmove-$SLUG/dnszones/$DOM.db"
    # The domain's PHP version, in the cPanel userdata/<domain> form the
    # restore reads to give it a pool of that version. Plesk records it only
    # as the handler id (plesk-php83-fpm, plesk-php74-fastcgi); an OS-vendor
    # handler (fpm, cgi, module) names no version and the box default applies.
    PHPV=$(plesk db -Ne "SELECT h.php_handler_id FROM domains d JOIN hosting h ON d.id=h.dom_id WHERE d.name='$DOM'" 2>/dev/null \
      | sed -n 's/^plesk-php\([0-9]\)\([0-9]\)-.*/\1.\2/p' | head -1)
    # Use if for optional files so a false test at the end of a loop
    # can't abort the whole pipeline under set -e.
    if [ -n "$PHPV" ]; then
      printf 'phpversion: %%s\n' "$PHPV" > "$TMP/cpmove-$SLUG/userdata/$DOM"
    fi

    # 4. mail-paths.txt — match AuthoritativeMaildirs for this domain,
    #    including mail-only domains. Deleted mailboxes can leave directories.
    plesk db -Ne "SELECT m.mail_name FROM mail m JOIN domains d ON m.dom_id=d.id WHERE d.name='$DOM'" > "$TMP/mail-names"
    while read -r LOCAL; do
      case "$LOCAL" in
        ''|*/*|*\\*|*..*) continue ;;
      esac
      MD="$MAILNAMES/$DOM/$LOCAL/Maildir"
      if [ -d "$MD" ]; then
        printf '%%s\t%%s\n' "$LOCAL@$DOM" "$MD" >> "$TMP/cpmove-$SLUG/mail-paths.txt"
      fi
    done < "$TMP/mail-names"
  done

# 5. cron — the subscription sysuser's crontab (Plesk Scheduled Tasks run
#    from it). Written as a TOP-LEVEL cron FILE so cpanel.ParseTarball
#    classifies it into CronFiles (full-backup-wizard layout); the shared
#    cpanel.ImportCron then imports each line DISABLED for operator review
#    (GH #429: the Cron checkbox was a silent no-op for Plesk sources).
SYSUSER=$(plesk db -Ne "SELECT s.login FROM domains d JOIN hosting h ON h.dom_id=d.id JOIN sys_users s ON h.sys_user_id=s.id WHERE d.name='$SUB' LIMIT 1" 2>/dev/null)
if [ -n "$SYSUSER" ]; then
  crontab -l -u "$SYSUSER" > "$TMP/cpmove-$SLUG/cron" 2>/dev/null || true
  [ -s "$TMP/cpmove-$SLUG/cron" ] || rm -f "$TMP/cpmove-$SLUG/cron"
fi

# 6. tar the METADATA only (small).
tar -czf "$OUT" -C "$TMP" "cpmove-$SLUG"
rm -rf "$TMP"
echo "$OUT"
`, acct, shellQuote(slug), shellQuote(pleskMailnamesRoot))

	out, err := s.run(subctx, BackupUserTimeout, script)
	if err != nil {
		return "", fmt.Errorf("plesk synthesize cpmove: %w (stdout=%q)", err, truncForLog(string(out), 1024))
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	path := strings.TrimSpace(lines[len(lines)-1])
	if path == "" {
		return "", errors.New("plesk synthesize cpmove: empty path")
	}
	return path, nil
}

// PullFile streams a source-side file to a local path via the shared SSH
// helper (mirrors directadmin/cpanel PullFile).
func (d *Discoverer) PullFile(ctx context.Context, raw interface{}, remotePath, localPath string) (int64, error) {
	s, ok := raw.(*session)
	if !ok || s == nil {
		return 0, errors.New("PullFile: bad session")
	}
	return migrate.PullFileViaSSH(ctx, s.client, remotePath, localPath)
}

// RemoveRemote deletes the source-side backup archive after it's pulled.
// Allowlist: only /tmp/cpmove-* with no traversal — a metadata backup
// (DB dumps, contact email) must not linger on the source.
func (d *Discoverer) RemoveRemote(ctx context.Context, raw interface{}, path string) error {
	s, ok := raw.(*session)
	if !ok || s == nil {
		return errors.New("RemoveRemote: bad session")
	}
	if !remoteCpmovePath.MatchString(path) || strings.Contains(path, "..") {
		return fmt.Errorf("RemoveRemote: refuses non-cpmove path %q", path)
	}
	_, err := s.run(ctx, 30*time.Second, "rm -f -- "+shellQuote(path))
	return err
}

// looksLikePleskSubscription accepts a hostname-shaped subscription name
// (letters, digits, dot, hyphen). Rejects anything that could break out of
// the shell interpolation even though it is single-quoted downstream.
func looksLikePleskSubscription(s string) bool {
	if len(s) < 1 || len(s) > 253 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '.' || r == '-' || r == '_':
		default:
			return false
		}
	}
	return true
}

// pleskSlug turns a subscription domain into a filesystem-safe slug for the
// cpmove archive name (dots/hyphens → underscore).
func pleskSlug(sub string) string {
	repl := strings.NewReplacer(".", "_", "-", "_")
	return repl.Replace(strings.ToLower(sub))
}

// truncForLog bounds surfaced stdout/stderr in error envelopes.
func truncForLog(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return textcut.Bytes(s, n) + "...[truncated]"
}

// Slug exposes the subscription→archive-slug mapping to the pull/import
// wiring (which locates cpmove-<slug>/ inside the extracted tree).
func Slug(sub string) string { return pleskSlug(sub) }

// ValidSubscription reports whether s is a shell-safe Plesk subscription
// name — exported for the restore stage, which derives the vhost-extra
// rsync source as /var/www/vhosts/<subscription> and must refuse a name
// that could escape that directory (GH #429 follow-up).
func ValidSubscription(s string) bool { return looksLikePleskSubscription(s) }
