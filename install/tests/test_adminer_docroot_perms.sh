#!/usr/bin/env bash
# install/tests/test_adminer_docroot_perms.sh — code the www-data admin pool
# (Adminer, phpMyAdmin, the hostname docroot) loads is root-owned, so PHP
# running in that pool cannot rewrite it.
#
# Asserts:
#   1. install_adminer has no `chown -R www-data:www-data` on its docroot and
#      installs its two PHP files root:www-data 0640.
#   2. The convergers exist and provision_new_software (the update path) calls
#      the Adminer and hostname ones; install_phpmyadmin extracts with
#      --no-same-owner and calls its converger.
#   3. Behaviour on a temp tree (chown stubbed: the test is unprivileged and
#      the stub logs the owner it was asked for): Adminer dirs 0750, files
#      0640, root:www-data requested with -hR; a symlink inside is not
#      followed; an absent dir is a no-op. phpMyAdmin tree 0755/0644 with
#      config.inc.php and sso.php 0640 root:www-data. When run as root the
#      real owner is also checked (SKIP otherwise).
#
# Run from repo root:  bash install/tests/test_adminer_docroot_perms.sh
set -uo pipefail
cd "$(dirname "$0")/../.."

work=$(mktemp -d "${TMPDIR:-/tmp}/adminer-perms-test.XXXXXX")
trap 'rm -rf "$work"' EXIT
fail=0
failed() { echo "FAIL: $*"; fail=1; }

body() { awk -v n="$1" '$0 ~ "^"n"\\(\\) \\{" {p=1} p {print} p && /^}/ {exit}' install.sh; }
# grep without -q reads all input: with pipefail, -q exiting early SIGPIPEs awk and flips the result.
gq() { grep "$@" >/dev/null; }

# 1 + 2: static.
body install_adminer | gq 'chown -R www-data:www-data' && failed "1: install_adminer still chowns the docroot to www-data"
body install_adminer | gq 'converge_adminer_docroot_perms' || failed "1: install_adminer does not call the converger"
body install_adminer | gq 'converge_adminer_plugin' || failed "1: install_adminer does not install the plugin files"
[[ $(body converge_adminer_plugin | grep -c -- '-m 0640 -o root -g www-data') -eq 2 ]] || failed "1: index.php / sso plugin not installed root:www-data 0640"
for f in converge_adminer_docroot_perms converge_hostname_docroot_perms converge_phpmyadmin_tree_perms; do
  [[ -n "$(body "$f")" ]] || failed "2: $f missing"
done
body converge_adminer_docroot_perms | gq 'root:www-data 0750 0640' || failed "2: Adminer converger is not root:www-data 0750/0640"
body provision_new_software | gq 'converge_adminer_docroot_perms' || failed "2: provision_new_software does not call the Adminer converger"
body provision_new_software | gq 'converge_hostname_docroot_perms' || failed "2: provision_new_software does not call the hostname converger"
body provision_new_software | gq 'reconstruct_server_env_from_db' || failed "2: provision_new_software does not read the hostname from the DB when JABALI_SRV_HOSTNAME is unset (update path)"
body install_phpmyadmin | gq -- 'tar --no-same-owner' || failed "2: phpMyAdmin extracted with the archive's owners"
body install_phpmyadmin | gq 'converge_phpmyadmin_tree_perms' || failed "2: install_phpmyadmin does not call its converger"

# 3: behaviour. Load only the helpers.
mkdir -p "$work/bin"
cat >"$work/bin/chown" <<STUB
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"$work/chown.log"
[[ \$(id -u) -eq 0 ]] && exec /usr/bin/chown "\$@"
exit 0
STUB
chmod +x "$work/bin/chown"
{ body _rootown_tree; body converge_adminer_docroot_perms; body converge_hostname_docroot_perms; body converge_phpmyadmin_tree_perms; } >"$work/lib.sh"
export PATH="$work/bin:$PATH"
# shellcheck disable=SC1091
source "$work/lib.sh"

mode() { /usr/bin/stat -c %a "$1"; }

a="$work/adminer"
mkdir -p "$a/sub" "$work/outside"
echo x >"$a/adminer.php"; echo x >"$a/sub/p.php"; echo keep >"$work/outside/f"
chmod 0777 "$a" "$a/sub"; chmod 0666 "$a/adminer.php" "$a/sub/p.php"; chmod 0666 "$work/outside/f"
ln -s "$work/outside" "$a/link"
JABALI_ADMINER_DIR="$a" converge_adminer_docroot_perms
[[ $(mode "$a") == 750 && $(mode "$a/sub") == 750 ]] || failed "3: Adminer dirs not 0750"
[[ $(mode "$a/adminer.php") == 640 && $(mode "$a/sub/p.php") == 640 ]] || failed "3: Adminer files not 0640"
[[ $(mode "$work/outside/f") == 666 ]] || failed "3: a symlink inside the docroot was followed"
grep -qxF -- "-hR root:www-data $a" "$work/chown.log" || failed "3: Adminer tree not chowned -hR root:www-data: $(cat "$work/chown.log")"
converge_adminer_docroot_perms "$work/absent" || failed "3: an absent docroot is not a no-op"
[[ ! -e "$work/absent" ]] || failed "3: converger created the absent dir"

p="$work/pma"
mkdir -p "$p/phpMyAdmin-5-all-languages/libraries"
ln -s "$p/phpMyAdmin-5-all-languages" "$p/current"
echo x >"$p/current/libraries/Core.php"; echo x >"$p/current/config.inc.php"; echo x >"$p/current/sso.php"
chmod 0777 "$p/current/libraries"; chmod 0666 "$p/current/libraries/Core.php" "$p/current/config.inc.php" "$p/current/sso.php"
JABALI_PMA_ROOT="$p" converge_phpmyadmin_tree_perms
[[ $(mode "$p/current/libraries") == 755 && $(mode "$p/current/libraries/Core.php") == 644 ]] || failed "3: phpMyAdmin code not 0755/0644"
[[ $(mode "$p/current/config.inc.php") == 640 && $(mode "$p/current/sso.php") == 640 ]] || failed "3: config.inc.php / sso.php not 0640"
grep -qxF -- "root:www-data $p/current/sso.php" "$work/chown.log" || failed "3: sso.php not root:www-data"

if [[ $(id -u) -eq 0 ]]; then
  [[ $(/usr/bin/stat -c %U:%G "$a/adminer.php") == root:www-data ]] || failed "3: real owner of adminer.php"
else
  echo "SKIP: real-owner check (not root)"
fi

((fail)) && exit 1
echo "PASS: test_adminer_docroot_perms"
