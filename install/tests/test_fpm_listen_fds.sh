#!/usr/bin/env bash
# install/tests/test_fpm_listen_fds.sh — fpm-listen-fds turns the sockets
# systemd passed (LISTEN_PID, LISTEN_FDS, LISTEN_FDNAMES) into php-fpm's
# FPM_SOCKETS and runs the command in the same process.
#
# Runs the script for real: `bash -c 'export LISTEN_PID=$$; exec helper env'`
# gives it the pid systemd would set, and env prints what php-fpm would get.
#
# Asserts:
#   1. Two sockets: FPM_SOCKETS is exactly
#      /run/php/jabali-<pool>/<name>=<3+i>,... in the order passed, and no
#      LISTEN_* variable is left.
#   2. Refused (exit non-zero, the command does not run): a LISTEN_PID that is
#      not the process's own, no LISTEN_FDS, a LISTEN_FDS count that differs
#      from the number of LISTEN_FDNAMES entries, a name that is neither
#      fpm.sock nor s-<site id>.sock, a name passed twice, no fpm.sock, an
#      invalid pool name, no command.
#
# Run from repo root:
#     bash install/tests/test_fpm_listen_fds.sh
#
# Exit 0 = pass.
set -uo pipefail

cd "$(dirname "$0")/../.."

helper="$PWD/install/systemd/fpm-listen-fds"
site_a=s-01arz3ndektsv4rrffq69g5fav.sock
site_b=s-01bx5zzkbkactav9wevgemmvry.sock

fail=0
failed() { echo "FAIL: $*"; fail=1; }

# run <pool> <LISTEN_FDS> <LISTEN_FDNAMES> [pid override] — prints env output.
run() {
  local pool=$1 fds=$2 names=$3 pid=${4:-}
  env -u LISTEN_PID -u LISTEN_FDS -u LISTEN_FDNAMES -u FPM_SOCKETS \
    LISTEN_FDS="$fds" LISTEN_FDNAMES="$names" PIDOVERRIDE="$pid" HELPER="$helper" POOL="$pool" \
    bash -c 'if [[ -n $PIDOVERRIDE ]]; then export LISTEN_PID=$PIDOVERRIDE; else export LISTEN_PID=$$; fi; exec "$HELPER" "$POOL" env' 2>/dev/null
}

# 1. The mapping.
out=$(run alice 3 "fpm.sock:$site_a:$site_b") || failed "two site sockets and fpm.sock were refused"
want="FPM_SOCKETS=/run/php/jabali-alice/fpm.sock=3,/run/php/jabali-alice/$site_a=4,/run/php/jabali-alice/$site_b=5"
grep -qxF -- "$want" <<<"$out" || failed "FPM_SOCKETS: want $want, got: $(grep '^FPM_SOCKETS=' <<<"$out")"
if grep -q '^LISTEN_' <<<"$out"; then
  failed "LISTEN_* left for php-fpm: $(grep '^LISTEN_' <<<"$out" | tr '\n' ' ')"
fi
out=$(run alice-php8.2 2 "$site_a:fpm.sock") || failed "a versioned pool's sockets were refused"
want="FPM_SOCKETS=/run/php/jabali-alice-php8.2/$site_a=3,/run/php/jabali-alice-php8.2/fpm.sock=4"
grep -qxF -- "$want" <<<"$out" || failed "order: want $want, got: $(grep '^FPM_SOCKETS=' <<<"$out")"

# 2. Refusals.
refused() {
  local why=$1
  shift
  if out=$(run "$@"); then
    failed "accepted: $why"
  elif grep -q '^FPM_SOCKETS=' <<<"$out"; then
    failed "ran the command after refusing: $why"
  fi
}
refused "another process's LISTEN_PID" alice 1 fpm.sock 1
refused "no LISTEN_FDS" alice "" fpm.sock
refused "LISTEN_FDS 0" alice 0 ""
refused "LISTEN_FDS 2 with one name" alice 2 fpm.sock
refused "LISTEN_FDS 1 with two names" alice 1 "fpm.sock:$site_a"
refused "an empty name" alice 2 "fpm.sock:"
refused "a name outside the pool's set" alice 2 "fpm.sock:other.sock"
refused "a path as a name" alice 2 "fpm.sock:../jabali-bob/fpm.sock"
refused "an upper-case site id" alice 2 "fpm.sock:s-01ARZ3NDEKTSV4RRFFQ69G5FAV.sock"
refused "a name passed twice" alice 3 "fpm.sock:$site_a:$site_a"
refused "fpm.sock passed twice" alice 2 "fpm.sock:fpm.sock"
refused "no fpm.sock" alice 1 "$site_a"
refused "a pool name with a slash" "alice/x" 1 fpm.sock
refused "a pool name with .." "alice..x" 1 fpm.sock
refused "an empty pool name" "" 1 fpm.sock
if LISTEN_FDS=1 LISTEN_FDNAMES=fpm.sock bash -c 'export LISTEN_PID=$$; exec "$0" alice' "$helper" 2>/dev/null; then
  failed "accepted: no command"
fi

if [[ $fail -eq 0 ]]; then
  echo "PASS: fpm-listen-fds hands exactly the passed pool sockets to php-fpm"
fi
exit $fail
