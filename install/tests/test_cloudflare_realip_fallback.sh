#!/usr/bin/env bash
# install/tests/test_cloudflare_realip_fallback.sh — install_cloudflare_realip
# on a fresh install must leave a real-IP file even when the fetched lists are
# unusable (a captive portal answering 200 with HTML). With no file yet it
# writes the built-in ranges; with a file already there it keeps that file.
#
# Run from repo root:
#     bash install/tests/test_cloudflare_realip_fallback.sh
set -uo pipefail
cd "$(dirname "$0")/../.."

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
conf="$tmp/jabali-cloudflare-realip.conf"

# Extract the function; point it at a temp file and drop the root-only chown.
awk '$0=="install_cloudflare_realip() {"{p=1} p{print} p&&/^}$/{exit}' install.sh |
  sed -e "s|/etc/nginx/conf.d/jabali-cloudflare-realip.conf|$conf|" -e 's/ -o root -g root//' >"$tmp/fn.sh"
[[ -s "$tmp/fn.sh" ]] || { echo "FAIL: install_cloudflare_realip not found in install.sh"; exit 1; }

run() {
  (
    _log() { :; }; _ok() { :; }; _warn() { :; }
    curl() { echo "<html>captive portal</html>"; }
    nginx() { return 0; }
    systemctl() { return 0; }
    source "$tmp/fn.sh"
    install_cloudflare_realip
  )
}

fail=0
rm -f "$conf"
run
if [[ ! -f "$conf" ]]; then
  echo "FAIL: no file written when the fetched lists are unusable and none existed"; fail=1
else
  grep -qx 'set_real_ip_from 173.245.48.0/20;' "$conf" || { echo "FAIL: built-in IPv4 ranges missing"; fail=1; }
  grep -qx 'set_real_ip_from 2400:cb00::/32;' "$conf" || { echo "FAIL: built-in IPv6 ranges missing"; fail=1; }
  grep -qx 'real_ip_header CF-Connecting-IP;' "$conf" || { echo "FAIL: real_ip_header missing"; fail=1; }
  grep -q 'html\|portal' "$conf" && { echo "FAIL: unvalidated network text reached the file"; fail=1; }
fi

printf 'set_real_ip_from 10.9.8.0/24;\n' >"$conf"
cp "$conf" "$tmp/before"
run
cmp -s "$conf" "$tmp/before" || { echo "FAIL: existing file was changed by an unusable fetch"; fail=1; }

((fail)) && exit 1
echo "PASS: realip fallback written only when no file exists"
