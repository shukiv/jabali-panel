#!/usr/bin/env bash
# install/tests/test_pma_session_path.sh — phpMyAdmin and Adminer keep their
# PHP sessions in their own folder, not in the shared /tmp.
#
# The signon session holds the database login, so its file must live in a
# folder only the admin pool can read, be cleaned up, and be the same folder
# in all three places that name it (sso.php, config.inc.php, the pool).
#
# Source-level only: nothing on the host is touched.
#
# Run from repo root:
#     bash install/tests/test_pma_session_path.sh
#
# Exit 0 = pass.
set -euo pipefail

cd "$(dirname "$0")/../.."

fail=0
bad() { echo "FAIL: $*"; fail=1; }

# --- the three literals -------------------------------------------------
sso_path=$(sed -n "s/^const JABALI_SSO_SAVE_PATH *= *'\([^']*\)';.*/\1/p" install/phpmyadmin/sso.php)
cfg_path=$(sed -n "s/^\\\$cfg\['SessionSavePath'\] = '\([^']*\)';.*/\1/p" install.sh)

pool=$(awk '/jabali-pma\.conf <<'"'"'POOLEOF'"'"'$/{on=1; next} on && /^POOLEOF$/{exit} on' install.sh)
[[ -n "$pool" ]] || { echo "FAIL: jabali-pma.conf heredoc not found in install.sh"; exit 1; }
pool_path=$(sed -n 's/^php_value\[session\.save_path\] = *\(.*[^ ]\) *$/\1/p' <<<"$pool")

[[ -n "$sso_path" ]]  || bad "sso.php has no JABALI_SSO_SAVE_PATH literal"
[[ -n "$cfg_path" ]]  || bad "install.sh has no \$cfg['SessionSavePath'] literal"
[[ -n "$pool_path" ]] || bad "jabali-pma.conf has no php_value[session.save_path]"

if [[ "$sso_path" != "$cfg_path" || "$cfg_path" != "$pool_path" ]]; then
  bad "session path differs: sso.php='$sso_path' config.inc.php='$cfg_path' pool='$pool_path'"
fi

for p in "$sso_path" "$cfg_path" "$pool_path"; do
  case "$p" in
    /tmp|/tmp/*|/var/tmp|/var/tmp/*|/opt/phpmyadmin|/opt/phpmyadmin/*|"")
      bad "session path '$p' is a shared or web-served folder" ;;
  esac
done

# --- pool: open_basedir, gc ----------------------------------------------
basedir=$(sed -n 's/^php_admin_value\[open_basedir\] = *//p' <<<"$pool")
if [[ -z "$pool_path" || ":$basedir:" != *":$pool_path:"* ]]; then
  bad "open_basedir ('$basedir') does not list '$pool_path'"
fi
gc=$(sed -n 's/^php_value\[session\.gc_probability\] = *//p' <<<"$pool")
if [[ "$gc" != "1" ]]; then
  bad "pool must set session.gc_probability to 1, got '${gc:-<none>}'"
fi
# gc_divisor 1 = collect on every session start, so expired sessions (they
# hold database logins) go at the next sign-on, not at the daily tmpfiles run.
gcdiv=$(sed -n 's/^php_value\[session\.gc_divisor\] = *//p' <<<"$pool")
if [[ "$gcdiv" != "1" ]]; then
  bad "pool must set session.gc_divisor to 1, got '${gcdiv:-<none>}'"
fi

# --- sso.php: new id before the first session write -----------------------
start=$(grep -n 'session_start()' install/phpmyadmin/sso.php | head -1 | cut -d: -f1 || true)
regen=$(grep -n 'session_regenerate_id(true)' install/phpmyadmin/sso.php | head -1 | cut -d: -f1 || true)
write=$(grep -n '\$_SESSION\[' install/phpmyadmin/sso.php | head -1 | cut -d: -f1 || true)
if [[ -z "$start" || -z "$regen" || -z "$write" ]] || ! (( start < regen && regen < write )); then
  bad "sso.php needs session_start() < session_regenerate_id(true) < first \$_SESSION[ write (got ${start:-?} / ${regen:-?} / ${write:-?})"
fi

