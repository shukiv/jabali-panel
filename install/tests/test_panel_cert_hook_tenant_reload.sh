#!/usr/bin/env bash
# install/tests/test_panel_cert_hook_tenant_reload.sh — after certbot's timer
# renews a TENANT lineage, the deploy hook reloads nginx (and touches nothing
# else). The tenant vhost points at the live/ path, so nothing rewrites it,
# and nginx keeps serving the old cert from memory until a reload.
#
# Behavioural: runs the hook with stub hostname/nginx/systemctl on PATH and a
# fake tenant lineage; the tenant arm exits before anything writes under /etc.
#
# Run from repo root:
#     bash install/tests/test_panel_cert_hook_tenant_reload.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

hook="install/letsencrypt/jabali-panel-cert.sh"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fail=0

mkdir -p "$tmp/bin" "$tmp/live/tenant.example"
: >"$tmp/live/tenant.example/fullchain.pem"
: >"$tmp/live/tenant.example/privkey.pem"
printf '#!/bin/sh\necho panel.example.com\n' >"$tmp/bin/hostname"
printf '#!/bin/sh\necho "systemctl $*" >>"%s/log"\n' "$tmp" >"$tmp/bin/systemctl"
chmod 0755 "$tmp/bin/hostname" "$tmp/bin/systemctl"

run() { # nginx -t exit code
  : >"$tmp/log"
  printf '#!/bin/sh\necho "nginx $*" >>"%s/log"\nexit %s\n' "$tmp" "$1" >"$tmp/bin/nginx"
  chmod 0755 "$tmp/bin/nginx"
  env -u JABALI_PANEL_CERT_KIND -u JABALI_MAIL_DOMAIN_ID PATH="$tmp/bin:$PATH" \
    RENEWED_LINEAGE="$tmp/live/tenant.example" bash "$hook" 2>/dev/null
}

if ! run 0; then
  echo "FAIL: the hook failed on a tenant lineage"
  fail=1
fi
want=$'nginx -t\nsystemctl reload nginx'
if [[ "$(cat "$tmp/log")" != "$want" ]]; then
  echo "FAIL: tenant renewal ran:"; sed 's/^/  /' "$tmp/log"; echo "want:"; sed 's/^/  /' <<<"$want"
  fail=1
fi

# A broken config: no reload (it would fail anyway), still exit 0 so certbot
# doesn't report the renewal as failed.
if ! run 1; then
  echo "FAIL: nginx -t failing made the hook fail"
  fail=1
fi
if grep -q 'systemctl' "$tmp/log"; then
  echo "FAIL: reloaded nginx although nginx -t failed"
  fail=1
fi

if [[ "$fail" == 0 ]]; then
  echo "OK: a tenant lineage renewal reloads nginx (only after nginx -t passes)"
else
  exit 1
fi
