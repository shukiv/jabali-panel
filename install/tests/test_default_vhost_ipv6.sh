#!/usr/bin/env bash
# install/tests/test_default_vhost_ipv6.sh — the default nginx vhost binds
# the server's IPv6 as a specific default_server (GH #2859).
#
# Tenant vhosts bind a specific IPv6 (`listen [addr]:443 ssl`) when the
# server has one. nginx never consults the wildcard `listen [::]:443
# default_server` for an address+port that has a specific listener, so
# without a matching line in jabali-default.conf the panel hostname (and any
# unknown name) over IPv6 lands on the first tenant vhost. GH#135 fixed this
# for IPv4 only.
#
# Three pieces, each run here against stubs and temp paths:
#   _default_vhost_ipv6          picks and validates the address;
#   install_nginx_default_vhost  renders the three listen lines;
#   converge_default_vhost_ipv6  adds them on `jabali update`.
#
# Run from repo root:
#     bash install/tests/test_default_vhost_ipv6.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

fail=0
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# extract FN — the body of FN from install.sh. A heredoc inside the body may
# hold a `}` at column 0 (nginx config), so the closing brace only counts
# outside one.
extract() {
  awk -v fn="$1" '
    $0 ~ "^" fn "\\(\\) \\{$" {p = 1}
    !p {next}
    {print}
    hd != "" { if ($0 == hd) hd = ""; next }
    match($0, /<<-? *[\047"]?[A-Za-z_]+[\047"]?/) {
      hd = substr($0, RSTART, RLENGTH); gsub(/^<<-? *|[\047"]/, "", hd); next
    }
    /^\}$/ {exit}
  ' install.sh
}

# Load the three functions with their /etc and /var/www paths under $tmp.
for fn in _default_vhost_ipv6 install_nginx_default_vhost converge_default_vhost_ipv6; do
  src=$(extract "$fn")
  if [[ -z "$src" ]]; then
    echo "FAIL: ${fn}() not found in install.sh"
    exit 1
  fi
  src=${src//\/etc\//$tmp/etc/}
  eval "${src//\/var\/www\//$tmp/var/www/}"
done

vhost="$tmp/etc/nginx/sites-available/jabali-default.conf"
mkdir -p "$tmp/etc/nginx/sites-available" "$tmp/etc/nginx/sites-enabled" "$tmp/etc/jabali/tls" "$tmp/var/www"
: >"$tmp/etc/jabali/tls/panel.crt"
: >"$tmp/etc/jabali/tls/panel.key"

# --- stubs. They record to files: the helper runs inside $(...). ---
# ip: one `ip -6 -o addr show scope global` line per address in $IP_ADDRS.
# With `to <addr>/128` only the address that equals <addr>, as the real ip
# does: it compares the address, not its spelling, and prints the compressed
# lower-case form. The stub knows the spellings this test uses.
ip() {
  local a want="" prev=""
  for a in "$@"; do
    [[ "$prev" == to ]] && want="${a%/128}"
    prev="$a"
  done
  want="${want,,}"
  case "$want" in
    2001:db8:0:0::20 | 2001:0db8:0000:0000:0000:0000:0000:0020) want=2001:db8::20 ;;
  esac
  for a in ${IP_ADDRS:-}; do
    [[ -n "$want" && "$a" != "$want" ]] && continue
    printf '2: eth0    inet6 %s/64 scope global \\       valid_lft forever preferred_lft forever\n' "$a"
  done
}
mariadb() {
  case "$*" in
    *managed_ips*) [[ "$*" == *"is_default=1 AND family='ipv6'"* ]] && printf '%s' "${DB_POOL:-}" ;;
    *server_settings*) printf '%s' "${DB_SETTINGS:-}" ;;
  esac
  return 0
}
nginx() {
  [[ "${1:-}" == -t ]] || return 0
  echo t >>"$tmp/nginx_t"
  [[ "${NGINX_T_RC:-0}" -eq 0 ]] || { echo "nginx: configuration file test failed" >&2; return 1; }
  echo "nginx: configuration file test is successful"
}
systemctl() { echo "$*" >>"$tmp/systemctl"; }
chown() { :; }
_panel_mail_hostname() { printf 'mail.%s\n' "$1"; }
_nginx_http2_form() { _NGX_H2_PARAM="${H2_PARAM-}"; _NGX_H2_DIR="${H2_DIR-http2 on;}"; }
_log() { :; }
_ok() { echo "$*" >>"$tmp/ok"; }
_warn() { echo "$*" >>"$tmp/warn"; }
_die() { echo "FAIL: died: $*"; exit 1; }
REPO_DIR="$PWD"
export JABALI_SRV_HOSTNAME=panel.example.com JABALI_SRV_IPV4=192.0.2.10

