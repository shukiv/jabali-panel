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
sso_path=$(sed -n "s/^session_save_path('\([^']*\)');.*/\1/p" install/phpmyadmin/sso.php)
cfg_path=$(sed -n "s/^\\\$cfg\['SessionSavePath'\] = '\([^']*\)';.*/\1/p" install.sh)

pool=$(awk '/jabali-pma\.conf <<'"'"'POOLEOF'"'"'$/{on=1; next} on && /^POOLEOF$/{exit} on' install.sh)
[[ -n "$pool" ]] || { echo "FAIL: jabali-pma.conf heredoc not found in install.sh"; exit 1; }
pool_path=$(sed -n 's/^php_value\[session\.save_path\] = *\(.*[^ ]\) *$/\1/p' <<<"$pool")

[[ -n "$sso_path" ]]  || bad "sso.php has no session_save_path('...') literal"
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
if [[ ! "$gc" =~ ^[1-9][0-9]*$ ]]; then
  bad "pool must set session.gc_probability to a non-zero value, got '${gc:-<none>}'"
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

if [[ "$fail" -ne 0 ]]; then
  exit 1
fi
echo "PASS: phpMyAdmin/Adminer sessions live in their own folder"
