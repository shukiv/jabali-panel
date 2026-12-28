#!/usr/bin/env bash
# install/tests/test_nginx_acme_no_bouncer.sh — locations that only serve
# Let's Encrypt challenge files skip the CrowdSec nginx bouncer (GH #2982).
#
# 1. Static: install/nginx/jabali-acme-no-bouncer.conf is a location-level
#    access_by_lua_block that returns without calling the bouncer.
# 2. Functional: ensure_nginx_acme_no_bouncer, with nginx/systemctl stubbed,
#    against temp files: written only where the bouncer's nginx conf is,
#    removed where that is gone, idempotent, put back when nginx -t fails,
#    skipped when the source is missing; a default vhost rendered before the
#    include existed gains it once, and keeps its old text when nginx -t fails.
# 3. Static: the same call sites as ensure_nginx_host_match, and the default
#    vhost template carries the include.
#
# Run from repo root:
#     bash install/tests/test_nginx_acme_no_bouncer.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

fail=0
conf=install/nginx/jabali-acme-no-bouncer.conf
inc='include /etc/nginx/snippets/jabali-acme-no-bouncer*.conf;'

# --- 1. The snippet. ---
if [[ ! -f "$conf" ]]; then
  echo "FAIL: $conf missing"
  exit 1
fi
if ! grep -qE '^access_by_lua_block \{ return \}$' "$conf"; then
  echo "FAIL: $conf must hold a location-level access_by_lua_block that returns"
  fail=1
fi
code=$(grep -vE '^[[:space:]]*#' "$conf" || true)
if grep -qiE 'require|bouncer\.|crowdsec\.' <<<"$code"; then
  echo "FAIL: $conf must not call the bouncer"
  fail=1
fi

# --- 2. The converger. ---
fn_src=$(awk '/^ensure_nginx_acme_no_bouncer\(\) \{$/,/^\}$/' install.sh)
if [[ -z "$fn_src" ]]; then
  echo "FAIL: ensure_nginx_acme_no_bouncer not defined in install.sh"
  exit 1
fi

tmpdir=$(mktemp -d)
trap 'rm -rf "$tmpdir"' EXIT
dst="$tmpdir/snippets/jabali-acme-no-bouncer.conf"
bouncer="$tmpdir/crowdsec_nginx.conf"
defvhost="$tmpdir/jabali-default.conf"
calls="$tmpdir/calls"
export REPO_DIR="$tmpdir/repo"
mkdir -p "$REPO_DIR/install/nginx"
cp "$conf" "$REPO_DIR/install/nginx/jabali-acme-no-bouncer.conf"

_ok()   { :; }
_log()  { :; }
_warn() { :; }
install() { local a=("$@"); cp "${a[-2]}" "${a[-1]}"; }
nginx() { echo "nginx $*" >>"$calls"; return "${NGINX_T_RC:-0}"; }
systemctl() { echo "systemctl $*" >>"$calls"; return 0; }

fn_tmp="${fn_src//\/etc\/nginx\/snippets\/jabali-acme-no-bouncer.conf/$dst}"
fn_tmp="${fn_tmp//\/etc\/nginx\/conf.d\/crowdsec_nginx.conf/$bouncer}"
fn_tmp="${fn_tmp//\/etc\/nginx\/sites-available\/jabali-default.conf/$defvhost}"
run_converger() { : >"$calls"; ( eval "$fn_tmp"; ensure_nginx_acme_no_bouncer ); }
reloaded() { grep -q '^systemctl reload nginx' "$calls"; }
write_old_vhost() {
  cat >"$defvhost" <<'VH'
server {
    location ^~ /.well-known/acme-challenge/ {
        default_type "text/plain";
        root /var/www/jabali-panel-acme;
        try_files $uri =404;
    }
}
VH
}

# 2a. No bouncer → nothing written, nothing reloaded, vhost untouched.
rm -rf "$tmpdir/snippets"; rm -f "$bouncer"; write_old_vhost; NGINX_T_RC=0 run_converger
if [[ -e "$dst" ]]; then
  echo "FAIL: wrote the Lua snippet on a box without the bouncer"
  fail=1
fi
if reloaded; then
  echo "FAIL: reloaded nginx with nothing to do"
  fail=1
