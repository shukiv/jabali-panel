#!/usr/bin/env bash
# install/tests/test_fpm_post_start_site_sockets.sh — fpm-post-start grants the
# www-data ACL on every per-site pool socket (GH #2680), not only fpm.sock.
#
# The script hard-codes /run/php; the test runs a copy pointed at a temp run
# dir, with setfacl stubbed to log its arguments. Creates real unix sockets
# with python3, so it skips when python3 is absent.
#
# Asserts:
#   1. fpm.sock and each s-<ULID>.sock get setfacl.
#   2. A regular file named s-<ULID>.sock gets no setfacl.
#
# Run from repo root:
#     bash install/tests/test_fpm_post_start_site_sockets.sh
#
# Exit 0 = pass.
set -euo pipefail

cd "$(dirname "$0")/../.."

if ! command -v python3 >/dev/null 2>&1; then
  echo "SKIP: python3 needed to create unix sockets"
  exit 0
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/fpm-post-start-test.XXXXXX")
trap 'rm -rf "$work"' EXIT

run_dir="$work/run/php/jabali-alice"
mkdir -p "$run_dir" "$work/bin"
python3 -c '
import socket, sys
for p in sys.argv[1:]:
    socket.socket(socket.AF_UNIX).bind(p)
' "$run_dir/fpm.sock" "$run_dir/s-01arz3ndektsv4rrffq69g5fav.sock"
echo "not a socket" > "$run_dir/s-01bx5zzkbkactav9wevgemmvry.sock"

sed "s#/run/php/jabali-#$work/run/php/jabali-#" install/systemd/fpm-post-start > "$work/fpm-post-start"
chmod +x "$work/fpm-post-start"

cat > "$work/bin/setfacl" <<STUB
#!/usr/bin/env bash
printf '%s\n' "\$*" >> "$work/acl.log"
STUB
chmod +x "$work/bin/setfacl"

PATH="$work/bin:$PATH" "$work/fpm-post-start" alice

fail=0
for want in "$run_dir/fpm.sock" "$run_dir/s-01arz3ndektsv4rrffq69g5fav.sock"; do
  if ! grep -qF -- "-m u:www-data:rw $want" "$work/acl.log" 2>/dev/null; then
    echo "FAIL: no www-data ACL on $want"
    fail=1
  fi
done
if grep -qF "s-01bx5zzkbkactav9wevgemmvry.sock" "$work/acl.log" 2>/dev/null; then
  echo "FAIL: a regular file was given an ACL as if it were a socket"
  fail=1
fi

if [[ $fail -eq 0 ]]; then
  echo "PASS: fpm-post-start grants the ACL on fpm.sock and every site socket"
fi
exit $fail
