#!/usr/bin/env bash
# install/tests/test_panel_assets_cache_errors.sh — the panel vhost marks
# /assets/ responses immutable for a year. With `always`, nginx put that header
# on errors too, so a chunk the panel answered with 429 (or 404) stayed broken
# in the browser for a year after the server recovered. Only 2xx/3xx may carry it.
#
# Run from repo root:
#     bash install/tests/test_panel_assets_cache_errors.sh
set -euo pipefail

cd "$(dirname "$0")/../.."
tmpl=install/nginx/jabali-panel-vhost.conf.tmpl

n=$(grep -c 'Cache-Control "public, max-age=31536000, immutable"' "$tmpl" || true)
if [[ "$n" -lt 2 ]]; then
  echo "FAIL: expected the immutable Cache-Control in both /assets/ locations, found $n"
  exit 1
fi
if grep -n 'immutable" *always' "$tmpl"; then
  echo "FAIL: the immutable Cache-Control must not use 'always' (it would cache 4xx/5xx)"
  exit 1
fi
echo "PASS: /assets/ immutable Cache-Control applies to 2xx/3xx only"
