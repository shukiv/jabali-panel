#!/usr/bin/env bash
# install/tests/test_crowdsec_self_whitelist_module_run.sh — the CrowdSec
# self-whitelist (JAB-250) that install_crowdsec_appsec writes names the
# server_settings public IP on a `--install-module security` run too.
#
# A module run (Server Settings → Modules, Retry) gets no identity env from the
# prompts, so the whitelist held only the first address on the main interface:
# a NAT'd box lost its public IP, and a box mid IP move (old and new address
# bound, public_ipv4 already the new one) lost the new address, so the host's
# own self-calls could trip a scenario and ban it. This runs install.sh's own
# block with stubs:
#   1. module run: no env, DB public_ipv4 .148, interface .125 -> both listed;
#   2. prompt run: env .148, no DB row -> both listed;
#   3. the DB read leaves the caller's env unset (nothing else in the run sees it);
#   4. IP pool default promoted (.148), public_ipv4 still .125 -> .148 listed;
#   5. a DB value that is not an address never reaches the YAML.
#
# Run from repo root:  bash install/tests/test_crowdsec_self_whitelist_module_run.sh
# INSTALL_SH=<path> tests another copy of install.sh. Exit 0 = pass.
set -euo pipefail
cd "$(dirname "$0")/../.."
INSTALL_SH="${INSTALL_SH:-install.sh}"

fail=0
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

fn="$(awk '$0 == "install_crowdsec_appsec() {" {p=1} p {print} p && /^}$/ {exit}' "$INSTALL_SH")"
block="$(awk '/^  local wl_parser_dir=/{p=1} p{print} p&&/^  fi$/{exit}' <<<"$fn")"
if [[ -z "$block" ]] || ! grep -q 'jabali-self-whitelist.yaml' <<<"$block"; then
  echo "FAIL: install_crowdsec_appsec lacks the self-whitelist block"
  exit 1
fi
block="${block//\/etc\/crowdsec\/parsers\/s02-enrich/$tmp/wl}"

# $1 = env JABALI_SRV_IPV4 ('' = unset), $2 = server_settings public_ipv4 ('' = no row),
# $3 = managed_ips default addresses, one per line ('' = none).
# Prints the whitelist file, then "leaked=<JABALI_SRV_IPV4 after the block>".
run() {
  rm -rf "$tmp/wl"
  ENV_IP4="$1" DB_IP4="$2" DB_DEFAULT="${3:-}" bash -c '
_log() { :; }; _warn() { echo "WARN: $*" >&2; }
mariadb() { [[ -n "$DB_DEFAULT" ]] && printf "%s\n" "$DB_DEFAULT"; return 0; }
_detect_public_ipv4() { echo 182.54.236.125; }
_detect_public_ipv6() { :; }
reconstruct_server_env_from_db() { [[ -n "$DB_IP4" ]] && : "${JABALI_SRV_IPV4:=$DB_IP4}"; export JABALI_SRV_IPV4; return 0; }
install() { if [[ "$1" == -d ]]; then mkdir -p "${@: -1}"; else cp "${@: -2:1}" "${@: -1}"; fi; }
[[ -n "$ENV_IP4" ]] && export JABALI_SRV_IPV4="$ENV_IP4"
f() {
'"$block"'
}
f
cat "'"$tmp"'/wl/jabali-self-whitelist.yaml"
echo "leaked=${JABALI_SRV_IPV4:-}"'
}

check() { # name, output, expected ip...
  local name="$1" out="$2"; shift 2
  local ip
  for ip in "$@"; do
    if ! grep -qxF "    - \"$ip\"" <<<"$out"; then
      echo "FAIL: $name: whitelist lacks $ip:"
      printf '%s\n' "$out" | sed 's/^/  /'
      fail=1
    fi
  done
}

out="$(run '' 182.54.236.148)"
check "module run" "$out" 182.54.236.148 182.54.236.125
if ! grep -qx 'leaked=' <<<"$out"; then
  echo "FAIL: module run: the server_settings read changed the caller's env ($(grep '^leaked=' <<<"$out"))"
  fail=1
fi

out="$(run 182.54.236.148 '')"
check "prompt run" "$out" 182.54.236.148 182.54.236.125

out="$(run '' 182.54.236.125 182.54.236.148)"
check "pool default promoted, public_ipv4 unchanged" "$out" 182.54.236.148 182.54.236.125

out="$(run '' 182.54.236.148 $'2001:db8::1\n1.2.3.4"\nevil')"
check "garbage DB value" "$out" 182.54.236.148 2001:db8::1
if grep -qE 'evil|1\.2\.3\.4"' <<<"$out"; then
  echo "FAIL: garbage DB value: a non-address reached the whitelist:"
  printf '%s\n' "$out" | sed 's/^/  /'
  fail=1
fi

if (( fail )); then echo "RESULT: FAIL"; exit 1; fi
echo "RESULT: PASS"
