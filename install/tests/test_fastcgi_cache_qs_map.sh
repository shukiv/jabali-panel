#!/usr/bin/env bash
# install/tests/test_fastcgi_cache_qs_map.sh — the page-cache query-string map
# treats marketing tracking parameters (including flsid) as cacheable, and any
# other parameter as "other" (bypass).
#
# Run from repo root:
#     bash install/tests/test_fastcgi_cache_qs_map.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

conf=install/nginx/jabali-fastcgi-cache.conf
fail=0
ok() { echo "PASS: $1"; }
bad() { echo "FAIL: $1"; fail=1; }

re=$(sed -n 's/^[[:space:]]*"~\*\(.*\)"[[:space:]]*tracking;.*$/\1/p' "$conf")
if [ -z "$re" ]; then
  echo "FAIL: could not extract the tracking regex from $conf" >&2
  exit 1
fi

# nginx "~*" is case-insensitive PCRE.
is_tracking() { printf '%s' "$1" | grep -qiP -- "$re"; }

for q in 'flsid=abc123' 'FLSID=abc' 'utm_source=x&flsid=abc' \
  'flsid=abc&utm_campaign=y' 'gclid=1' 'fbclid=1&utm_medium=email'; do
  if is_tracking "$q"; then ok "tracking: $q"; else bad "expected tracking: $q"; fi
done

for q in 'flsid=abc&flashy_cart=1' 'flashy_order=1&order_id=5&flsid=abc' \
  'p=5&flsid=abc' 'flsidx=1' 'xflsid=1' 'flashy=abc' 'email=a%40b.c' 's=term'; do
  if is_tracking "$q"; then bad "expected other: $q"; else ok "other: $q"; fi
done

exit "$fail"
