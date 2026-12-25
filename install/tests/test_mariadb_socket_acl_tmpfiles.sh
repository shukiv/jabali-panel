#!/usr/bin/env bash
# install/tests/test_mariadb_socket_acl_tmpfiles.sh
#
# ensure_mariadb_socket_acl_for_jabali writes a tmpfiles.d line that re-applies
# the socket ACL at boot. The file must hold real newlines (a literal backslash-n
# makes systemd-tmpfiles log "Failed to parse ACL" and skip the line).
# Behavioural: extracts the function from install.sh, points its tmpfiles path at
# a temp dir and runs it with fake setfacl/systemd-tmpfiles on PATH.
#
# Run from repo root:
#     bash install/tests/test_mariadb_socket_acl_tmpfiles.sh
set -euo pipefail

cd "$(dirname "$0")/../.."
fail=0
ok() { echo "PASS: $1"; }
bad() { echo "FAIL: $1"; fail=1; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
real_tmpfiles=$(command -v systemd-tmpfiles || true)

fn=ensure_mariadb_socket_acl_for_jabali
src=$(awk -v f="$fn" '$0 ~ "^"f"\\(\\) \\{$" {p=1} p {print} p && /^\}$/ {exit}' install.sh)
[[ -n "$src" ]] || { echo "FAIL: $fn() not found in install.sh"; exit 1; }
file="$tmp/jabali-mariadb-socket-acl.conf"
src=${src//\/etc\/tmpfiles.d\/jabali-mariadb-socket-acl.conf/$file}
[[ "$src" == *"$file"* ]] || { echo "FAIL: tmpfiles path not found in $fn"; exit 1; }
eval "$src"

mkdir -p "$tmp/bin"
for c in setfacl systemd-tmpfiles; do printf '#!/bin/sh\nexit 0\n' >"$tmp/bin/$c"; chmod +x "$tmp/bin/$c"; done
export PATH="$tmp/bin:$PATH"
_warn() { :; }
SERVICE_USER=jabali

$fn
if [[ -f "$file" ]]; then ok "tmpfiles file written"; else bad "tmpfiles file missing"; fi

if grep -qF '\n' "$file"; then bad "file contains a literal backslash-n"; else ok "no literal backslash-n"; fi
if [[ "$(wc -l <"$file")" == 2 && -z "$(tail -c1 "$file")" ]]; then ok "two lines, ends with newline"; else bad "expected 2 newline-terminated lines"; fi
if [[ "$(sed -n 2p "$file")" == 'A+ /run/mysqld         - - - - u:jabali:rx' ]]; then ok "ACL line exact"; else bad "ACL line differs: $(sed -n 2p "$file")"; fi

touch -d '2000-01-01' "$file"
before=$(stat -c %Y "$file")
$fn
if [[ "$(stat -c %Y "$file")" == "$before" ]]; then ok "second run does not rewrite"; else bad "second run rewrote the file"; fi

if [[ -n "$real_tmpfiles" ]] && "$real_tmpfiles" --help 2>&1 | grep -q -- '--dry-run'; then
  out=$("$real_tmpfiles" --dry-run --create "$file" 2>&1 || true)
  if grep -q 'Failed to parse' <<<"$out"; then bad "systemd-tmpfiles: $out"; else ok "systemd-tmpfiles --dry-run parses the file"; fi
else
  echo "SKIP: systemd-tmpfiles --dry-run not available"
fi

exit "$fail"
