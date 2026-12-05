#!/usr/bin/env bash
# install/tests/test_nginx_ssl_curves_seed_only.sh — install_nginx_ssl_hardening
# seeds /etc/nginx/conf.d/jabali-ssl-curves.conf only when it is absent. The
# panel's Server Settings -> Nginx -> post-quantum TLS owns that file once it
# exists (the agent rewrites it), so `jabali update` must leave it byte-for-byte.
# A fresh install writes the post-quantum line only on OpenSSL 3.5+ with nginx
# accepting the group, and the classical line everywhere else.
#
# Functional: runs the real function from install.sh against a temp conf.d,
# with fake openssl, nginx and systemctl driven by env vars.
#
# Run from repo root:  bash install/tests/test_nginx_ssl_curves_seed_only.sh
set -uo pipefail
cd "$(dirname "$0")/../.."

fail=0
fn() { awk -v n="$1" '$0 == n "() {" {p=1} p {print} p && /^}$/ {exit}' install.sh; }

body=$(fn install_nginx_ssl_hardening)
if [[ -z "$body" ]]; then
  echo "FAIL: install_nginx_ssl_hardening not defined in install.sh"
  exit 1
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

cat > "$work/stubs.sh" <<'STUBS'
_log() { :; }
_warn() { :; }
_ok() { :; }
_die() { echo "DIE: $*" >&2; exit 1; }
openssl() { echo "OpenSSL ${OSSL_VER:-3.0.13} 30 Jan 2024"; }
systemctl() { echo "systemctl $*" >> "$CALLS"; }
nginx() {
  [[ "$1" == "-t" ]] || return 0
  if [[ "${NGINX_REJECTS_PQ:-0}" == 1 ]] && grep -q X25519MLKEM768 "$CONFD/jabali-ssl-curves.conf" 2>/dev/null; then
    echo "nginx: [emerg] unknown group" >&2
    return 1
  fi
  return 0
}
STUBS

# run_case NAME OPENSSL_VER NGINX_REJECTS_PQ PRE_EXISTING_DST_PRINTF STRAY_FILE_BODY
# Leaves the temp conf.d at $work/NAME/conf.d for the assertions.
run_case() {
  local name=$1 ossl=$2 reject=$3 pre=$4 stray=$5
  local d="$work/$name"
  mkdir -p "$d/conf.d"
  export CONFD="$d/conf.d" CALLS="$d/calls"
  : > "$CALLS"
  if [[ -n "$pre" ]]; then
    printf '%b' "$pre" > "$CONFD/jabali-ssl-curves.conf"
  fi
  if [[ -n "$stray" ]]; then
    printf '%b' "$stray" > "$CONFD/zz-stray.conf"
  fi
  printf '%s\n' "$body" | sed 's|/etc/nginx/conf.d|$CONFD|g' > "$d/fn.sh"
  { cat "$work/stubs.sh"; cat "$d/fn.sh"; echo 'install_nginx_ssl_hardening'; } > "$d/run.sh"
  OSSL_VER=$ossl NGINX_REJECTS_PQ=$reject bash -c 'set -euo pipefail; source "$1"' _ "$d/run.sh" >/dev/null 2>"$d/stderr"
  echo $?
}

pq_line='ssl_ecdh_curve X25519MLKEM768:X25519:prime256v1:secp384r1;'
classical_line='ssl_ecdh_curve X25519:prime256v1:secp384r1;'

expect_file_has() { # name, line, description
  local f="$work/$1/conf.d/jabali-ssl-curves.conf"
  if ! grep -qxF "$2" "$f" 2>/dev/null; then
    echo "FAIL: $3 (want line '$2' in $f)"; cat "$f" 2>/dev/null; fail=1
  else
    echo "ok: $3"
  fi
}

# 1. Fresh install, OpenSSL 3.5, nginx accepts the group -> post-quantum.
rc=$(run_case fresh_pq 3.5.7 0 "" "")
[[ "$rc" == 0 ]] || { echo "FAIL: fresh_pq exited $rc: $(cat "$work/fresh_pq/stderr")"; fail=1; }
expect_file_has fresh_pq "$pq_line" "fresh install on OpenSSL 3.5 seeds the PQ line"