fi
if grep -qF "$inc" "$defvhost"; then
  echo "FAIL: edited the default vhost on a box without the bouncer"
  fail=1
fi

# 2b. Bouncer present → snippet written, old default vhost gains the include once, reload.
touch "$bouncer"; NGINX_T_RC=0 run_converger
if ! cmp -s "$conf" "$dst"; then
  echo "FAIL: did not install the snippet where the bouncer is"
  fail=1
fi
if [[ "$(grep -cF "$inc" "$defvhost")" != 1 ]]; then
  echo "FAIL: default vhost should hold the include exactly once"
  fail=1
fi
if ! reloaded; then
  echo "FAIL: installed but did not reload nginx"
  fail=1
fi

# 2c. Already current → untouched, no reload.
NGINX_T_RC=0 run_converger
if ! cmp -s "$conf" "$dst" || reloaded || [[ "$(grep -cF "$inc" "$defvhost")" != 1 ]]; then
  echo "FAIL: not idempotent"
  fail=1
fi

# 2d. nginx -t fails on first install → snippet removed, vhost back as it was, no reload.
rm -f "$dst"; write_old_vhost; NGINX_T_RC=1 run_converger
if [[ -e "$dst" ]]; then
  echo "FAIL: kept a snippet nginx -t refused"
  fail=1
fi
if grep -qF "$inc" "$defvhost"; then
  echo "FAIL: kept a default vhost edit nginx -t refused"
  fail=1
fi
if reloaded; then
  echo "FAIL: reloaded nginx after nginx -t failed"
  fail=1
fi

# 2e. nginx -t fails on an update → the previous snippet is put back.
echo "# previous version" >"$dst"; NGINX_T_RC=1 run_converger
if [[ "$(cat "$dst" 2>/dev/null)" != "# previous version" ]]; then
  echo "FAIL: did not put the previous snippet back"
  fail=1
fi

# 2f. Changed source → replaced, reloaded.
NGINX_T_RC=0 run_converger
if ! cmp -s "$conf" "$dst" || ! reloaded; then
  echo "FAIL: did not replace an outdated snippet and reload"
  fail=1
fi

# 2g. Bouncer gone → snippet removed (the vhosts' glob include tolerates that).
rm -f "$bouncer"; NGINX_T_RC=0 run_converger
if [[ -e "$dst" ]]; then
  echo "FAIL: kept the snippet after the bouncer's nginx conf was removed"
  fail=1
fi

# 2h. Source missing → nothing created.
touch "$bouncer"; rm -f "$dst"; rm -rf "$REPO_DIR/install/nginx"; NGINX_T_RC=0 run_converger
if [[ -e "$dst" ]]; then
  echo "FAIL: created the snippet with no source file"
  fail=1
fi

# --- 3. Call sites and the default vhost template. ---
bouncer_src=$(awk '/^install_crowdsec_nginx_bouncer\(\) \{$/,/^\}$/' install.sh)
if ! grep -qE '^[[:space:]]+ensure_nginx_acme_no_bouncer$' <<<"$bouncer_src"; then
  echo "FAIL: install_crowdsec_nginx_bouncer does not call ensure_nginx_acme_no_bouncer"
  fail=1
fi
upd_src=$(awk '/^provision_new_software\(\) \{$/,/^\}$/' install.sh)
if ! grep -qE '^[[:space:]]+ensure_nginx_acme_no_bouncer$' <<<"$upd_src"; then
  echo "FAIL: provision_new_software (jabali update) does not call ensure_nginx_acme_no_bouncer"
  fail=1
fi
hm=$(grep -cE '^[[:space:]]+ensure_nginx_host_match$' install.sh || true)
ab=$(grep -cE '^[[:space:]]+ensure_nginx_acme_no_bouncer$' install.sh || true)
if [[ "$hm" != "$ab" ]]; then
  echo "FAIL: ensure_nginx_acme_no_bouncer has $ab call sites, ensure_nginx_host_match $hm"
  fail=1
fi
if ! grep -qF "        $inc" install.sh; then
  echo "FAIL: the default vhost's challenge location does not include the snippet"
  fail=1
fi

if [[ "$fail" -ne 0 ]]; then exit 1; fi
echo "PASS: challenge-file locations skip the nginx bouncer"
