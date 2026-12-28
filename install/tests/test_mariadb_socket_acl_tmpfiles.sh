#!/usr/bin/env bash
# install/tests/test_mariadb_socket_acl_tmpfiles.sh
#
# ensure_mariadb_socket_acl_for_jabali gives the service user rx on /run/mysqld
# and rw on mysqld.sock, and writes a tmpfiles.d line that re-applies the
# directory ACL at boot.
#   - The file must hold real newlines (a literal backslash-n makes
#     systemd-tmpfiles skip the line).
#   - The line must be "a+" (this directory only). The recursive "A+" also set
#     u:<user>:rx on the live socket, the named entry took away the user's write,
#     and Kratos and the panel could no longer connect to MariaDB.
#   - The socket must end with rw even when an earlier run left it rx: the
#     socket setfacl runs after the tmpfiles step, on every run.
# Behavioural, with the real setfacl and systemd-tmpfiles: extracts the function
# from install.sh, points /run/mysqld and the tmpfiles path at a temp dir, puts
# a real unix socket there and checks the ACLs after each run.
#
# Run from repo root:
#     bash install/tests/test_mariadb_socket_acl_tmpfiles.sh
set -euo pipefail

cd "$(dirname "$0")/../.."
fail=0
ok() { echo "PASS: $1"; }
bad() { echo "FAIL: $1"; fail=1; }

for c in setfacl getfacl systemd-tmpfiles python3; do
  command -v "$c" >/dev/null 2>&1 || { echo "FAIL: $c not installed; this test needs the real tool"; exit 1; }
done

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

fn=ensure_mariadb_socket_acl_for_jabali
src=$(awk -v f="$fn" '$0 ~ "^"f"\\(\\) \\{$" {p=1} p {print} p && /^\}$/ {exit}' install.sh)
[[ -n "$src" ]] || { echo "FAIL: $fn() not found in install.sh"; exit 1; }
file="$tmp/jabali-mariadb-socket-acl.conf"
dir="$tmp/run/mysqld"
src=${src//\/etc\/tmpfiles.d\/jabali-mariadb-socket-acl.conf/$file}
src=${src//\/run\/mysqld/$dir}
[[ "$src" == *"$file"* && "$src" == *"$dir/mysqld.sock"* ]] || { echo "FAIL: paths not found in $fn"; exit 1; }
eval "$src"

_warn() { :; }
SERVICE_USER=$(id -un)
mkdir -p "$dir"
sock="$dir/mysqld.sock"
python3 -c 'import socket, sys; socket.socket(socket.AF_UNIX).bind(sys.argv[1])' "$sock"
[[ -S "$sock" ]] || { echo "FAIL: could not create a unix socket"; exit 1; }
chmod 0777 "$sock"
acl_of() { getfacl -p "$1" 2>/dev/null | grep -E "^user:$SERVICE_USER:" || echo "none"; }

# 1. A first run (no tmpfiles file yet).
$fn
if [[ -f "$file" ]]; then ok "tmpfiles file written"; else bad "tmpfiles file missing"; fi
if grep -qF '\n' "$file"; then bad "file contains a literal backslash-n"; else ok "no literal backslash-n"; fi
if [[ "$(wc -l <"$file")" == 2 && -z "$(tail -c1 "$file")" ]]; then ok "two lines, ends with newline"; else bad "expected 2 newline-terminated lines"; fi
if [[ "$(sed -n 2p "$file")" == "a+ $dir         - - - - u:$SERVICE_USER:rx" ]]; then ok "ACL line exact (a+, this directory only)"; else bad "ACL line differs: $(sed -n 2p "$file")"; fi
if grep -qE '^A' "$file"; then bad "file has a recursive A line"; else ok "no recursive A line"; fi
out=$(systemd-tmpfiles --dry-run --create "$file" 2>&1 || true)
if grep -q 'Failed to parse' <<<"$out"; then bad "systemd-tmpfiles cannot parse the file: $out"; else ok "systemd-tmpfiles parses the file"; fi
if [[ "$(acl_of "$sock")" == "user:$SERVICE_USER:rw-" ]]; then ok "socket rw after the first run"; else bad "socket after the first run: $(acl_of "$sock")"; fi
if [[ "$(acl_of "$dir")" == "user:$SERVICE_USER:r-x" ]]; then ok "directory rx after the first run"; else bad "directory after the first run: $(acl_of "$dir")"; fi

# 2. The tmpfiles line applied on its own (as at boot or by a later
#    systemd-tmpfiles --create) leaves the socket alone.
systemd-tmpfiles --create "$file" >/dev/null 2>&1 || true
if [[ "$(acl_of "$sock")" == "user:$SERVICE_USER:rw-" ]]; then ok "socket still rw after systemd-tmpfiles --create"; else bad "systemd-tmpfiles --create changed the socket: $(acl_of "$sock")"; fi

# 3. A box an earlier release left with rx on the socket and the old file:
#    the next run rewrites the file and gives the socket its write back.
printf '# old\nA+ %s         - - - - u:%s:rx\n' "$dir" "$SERVICE_USER" >"$file"
setfacl -m u:"$SERVICE_USER":rx "$sock"
$fn
if [[ "$(sed -n 2p "$file")" == "a+ $dir         - - - - u:$SERVICE_USER:rx" ]]; then ok "old file rewritten"; else bad "old file not rewritten: $(sed -n 2p "$file")"; fi
if [[ "$(acl_of "$sock")" == "user:$SERVICE_USER:rw-" ]]; then ok "socket repaired to rw"; else bad "socket not repaired: $(acl_of "$sock")"; fi

# 4. An unchanged file is not rewritten, and the socket keeps rw.
touch -d '2000-01-01' "$file"
before=$(stat -c %Y "$file")
$fn
if [[ "$(stat -c %Y "$file")" == "$before" ]]; then ok "second run does not rewrite"; else bad "second run rewrote the file"; fi
if [[ "$(acl_of "$sock")" == "user:$SERVICE_USER:rw-" ]]; then ok "socket rw after the second run"; else bad "socket after the second run: $(acl_of "$sock")"; fi

exit "$fail"
