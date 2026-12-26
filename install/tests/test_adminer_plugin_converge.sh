#!/usr/bin/env bash
# install/tests/test_adminer_plugin_converge.sh — the Adminer plugin and its
# nginx snippet reach existing servers, and nginx runs PHP for index.php only.
#
# Asserts install.sh:
#   1. converge_adminer_plugin exists, returns early when the Adminer dir is
#      missing, installs both files with -m 0640 -o root -g www-data, and never
#      chowns or chmods the Adminer directory.
#   2. Both install_adminer and provision_new_software call it.
#   3. The jabali-adminer.conf snippet runs PHP for index.php only and answers
#      404 for every other .php file.
#
# Run from repo root:  bash install/tests/test_adminer_plugin_converge.sh
set -euo pipefail
cd "$(dirname "$0")/../.."

fail=0
# The nginx heredoc has its own column-0 braces: read the whole function, up to the
# first column-0 `}` after the heredoc ends.
fn=$(awk '/^converge_adminer_plugin\(\) \{$/{on=1} on{print} on && /^NGINXEOF$/{seen=1} on && seen && /^\}$/{exit}' install.sh)
if [[ -z "$fn" ]]; then
  echo "FAIL: converge_adminer_plugin not found in install.sh"
  fail=1
else

if ! grep -qE '\[\[ -d "\$\{adminer_dir\}" \]\] \|\| return 0' <<<"$fn"; then
  echo "FAIL: converge_adminer_plugin must return early when the Adminer dir is missing"
  fail=1
fi
for f in index.php jabali-sso-plugin.php; do
  if ! grep -qE "install -m 0640 -o root -g www-data .*install/adminer/${f//./\\.}" <<<"$fn"; then
    echo "FAIL: converge_adminer_plugin must install $f with -m 0640 -o root -g www-data"
    fail=1
  fi
done
if grep -vE '^[[:space:]]*chmod 0644 "\$\{(tmp|keep)\}"$' <<<"$fn" | grep -nE '(^|[[:space:]])(chown|chmod)[[:space:]]'; then
  echo "FAIL: converge_adminer_plugin must not chown or chmod anything (except the snippet's own temp files)"
  fail=1
fi
if grep -qE 'curl|wget' <<<"$fn"; then
  echo "FAIL: converge_adminer_plugin must not download anything"
  fail=1
fi

fi

for caller in install_adminer provision_new_software; do
  body=$(awk "/^${caller}\\(\\) \\{\$/,/^\\}\$/" install.sh)
  if ! grep -qE '(^|[[:space:]&])converge_adminer_plugin([[:space:]]|$)' <<<"$body"; then
    echo "FAIL: ${caller} does not call converge_adminer_plugin"
    fail=1
  fi
done

snip=$(awk '/cat > "\$\{tmp\}" <<'"'"'NGINXEOF'"'"'$/{on=1; next} on && /^NGINXEOF$/{exit} on' install.sh)
if ! grep -qF 'location ~ ^/jabali-adminer/index\.php$ {' <<<"$snip"; then
  echo "FAIL: snippet must run PHP for /jabali-adminer/index.php only"
  fail=1
fi
if grep -qF '.+\.php$' <<<"$snip"; then
  echo "FAIL: snippet still runs PHP for every .php file"
  fail=1
fi
if ! grep -qE '^[[:space:]]*location ~ \\\.php\$ \{ return 404; \}' <<<"$snip"; then
  echo "FAIL: snippet must answer 404 for every other .php file"
  fail=1
fi
if [[ "$(grep -c 'fastcgi_pass' <<<"$snip")" != "1" ]]; then
  echo "FAIL: snippet must have exactly one fastcgi_pass"
  fail=1
fi

[[ "$fail" -eq 0 ]] || exit 1
echo "PASS: Adminer plugin converger and index.php-only nginx snippet"
