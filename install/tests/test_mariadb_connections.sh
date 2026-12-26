#!/usr/bin/env bash
# install/tests/test_mariadb_connections.sh — per-account database
# connection limits need max_connections 600 on the server.
#
# Runs ensure_mariadb_max_connections from install.sh (extracted, not grepped)
# against a temporary drop-in directory and a stubbed `mariadb`, and asserts:
#   1. the drop-in 98-jabali-connections.cnf holds `max_connections = 600` and
#      is separate from 99-jabali-mariadb-tuning.cnf (whose change restarts
#      MariaDB on every server);
#   2. SET GLOBAL runs when the server is below 600, and never when it is at
#      or above 600 (the value is never lowered); at or above 600 with no file
#      of ours, and when the value cannot be read, nothing is written either
#      (a file would lower a higher value at the next start);
#   3. when zz-jabali-tuning.cnf sets max_connections, neither the file nor
#      SET GLOBAL happens (a comment about it does not count);
#   4. the function never restarts MariaDB and is wired on install and update.
#
# Run from repo root:  bash install/tests/test_mariadb_connections.sh
set -euo pipefail
cd "$(dirname "$0")/../.."

fail=0
bad() { echo "FAIL: $*"; fail=1; }

fn_src=$(awk '/^ensure_mariadb_max_connections\(\) \{$/,/^\}$/' install.sh)
[[ -n "$fn_src" ]] || { echo "FAIL: ensure_mariadb_max_connections not defined in install.sh"; exit 1; }
eval "$fn_src"

_log() { :; }
_ok() { :; }
_warn() { :; }
# install(1) wants root for -o/-g: copy the source to the destination instead.
install() { cp "${@: -2:1}" "${@: -1}"; }
CALLS=""
LIVE=151
mariadb() {
  if [[ "$*" == *"SELECT @@max_connections"* ]]; then
    [[ -z "${UNREADABLE:-}" ]] || return 1
    echo "$LIVE"; return 0
  fi
  CALLS+="$*;"
  return 0
}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export JABALI_MARIADB_CONF_DIR="$tmp"

# 1+2: default server (151) -> file written, SET GLOBAL once.
ensure_mariadb_max_connections
grep -qx 'max_connections = 600' "$tmp/98-jabali-connections.cnf" || bad "drop-in lacks max_connections = 600"
grep -qx '\[mysqld\]' "$tmp/98-jabali-connections.cnf" || bad "drop-in lacks [mysqld]"
[[ "$CALLS" == "-e SET GLOBAL max_connections = 600;" ]] || bad "expected one SET GLOBAL max_connections = 600, got: $CALLS"
[[ ! -e "$tmp/99-jabali-mariadb-tuning.cnf" ]] || bad "the restart-on-change tuning drop-in was touched"

# 2: at or above 600 the live value is never lowered, and our own file (present
# now) is kept as it is.
before=$(cat "$tmp/98-jabali-connections.cnf")
for live in 600 1000; do
  CALLS=""; LIVE=$live
  ensure_mariadb_max_connections
  [[ -z "$CALLS" ]] || bad "server at $live: SET GLOBAL ran ($CALLS)"
  [[ "$(cat "$tmp/98-jabali-connections.cnf")" == "$before" ]] || bad "server at $live: our drop-in changed"
done

# 2b: at or above 600 with NO file of ours, something else (a hand-set
# 50-server.cnf) already gives enough: write nothing, or the file would pull
# the server down to 600 at the next start.
rm -f "$tmp/98-jabali-connections.cnf"
CALLS=""; LIVE=1000
ensure_mariadb_max_connections
[[ -z "$CALLS" ]] || bad "live 1000, no file: SET GLOBAL ran ($CALLS)"
[[ ! -e "$tmp/98-jabali-connections.cnf" ]] || bad "live 1000, no file: the drop-in was written"

# 2c: the live value cannot be read (or is not a number): write nothing.
CALLS=""; UNREADABLE=1
ensure_mariadb_max_connections
[[ -z "$CALLS" && ! -e "$tmp/98-jabali-connections.cnf" ]] || bad "mariadb unreadable: something was written or run ($CALLS)"
UNREADABLE=""; CALLS=""; LIVE=abc
ensure_mariadb_max_connections
[[ -z "$CALLS" && ! -e "$tmp/98-jabali-connections.cnf" ]] || bad "non-numeric value: something was written or run ($CALLS)"
LIVE=151

# 3: the admin's tuning drop-in sets max_connections -> nothing at all.
rm -f "$tmp/98-jabali-connections.cnf"
for key in max_connections max-connections; do
  printf '[mysqld]\n%s = 200\n' "$key" >"$tmp/zz-jabali-tuning.cnf"
  CALLS=""; LIVE=151
  ensure_mariadb_max_connections
  [[ -z "$CALLS" ]] || bad "$key in zz-jabali-tuning.cnf: SET GLOBAL ran ($CALLS)"
  [[ ! -e "$tmp/98-jabali-connections.cnf" ]] || bad "$key in zz-jabali-tuning.cnf: the drop-in was written"
done
# A comment, or another setting, is not an override.
printf '[mysqld]\n# max_connections = 200\ntable_open_cache = 400\n' >"$tmp/zz-jabali-tuning.cnf"
CALLS=""; LIVE=151
ensure_mariadb_max_connections
[[ "$CALLS" == "-e SET GLOBAL max_connections = 600;" ]] || bad "a commented max_connections blocked the setting: $CALLS"

# 4: no restart anywhere in the function; wired after tune_mariadb_for_ram on
# install and on the update path.
if grep -q 'systemctl' <<<"$fn_src"; then bad "ensure_mariadb_max_connections must not restart MariaDB"; fi
n=$(grep -cE '^\s+(if declare -f )?ensure_mariadb_max_connections' install.sh || true)
[[ "$n" -ge 2 ]] || bad "ensure_mariadb_max_connections wired $n time(s); want install and update"
upd=$(grep -n 'declare -f ensure_mariadb_max_connections' install.sh | head -1 | cut -d: -f1)
tun=$(grep -n 'declare -f tune_mariadb_for_ram' install.sh | head -1 | cut -d: -f1)
[[ -n "$upd" && -n "$tun" && "$upd" -gt "$tun" ]] || bad "update path: ensure_mariadb_max_connections must follow tune_mariadb_for_ram"

[[ "$fail" -eq 0 ]] || { echo "FAIL: MariaDB max_connections install regressed"; exit 1; }
echo "PASS: max_connections = 600 drop-in, live set only below 600, admin override respected"