# --- pma drop-in: private /tmp --------------------------------------------
dropin=$(awk '/jabali-fpm@pma\.service\.d\/slice\.conf <<DROPINEOF$/{on=1; next} on && /^DROPINEOF$/{exit} on' install.sh)
grep -qx 'PrivateTmp=yes' <<<"$dropin" || bad "jabali-fpm@pma drop-in lacks PrivateTmp=yes"

# --- tmpfiles entry --------------------------------------------------------
if ! grep -Eq '^d +/var/lib/jabali-pma/sessions +0700 +www-data +www-data +[0-9]+[a-z]+ *$' install.sh; then
  bad "no tmpfiles 'd /var/lib/jabali-pma/sessions 0700 www-data www-data <age>' line in install.sh"
fi
grep -q 'jabali-pma-sessions\.conf' install.sh || bad "install.sh does not write /etc/tmpfiles.d/jabali-pma-sessions.conf"

# --- provision_new_software sweeps the old files after the pool -------------
prov=$(awk '/^provision_new_software\(\)/{on=1} on{print} on && /^}/{exit}' install.sh)
pool_ln=$(grep -n 'install_phpmyadmin_fpm_pool' <<<"$prov" | head -1 | cut -d: -f1 || true)
sweep_ln=$(grep -n "find /tmp -maxdepth 1 -type f -name 'sess_\*' -user www-data -delete" <<<"$prov" | head -1 | cut -d: -f1 || true)
if [[ -z "$pool_ln" || -z "$sweep_ln" ]] || ! (( sweep_ln > pool_ln )); then
  bad "provision_new_software must run the /tmp sess_* sweep after install_phpmyadmin_fpm_pool"
fi

# --- update.go: folder exists before sso.php is installed --------------------
upd=panel-api/cmd/server/update.go
mk=$(grep -n 'install -d -m 0700 -o www-data -g www-data /var/lib/jabali-pma/sessions' "$upd" | head -1 | cut -d: -f1 || true)
sso=$(grep -n 'install/phpmyadmin/sso.php /opt/phpmyadmin/current/sso.php' "$upd" | head -1 | cut -d: -f1 || true)
if [[ -z "$mk" || -z "$sso" ]] || ! (( mk < sso )); then
  bad "update.go must create the session folder before the sso.php install line"
fi

# --- A. sso.php fails closed when the folder is missing ------------------------
sso=install/phpmyadmin/sso.php
# The folder is named once (the constant); every call uses it: no fallback path.
if [[ "$(grep -c "^const JABALI_SSO_SAVE_PATH" "$sso" || true)" != "1" ]]; then
  bad "sso.php must define JABALI_SSO_SAVE_PATH exactly once"
fi
if grep 'session_save_path(' "$sso" | grep -v 'session_save_path(JABALI_SSO_SAVE_PATH);' >/dev/null; then
  bad "sso.php must call session_save_path() only with JABALI_SSO_SAVE_PATH (no fallback path)"
fi
if grep -q "/var/lib/jabali-pma/sessions\|'/tmp" <(grep -v '^const JABALI_SSO_SAVE_PATH\|^ *//\|^ \*' "$sso"); then
  bad "sso.php names a session folder outside JABALI_SSO_SAVE_PATH"
fi
if ! grep -Eq '!\s*session_start\(\)' "$sso" || ! grep -q 'session_status() *!== *PHP_SESSION_ACTIVE' "$sso"; then
  bad "sso.php must check the session_start() result and session_status() === PHP_SESSION_ACTIVE"
fi
if ! grep -q 'http_response_code(500)' "$sso"; then
  bad "sso.php must send a 500 when the session cannot start"
fi
start_ln=$(grep -n '!.*session_start()' "$sso" | head -1 | cut -d: -f1 || true)
write_ln=$(grep -n '\$_SESSION\[' "$sso" | head -1 | cut -d: -f1 || true)
exit_ln=$(awk -v s="${start_ln:-0}" 'NR>=s && /(^|[^_a-z])exit(;|\()/ {print NR; exit}' "$sso" || true)
if [[ -z "$start_ln" || -z "$write_ln" || -z "$exit_ln" ]] || ! (( start_ln <= exit_ln && exit_ln < write_ln )); then
  bad "sso.php must exit after a failed session_start() and before the first \$_SESSION[ write (got ${start_ln:-?} / ${exit_ln:-?} / ${write_ln:-?})"
