#!/usr/bin/env bash
# Run from the repo root with bash install/tests/test_bulwark_stalwart_guard.sh
set -euo pipefail

cd "$(dirname "$0")/../.."
fail=0

fn() { awk -v name="$1" '$0 ~ "^"name"\\(\\) \\{$" {p=1} p {print} p && /^\}$/ {exit}' install.sh; }
pin=$(awk '/^BULWARK_MIN_STALWART_VERSION=/ {print; exit}' install.sh)
src=$(fn _bulwark_stalwart_ready)
body=$(fn install_bulwark)
if [[ -z "$pin" || -z "$src" || -z "$body" ]]; then
  echo "FAIL: missing Stalwart minimum, readiness helper or install_bulwark in install.sh"
  exit 1
fi
eval "$pin"
eval "$src"

_stalwart_installed_version() { echo "$fake_version"; }
_stalwart_store_major() { echo "$fake_store"; }

check_ready() {
  local fake_version="$1" fake_store="$2" expected="$3" actual=0
  _bulwark_stalwart_ready || actual=$?
  if [[ "$actual" == "$expected" ]]; then
    echo "PASS: version='$fake_version' store=$fake_store returned $actual"
  else
    echo "FAIL: version='$fake_version' store=$fake_store returned $actual, expected $expected"
    fail=1
  fi
}

# A parsed version takes precedence over the store. Malformed versions fail closed.
check_ready 0.16.27 1 1
check_ready 1.0.2   1 1
check_ready 1.0.3   0 0
check_ready 1.0.10  0 0
check_ready 1.3.2   0 0
check_ready 1.4.0   0 0
check_ready 2.0.0   0 0
check_ready ""        1 1
check_ready garbage   1 1
check_ready 1.0.3-rc1 1 1

check_ready absent  0     1
check_ready absent  empty 0
check_ready absent  1     0
check_ready unknown 1     0
check_ready unknown 0     1
check_ready unknown empty 0

guard=$(awk '/^[[:space:]]*if ! _bulwark_stalwart_ready;/ {print NR; exit}' <<<"$body")
download=$(awk '/\$url|downloading \$tarball|curl_ipv4_retry/ {print NR; exit}' <<<"$body")
comparison=$(awk '/\$version_file.*== "\$bulwark_version"/ {print NR; exit}' <<<"$body")
check_order() {
  local line="$1" label="$2"
  if [[ -n "$guard" && -n "$line" ]] && (( guard < line )); then
    echo "PASS: Stalwart guard precedes $label"
  else
    echo "FAIL: Stalwart guard must precede $label in install_bulwark"
    fail=1
  fi
}
check_order "$download" 'the first $url reference or tarball download'
check_order "$comparison" 'the VERSION comparison'

# The guard branch must end install_bulwark before the download: a missing return falls through to it.
guard_block=$(awk '/^[[:space:]]*if ! _bulwark_stalwart_ready;/ {p=1} p {print} p && /^  fi$/ {exit}' <<<"$body")
if grep -qE '^[[:space:]]+return 0$' <<<"$guard_block"; then
  echo "PASS: the Stalwart guard returns before the download"
else
  echo "FAIL: the Stalwart guard must return 0 before the download"
  fail=1
fi

exit "$fail"
