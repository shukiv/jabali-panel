#!/usr/bin/env bash
# install/tests/test_fpm_process_control_timeout.sh — every php-fpm master lets
# running requests finish for up to 10 s on a reload (GH #2680).
#
# The masters ran with process_control_timeout at its default 0, so a request in
# flight during `systemctl reload jabali-fpm@<slug>` was left hanging. The agent
# now writes the line into every master it writes; this checks the update path:
#
# 1. ensure_fpm_process_control_timeout adds the line right after [global] to a
#    master conf that lacks it, once (a second run changes nothing).
# 2. A value an operator already set is left alone.
# 3. provision_new_software (the `jabali update` path) calls it.
# 4. The phpMyAdmin master that install.sh writes carries the line too, and
#    no pid line (its socket directory is root-owned).
#
# Run from repo root:
#     bash install/tests/test_fpm_process_control_timeout.sh
set -uo pipefail

cd "$(dirname "$0")/../.."

fail=0
fn() { awk -v n="$1" '$0 == n "() {" {p=1} p {print} p && /^}$/ {exit}' install.sh; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

fn ensure_fpm_process_control_timeout > "$tmp/fn.raw"
if [[ ! -s "$tmp/fn.raw" ]]; then
  echo "FAIL: ensure_fpm_process_control_timeout not defined in install.sh"
  exit 1
fi
sed "s#/etc/jabali-panel/fpm#$tmp/fpm#g" "$tmp/fn.raw" > "$tmp/fn.sh"
mkdir -p "$tmp/fpm"

cat > "$tmp/fpm/alice.conf" <<'EOF'
[global]
pid = /run/php/jabali-alice/fpm.pid
error_log = /var/log/php-fpm-alice.log
daemonize = no

include=/etc/php/8.4/fpm/pool.d/jabali-alice.conf
EOF
cat > "$tmp/fpm/bob.conf" <<'EOF'
[global]
pid = /run/php/jabali-bob/fpm.pid
process_control_timeout = 30s
daemonize = no
EOF
cp "$tmp/fpm/bob.conf" "$tmp/bob.orig"

run() {
  bash -c "set -Eeuo pipefail; _log() { :; }; _warn() { echo \"[warn] \$*\"; }; source '$tmp/fn.sh'; ensure_fpm_process_control_timeout"
}

run || { echo "FAIL: first run exited non-zero"; fail=1; }
run || { echo "FAIL: second run exited non-zero"; fail=1; }

# 1. Added right after [global], exactly once.
if [[ "$(sed -n 2p "$tmp/fpm/alice.conf")" != "process_control_timeout = 10s" ]]; then
  echo "FAIL 1: line 2 of a master conf is not the timeout:"; cat "$tmp/fpm/alice.conf"; fail=1
fi
if [[ "$(grep -c '^process_control_timeout' "$tmp/fpm/alice.conf")" -ne 1 ]]; then
  echo "FAIL 1: the timeout is not there exactly once after two runs"; fail=1
fi

# 2. An operator's value stays.
if ! cmp -s "$tmp/fpm/bob.conf" "$tmp/bob.orig"; then
  echo "FAIL 2: a master conf that already had process_control_timeout was changed"; fail=1
fi

# 3. The update path calls it. (Files, not `fn | grep -q`: under pipefail an
# early grep exit makes the writer's SIGPIPE fail the pipeline.)
fn provision_new_software > "$tmp/pns.sh"
if ! grep -q 'ensure_fpm_process_control_timeout$' "$tmp/pns.sh"; then
  echo "FAIL 3: provision_new_software does not call ensure_fpm_process_control_timeout"; fail=1
fi

# 4. The phpMyAdmin master install.sh writes has it.
fn install_phpmyadmin_fpm_pool | awk '/fpm\/pma.conf <<FPMEOF/ {p=1} p && /^FPMEOF$/ {exit} p' > "$tmp/pma.conf"
if ! grep -q '^process_control_timeout = 10s$' "$tmp/pma.conf"; then
  echo "FAIL 4: the phpMyAdmin master conf (pma.conf) lacks process_control_timeout = 10s"; fail=1
fi
if grep -q '^pid' "$tmp/pma.conf"; then
  echo "FAIL 4: the phpMyAdmin master conf (pma.conf) still has a pid line"; fail=1
fi

if [[ $fail -eq 0 ]]; then
  echo "PASS: php-fpm masters wait up to 10 s for running requests on a reload"
fi
exit $fail