fi

if command -v php >/dev/null 2>&1; then
  scratch=$(mktemp -d)
  # The sign-in start block, with the constants it uses.
  block=$(grep '^const JABALI_SSO_' "$sso"; awk '/^session_save_path\(/{on=1} on{print} on && /session_regenerate_id\(true\)/{exit}' "$sso")
  count_sess() { { ls /tmp/sess_* /var/lib/php/sessions/sess_* "$scratch"/sess_* 2>/dev/null || true; } | wc -l; }
  before=$(count_sess)
  # Missing folder: must fail, reach nothing after the block, create no file.
  code=${block//\/var\/lib\/jabali-pma\/sessions/$scratch/missing}
  out=$(php -n -r "$code echo 'REACHED';" 2>/dev/null || true)
  if [[ "$out" == *REACHED* ]]; then
    bad "sso.php start block continued with a missing session folder"
  fi
  if [[ "$(count_sess)" != "$before" || -e "$scratch/missing" ]]; then
    bad "sso.php start block wrote a session file or folder with a missing session folder"
  fi
  # Control: an existing folder must get through the same block.
  mkdir -m 0700 "$scratch/ok"
  code=${block//\/var\/lib\/jabali-pma\/sessions/$scratch/ok}
  out=$(php -n -r "$code echo 'REACHED';" 2>/dev/null || true)
  if [[ "$out" != *REACHED* ]]; then
    bad "control: sso.php start block did not run with an existing session folder"
  fi
else
  echo "NOTE: php not installed — skipping the missing-folder run of sso.php's start block"
fi

# --- B. the /tmp sweep in the pool function runs after the pool restart ------
poolfn=$(awk '/^install_phpmyadmin_fpm_pool\(\)/{on=1} on{print} on && /^}/{exit}' install.sh)
restart_ln=$(grep -n 'systemctl restart jabali-fpm@pma.service' <<<"$poolfn" | head -1 | cut -d: -f1 || true)
psweep_ln=$(grep -n "find /tmp -maxdepth 1 -type f -name 'sess_\*' -user www-data -delete" <<<"$poolfn" | head -1 | cut -d: -f1 || true)
if [[ -z "$restart_ln" || -z "$psweep_ln" ]] || ! (( psweep_ln > restart_ln )); then
  bad "install_phpmyadmin_fpm_pool must sweep /tmp sess_* after restarting jabali-fpm@pma (got restart ${restart_ln:-?} / sweep ${psweep_ln:-?})"
fi

# --- C. parent folder root-owned, only sessions/ belongs to www-data ---------
parent_re='^[[:space:]]*install -d -m 0755 -o root -g root /var/lib/jabali-pma$'
sess_re='^[[:space:]]*install -d -m 0700 -o www-data -g www-data /var/lib/jabali-pma/sessions$'
for fn in install_phpmyadmin install_phpmyadmin_fpm_pool; do
  body=$(awk -v f="^${fn}\\\\(\\\\)" '$0 ~ f{on=1} on{print} on && /^}/{exit}' install.sh)
  grep -Eq "$parent_re" <<<"$body" || bad "$fn must 'install -d -m 0755 -o root -g root /var/lib/jabali-pma'"
  grep -Eq "$sess_re" <<<"$body"   || bad "$fn must 'install -d -m 0700 -o www-data -g www-data /var/lib/jabali-pma/sessions'"
done
if grep -E 'install -d .*www-data.* /var/lib/jabali-pma$' install.sh "$upd" >/dev/null; then
  bad "/var/lib/jabali-pma itself must never be owned by or writable for www-data"
fi
if grep -E '^d +/var/lib/jabali-pma +' install.sh >/dev/null; then
  bad "tmpfiles must not manage /var/lib/jabali-pma itself, only .../sessions"
fi
grep -q 'install -d -m 0755 -o root -g root /var/lib/jabali-pma; ' "$upd" || bad "update.go must create /var/lib/jabali-pma as root 0755"

if [[ "$fail" -ne 0 ]]; then
  exit 1
fi
echo "PASS: phpMyAdmin/Adminer sessions live in their own folder"
