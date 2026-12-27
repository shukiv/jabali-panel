#!/usr/bin/env bash
# install/tests/test_fpm_post_start_site_sockets.sh — fpm-post-start grants the
# www-data ACL on every per-site pool socket (GH #2680), not only fpm.sock, and
# sets it as the pool's own user.
#
# The script hard-codes /run/php, /run/jabali-fpm and /etc/php; the test runs a
# copy pointed at a temp root, with setpriv stubbed to log its options and run
# the command, setfacl stubbed to log its arguments and the setpriv options it
# ran under, and id stubbed (uid 0 for root, 1001 for anyone else). Creates
# real unix sockets with python3, so it skips when python3 is absent.
#
# Asserts:
#   1. fpm.sock and each s-<ULID>.sock get setfacl, run through setpriv as the
#      user and group the pool config names.
#   2. A regular file named s-<ULID>.sock gets no setfacl.
#   3. A pool config naming root, or no published PHP version: no setfacl at
#      all, and the script still exits 0.
#   4. A pool whose sockets systemd holds (its sockets.conf drop-in exists):
#      no setfacl at all (the socket units make the sockets www-data's), exit 0.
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
pool_conf="$work/etc/php/8.4/fpm/pool.d/jabali-alice.conf"
mkdir -p "$run_dir" "$work/bin" "$work/run/jabali-fpm" "${pool_conf%/*}"
printf '8.4' > "$work/run/jabali-fpm/alice.phpver"
printf '[alice]\nuser = alice\ngroup = alicegrp\n' > "$pool_conf"
python3 -c '
import socket, sys
for p in sys.argv[1:]:
    socket.socket(socket.AF_UNIX).bind(p)
' "$run_dir/fpm.sock" "$run_dir/s-01arz3ndektsv4rrffq69g5fav.sock"
echo "not a socket" > "$run_dir/s-01bx5zzkbkactav9wevgemmvry.sock"

sed -e "s#/run/php/jabali-#$work/run/php/jabali-#g" \
    -e "s#/run/jabali-fpm/#$work/run/jabali-fpm/#g" \
    -e "s#/etc/php/#$work/etc/php/#g" \
    -e "s#/etc/systemd/system/#$work/etc/systemd/system/#g" \
    install/systemd/fpm-post-start > "$work/fpm-post-start"
chmod +x "$work/fpm-post-start"

cat > "$work/bin/setpriv" <<'STUB'
#!/usr/bin/env bash
opts=()
while (($#)); do
  if [[ $1 == -- ]]; then shift; break; fi
  opts+=("$1"); shift
done
SETPRIV_OPTS="${opts[*]}" exec "$@"
STUB
cat > "$work/bin/setfacl" <<STUB
#!/usr/bin/env bash
printf '%s | %s\n' "\${SETPRIV_OPTS:-no setpriv}" "\$*" >> "$work/acl.log"
STUB
cat > "$work/bin/id" <<'STUB'
#!/usr/bin/env bash
[[ $1 == -u ]] || exit 1
[[ $2 == root ]] && echo 0 || echo 1001
STUB
chmod +x "$work/bin/setpriv" "$work/bin/setfacl" "$work/bin/id"

fail=0
as_pool_user="--reuid=alice --regid=alicegrp --clear-groups"

PATH="$work/bin:$PATH" "$work/fpm-post-start" alice
for want in "$run_dir/fpm.sock" "$run_dir/s-01arz3ndektsv4rrffq69g5fav.sock"; do
  if ! grep -qxF -- "$as_pool_user | -m u:www-data:rw $want" "$work/acl.log" 2>/dev/null; then
    echo "FAIL: no www-data ACL set as the pool user on $want"
    fail=1
  fi
done
if grep -qF "s-01bx5zzkbkactav9wevgemmvry.sock" "$work/acl.log" 2>/dev/null; then
  echo "FAIL: a regular file was given an ACL as if it were a socket"
  fail=1
fi

# A pool config that names root: nothing is set.
printf '[alice]\nuser = root\ngroup = root\n' > "$pool_conf"
rm -f "$work/acl.log"
if ! PATH="$work/bin:$PATH" "$work/fpm-post-start" alice 2>/dev/null; then
  echo "FAIL: a pool config naming root failed the unit"
  fail=1
fi
if [[ -e "$work/acl.log" ]]; then
  echo "FAIL: an ACL was set for a pool config that names root"
  fail=1
fi

# No published PHP version: nothing is set.
printf '[alice]\nuser = alice\ngroup = alicegrp\n' > "$pool_conf"
rm -f "$work/run/jabali-fpm/alice.phpver"
if ! PATH="$work/bin:$PATH" "$work/fpm-post-start" alice 2>/dev/null; then
  echo "FAIL: a missing version file failed the unit"
  fail=1
fi
if [[ -e "$work/acl.log" ]]; then
  echo "FAIL: an ACL was set without a published PHP version"
  fail=1
fi

# A pool whose sockets systemd holds: nothing is set.
printf '8.4' > "$work/run/jabali-fpm/alice.phpver"
mkdir -p "$work/etc/systemd/system/jabali-fpm@alice.service.d"
printf '[Service]\nSockets=jabali-fpm@alice.socket\n' > "$work/etc/systemd/system/jabali-fpm@alice.service.d/sockets.conf"
rm -f "$work/acl.log"
if ! PATH="$work/bin:$PATH" "$work/fpm-post-start" alice 2>/dev/null; then
  echo "FAIL: a pool with sockets.conf failed the unit"
  fail=1
fi
if [[ -e "$work/acl.log" ]]; then
  echo "FAIL: an ACL was set on the sockets of a pool whose sockets systemd holds"
  fail=1
fi

if [[ $fail -eq 0 ]]; then
  echo "PASS: fpm-post-start grants the ACL on fpm.sock and every site socket, as the pool user"
fi
exit $fail