reset() { rm -f "$tmp/nginx_t" "$tmp/systemctl" "$tmp/ok" "$tmp/warn"; }
count() { if [[ -f "$1" ]]; then wc -l <"$1" | tr -d ' '; else echo 0; fi; }
reloads() { if [[ -f "$tmp/systemctl" ]]; then grep -c '^reload nginx$' "$tmp/systemctl" || true; else echo 0; fi; }
check() { # check DESC GOT WANT
  if [[ "$2" != "$3" ]]; then
    echo "FAIL: $1: got '$2', want '$3'"
    fail=1
  fi
}

A=2001:db8::10
B=2001:db8::20

# ---------- helper ----------
# helper DESC WANT WANT_WARN(yes|no) — the environment is set by the caller.
helper() {
  reset
  check "helper: $1" "$(_default_vhost_ipv6)" "$2"
  if [[ "$3" == yes && "$(count "$tmp/warn")" -ne 1 ]]; then
    echo "FAIL: helper: $1: a refused value must be warned about once, got $(count "$tmp/warn") warnings"
    fail=1
  fi
  if [[ "$3" == no && -f "$tmp/warn" ]]; then
    echo "FAIL: helper: $1: unexpected warning: $(cat "$tmp/warn")"
    fail=1
  fi
}

JABALI_SRV_IPV6=$A IP_ADDRS="$A" DB_POOL='' DB_SETTINGS=$B helper "env set, no pool default (fresh install)" "$A" no
# Tenant vhosts bind the pool default, and on the update path the env can
# hold a stale public_ipv6: the pool row wins.
JABALI_SRV_IPV6=$A IP_ADDRS="$A $B" DB_POOL=$B helper "pool default beats the env" "$B" no
IP_ADDRS="$A $B" DB_POOL=$B DB_SETTINGS=$A helper "pool default beats public_ipv6" "$B" no
IP_ADDRS="$A $B" DB_POOL='' DB_SETTINGS=$A helper "public_ipv6 when the pool has no IPv6 default" "$A" no
IP_ADDRS="$A" DB_POOL='' DB_SETTINGS=NULL helper "no IPv6 anywhere" "" no
JABALI_SRV_IPV6=2001:DB8::10 IP_ADDRS="$A" helper "upper case matches the interface" "$A" no
# The pool stores an address as the admin typed it. The interface has the
# same address: it is used, in the form ip prints.
IP_ADDRS="$A $B" DB_POOL=2001:db8:0:0::20 helper "uncompressed pool address" "$B" no
IP_ADDRS="$A $B" DB_POOL=2001:0DB8:0000:0000:0000:0000:0000:0020 helper "fully written pool address" "$B" no
JABALI_SRV_IPV6=$B IP_ADDRS="$A" helper "not on an interface" "" yes
# A shorter address that a bound one starts with must not match.
JABALI_SRV_IPV6=2001:db8::1 IP_ADDRS="$A" helper "prefix of a bound address" "" yes
for bad in ::1 :: fe80::1 1.2.3.4 '[2001:db8::10]' '2001:db8::10%eth0' '2001:db8::10; return 301 https://evil'; do
  JABALI_SRV_IPV6=$bad IP_ADDRS="$A ::1 fe80::1 1.2.3.4 $bad" helper "refuses '$bad'" "" yes