# 2. Fresh install, OpenSSL 3.0 (Debian 12 / Ubuntu 24.04) -> classical, no PQ tried.
rc=$(run_case fresh_ossl30 3.0.13 0 "" "")
[[ "$rc" == 0 ]] || { echo "FAIL: fresh_ossl30 exited $rc"; fail=1; }
expect_file_has fresh_ossl30 "$classical_line" "fresh install on OpenSSL 3.0 seeds the classical line"

# 3. Fresh install, OpenSSL 3.5 but nginx rejects the group -> classical.
rc=$(run_case fresh_reject 3.5.7 1 "" "")
[[ "$rc" == 0 ]] || { echo "FAIL: fresh_reject exited $rc: $(cat "$work/fresh_reject/stderr")"; fail=1; }
expect_file_has fresh_reject "$classical_line" "nginx rejecting PQ falls back to the classical line"

# 4. Existing file is the panel's choice: an update leaves it byte-for-byte,
#    even when a fresh install would have picked PQ.
pre_classical='# Managed by jabali (Server Settings → Nginx → post-quantum TLS).\nssl_ecdh_curve X25519:prime256v1:secp384r1;\n'
run_case existing_kept 3.5.7 0 "$pre_classical" "" >/dev/null
if cmp -s <(printf '%b' "$pre_classical") "$work/existing_kept/conf.d/jabali-ssl-curves.conf"; then
  echo "ok: an existing curve file is left untouched on update"
else
  echo "FAIL: existing curve file was rewritten on update"; fail=1
fi
if [[ -s "$work/existing_kept/calls" ]]; then
  echo "FAIL: nothing to purge, so nginx must not be reloaded: $(cat "$work/existing_kept/calls")"; fail=1
fi

# 5. Existing PQ file on an OpenSSL 3.0 host: still left alone (the agent owns it).
pre_pq="# Managed by jabali (Server Settings → Nginx → post-quantum TLS).\n${pq_line}\n"
run_case existing_pq_kept 3.0.13 0 "$pre_pq" "" >/dev/null
if cmp -s <(printf '%b' "$pre_pq") "$work/existing_pq_kept/conf.d/jabali-ssl-curves.conf"; then
  echo "ok: an existing PQ curve file is left untouched on update"
else
  echo "FAIL: existing PQ curve file was rewritten on update"; fail=1
fi

# 6. A stray ssl_ecdh_curve in another conf.d file is stripped (keeping its
#    other directives), the panel's file is kept, and nginx is reloaded.
rc=$(run_case stray_purged 3.5.7 0 "$pre_classical" 'ssl_ecdh_curve auto;\nclient_max_body_size 1m;\n')
[[ "$rc" == 0 ]] || { echo "FAIL: stray_purged exited $rc: $(cat "$work/stray_purged/stderr")"; fail=1; }
if [[ "$(cat "$work/stray_purged/conf.d/zz-stray.conf")" == "client_max_body_size 1m;" ]]; then
  echo "ok: stray ssl_ecdh_curve stripped, other directives kept"
else
  echo "FAIL: stray file not stripped correctly: $(cat "$work/stray_purged/conf.d/zz-stray.conf")"; fail=1
fi
if cmp -s <(printf '%b' "$pre_classical") "$work/stray_purged/conf.d/jabali-ssl-curves.conf"; then
  echo "ok: panel's curve file kept while purging a stray"
else
  echo "FAIL: panel's curve file changed while purging a stray"; fail=1
fi
if grep -q 'reload nginx' "$work/stray_purged/calls"; then
  echo "ok: nginx reloaded after purging a stray"
else
  echo "FAIL: purging a stray must reload nginx"; fail=1
fi

if [[ "$fail" -eq 0 ]]; then
  echo "PASS: nginx TLS curve policy is seeded only when absent"
fi
exit "$fail"