done

# ---------- render ----------
# render OUT — writes the vhost with the caller's environment, copies it to OUT.
render() {
  reset
  rm -f "$vhost"
  install_nginx_default_vhost >/dev/null
  cp "$vhost" "$1"
}
# converge — runs the converger on $vhost with the caller's environment.
converge() {
  reset
  converge_default_vhost_ipv6 >/dev/null
}

for form in new old; do
  if [[ "$form" == new ]]; then
    export H2_PARAM="" H2_DIR="http2 on;"
  else
    export H2_PARAM=" http2" H2_DIR=""
  fi

  IP_ADDRS="" DB_POOL="" DB_SETTINGS="" render "$tmp/none.$form"
  IP_ADDRS="$A" DB_POOL=$A render "$tmp/bound.$form"
  # The same render with the helper forced empty: what the function wrote
  # before this change.
  real_helper=$(declare -f _default_vhost_ipv6)
  _default_vhost_ipv6() { :; }
  IP_ADDRS="$A" DB_POOL=$A render "$tmp/stubbed.$form"
  eval "$real_helper"

  if ! cmp -s "$tmp/none.$form" "$tmp/stubbed.$form"; then
    echo "FAIL: render ($form http2): without an IPv6 the vhost must not change"
    diff "$tmp/stubbed.$form" "$tmp/none.$form" | head -10 | sed 's/^/    /'
    fail=1
  fi

  want_lines=$(printf '%s\n' \
    "    listen [$A]:80 default_server;" \
    "    listen [$A]:443 ssl default_server${H2_PARAM};" \
    "    listen [$A]:443 ssl${H2_PARAM};")
  # Exactly the three lines are added, nothing else moves.
  delta=$(diff "$tmp/none.$form" "$tmp/bound.$form" || true)
  check "render ($form http2): the lines added for a bound IPv6" \
    "$(sed -n 's/^> //p' <<<"$delta")" "$want_lines"
  if grep -q '^<' <<<"$delta"; then
    echo "FAIL: render ($form http2): a bound IPv6 removed or changed existing lines"
    fail=1
  fi
  # Each one sits directly after its IPv4 counterpart.
  check "render ($form http2): each IPv6 line follows its IPv4 line" \
    "$(grep -A1 -E '^ *listen 192\.0\.2\.10:' "$tmp/bound.$form" | grep -F '[' || true)" "$want_lines"
  if grep -q 'listen \[\]' "$tmp/none.$form" "$tmp/bound.$form"; then
    echo "FAIL: render ($form http2): rendered an empty 'listen []'"
    fail=1
  fi

  # An uncompressed pool address renders in the compressed form, so the
  # converger and a fresh render agree byte for byte.
  IP_ADDRS="$B" DB_POOL=2001:db8:0:0::20 render "$tmp/typed.$form"
  if ! cmp -s "$tmp/typed.$form" <(sed "s/\[$A\]/[$B]/" "$tmp/bound.$form"); then
    echo "FAIL: render ($form http2): an uncompressed pool address must render as [$B]"
    grep -n 'listen \[2001' "$tmp/typed.$form" | sed 's/^/    /' || true
    fail=1
  fi

  # ---------- converger ----------
  # Adds the lines to a vhost rendered without them; the result is the
  # vhost a fresh install renders.
  cp "$tmp/none.$form" "$vhost"
  IP_ADDRS="$A" DB_POOL=$A converge
  if ! cmp -s "$vhost" "$tmp/bound.$form"; then
    echo "FAIL: converge ($form http2): the converged vhost differs from a fresh render"
    diff "$tmp/bound.$form" "$vhost" | head -10 | sed 's/^/    /'
    fail=1
  fi
  check "converge ($form http2): nginx -t runs" "$(count "$tmp/nginx_t")" 1
  check "converge ($form http2): reloads" "$(reloads)" 1
  check "converge ($form http2): reports once" "$(count "$tmp/ok")" 1

  # Second run: nothing to do, nothing tested, nothing reloaded.
  IP_ADDRS="$A" DB_POOL=$A converge
  cmp -s "$vhost" "$tmp/bound.$form" || { echo "FAIL: converge ($form http2): second run changed the vhost"; fail=1; }
  check "converge ($form http2): second run nginx -t" "$(count "$tmp/nginx_t")" 0
  check "converge ($form http2): second run reloads" "$(reloads)" 0

  # The pool default moved to another IPv6: the three lines follow.
  IP_ADDRS="$A $B" DB_POOL=$B converge
  if ! cmp -s "$vhost" <(sed "s/\[$A\]/[$B]/" "$tmp/bound.$form"); then
    echo "FAIL: converge ($form http2): a changed pool default must replace the old address"
    grep -n 'listen \[2001' "$vhost" | sed 's/^/    /'
    fail=1
  fi
  check "converge ($form http2): replace reloads" "$(reloads)" 1

  # nginx -t fails: the vhost comes back byte-for-byte, no reload.
  cp "$tmp/none.$form" "$vhost"
  IP_ADDRS="$A" DB_POOL=$A NGINX_T_RC=1 converge
  cmp -s "$vhost" "$tmp/none.$form" || { echo "FAIL: converge ($form http2): a failed nginx -t must restore the vhost"; fail=1; }
  check "converge ($form http2): failed nginx -t ran the test" "$(count "$tmp/nginx_t")" 1
  check "converge ($form http2): failed nginx -t reloads" "$(reloads)" 0
  check "converge ($form http2): failed nginx -t warns once" "$(count "$tmp/warn")" 1

  # An anchor is missing (here the landing block's IPv4 line): nothing written.
  grep -v -E "^ *listen 192\.0\.2\.10:443 ssl(;| http2;)" "$tmp/none.$form" >"$tmp/noanchor.$form"
  cp "$tmp/noanchor.$form" "$vhost"
  IP_ADDRS="$A" DB_POOL=$A converge
  cmp -s "$vhost" "$tmp/noanchor.$form" || { echo "FAIL: converge ($form http2): a missing anchor must leave the vhost alone"; fail=1; }
  check "converge ($form http2): missing anchor nginx -t" "$(count "$tmp/nginx_t")" 0
  check "converge ($form http2): missing anchor warns once" "$(count "$tmp/warn")" 1

  # No usable IPv6: nothing happens, and lines already there are left.
  cp "$tmp/bound.$form" "$vhost"
  IP_ADDRS="" DB_POOL="" DB_SETTINGS="" converge
  cmp -s "$vhost" "$tmp/bound.$form" || { echo "FAIL: converge ($form http2): no IPv6 must leave the vhost alone"; fail=1; }
  check "converge ($form http2): no IPv6 nginx -t" "$(count "$tmp/nginx_t")" 0
done

# The vhost is missing (an older server with another default vhost name).
rm -f "$vhost"
IP_ADDRS="$A" DB_POOL=$A converge
if [[ -e "$vhost" || -f "$tmp/nginx_t" || -f "$tmp/warn" || -f "$tmp/systemctl" ]]; then
  echo "FAIL: converge: a missing vhost must be a silent no-op"
  fail=1
fi

# The update path must call the converger.
# (Captured first: `grep -q` closing the pipe early would fail it under pipefail.)
provision_src=$(extract provision_new_software)
if ! grep -q '^  converge_default_vhost_ipv6$' <<<"$provision_src"; then
  echo "FAIL: provision_new_software does not call converge_default_vhost_ipv6"
  fail=1
fi

if [[ "$fail" -eq 0 ]]; then
  echo "OK: the default vhost binds the server's IPv6 as a specific default_server (render + update converger), and refuses an address nginx cannot bind"
else
  exit 1
fi
