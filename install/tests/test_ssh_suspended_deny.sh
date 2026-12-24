#!/usr/bin/env bash
# install/tests/test_ssh_suspended_deny.sh — sshd refuses members of the
# jabali-ssh-deny group (suspended tenants, subaccount aliases without an SFTP
# block), keys included, and the SFTP drop-in also closes Unix-socket forwarding.
#
# Asserts:
#   1. install/ssh/jabali-ssh-deny.conf has `DenyGroups jabali-ssh-deny`, no
#      Match line anywhere, and install.sh installs it as 00-jabali-ssh-deny.conf.
#   2. ensure_ssh_deny_group creates the group first, installs when absent or
#      changed, is idempotent, and restores/removes on an `sshd -t` failure.
#   3. ensure_sftp_sshd_dropin restores (never deletes) the previous
#      jabali-sftp.conf on an `sshd -t` failure.
#   4. jabali-sftp.conf's Match block has AllowStreamLocalForwarding no.
#   5. provision_new_software (jabali update) and main() call the convergers
#      (the update path runs the OLD binary with the NEW install.sh functions).
#
# Run from repo root:  bash install/tests/test_ssh_suspended_deny.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

fail=0
conf=install/ssh/jabali-ssh-deny.conf
sftp=install/ssh/jabali-sftp.conf

# --- 1. The drop-in. ---
[[ -f "$conf" ]] || { echo "FAIL: $conf missing"; exit 1; }
if ! grep -qE '^DenyGroups jabali-ssh-deny$' "$conf"; then
  echo "FAIL: $conf must contain 'DenyGroups jabali-ssh-deny'"; fail=1
fi
if grep -qiE '^[[:space:]]*Match[[:space:]]' "$conf"; then
  echo "FAIL: $conf must have no Match line (the setting must be global)"; fail=1
fi
if ! grep -q '00-jabali-ssh-deny.conf' install.sh; then
  echo "FAIL: install.sh does not install the drop-in as 00-jabali-ssh-deny.conf"; fail=1
fi

# --- 4. SFTP drop-in. ---
match_body=$(awk '/^Match Group jabali-sftp$/{f=1;next} f' "$sftp")
if ! grep -qE '^[[:space:]]+AllowStreamLocalForwarding no$' <<<"$match_body"; then
  echo "FAIL: $sftp Match block lacks 'AllowStreamLocalForwarding no'"; fail=1
fi

# --- 2/3. Converger behaviour against temp files. ---
tmpdir=$(mktemp -d)
trap 'rm -rf "$tmpdir"' EXIT
helpers=$(awk '/^_sshd_reload_for_dropin\(\) \{$/,/^\}$/; /^_install_sshd_dropin\(\) \{$/,/^\}$/' install.sh)
deny_fn=$(awk '/^ensure_ssh_deny_group\(\) \{$/,/^\}$/' install.sh)
sftp_fn=$(awk '/^ensure_sftp_sshd_dropin\(\) \{$/,/^\}$/' install.sh)
[[ -n "$helpers" && -n "$deny_fn" && -n "$sftp_fn" ]] || { echo "FAIL: install.sh functions missing"; exit 1; }

export REPO_DIR="$tmpdir/repo"
mkdir -p "$REPO_DIR/install/ssh"
cp "$conf" "$REPO_DIR/install/ssh/jabali-ssh-deny.conf"
cp "$sftp" "$REPO_DIR/install/ssh/jabali-sftp.conf"
dst_deny="$tmpdir/deny.conf"; dst_sftp="$tmpdir/sftp.conf"
log="$tmpdir/calls.log"; : >"$log"

_ok() { :; }; _log() { :; }; _warn() { :; }
install() { local a=("$@"); cp "${a[-2]}" "${a[-1]}"; }
groupadd() { echo "groupadd $*" >>"$log"; }
systemctl() { echo "systemctl $*" >>"$log"; [[ "$1" == reload ]]; }
pgrep() { return 1; }; pkill() { return 1; }
sshd() { return "${SSHD_T_RC:-0}"; }

run() { # run <fn> <real-path> <temp-path>
  ( eval "${helpers//$2/$3}"; eval "${deny_fn//$2/$3}"; eval "${sftp_fn//$2/$3}"; "$1" )
}
run_deny() { run ensure_ssh_deny_group /etc/ssh/sshd_config.d/00-jabali-ssh-deny.conf "$dst_deny"; }
run_sftp() { run ensure_sftp_sshd_dropin /etc/ssh/sshd_config.d/jabali-sftp.conf "$dst_sftp"; }

# Group first, then install.
: >"$log"; SSHD_T_RC=0 run_deny
cmp -s "$conf" "$dst_deny" || { echo "FAIL: deny drop-in not installed when absent"; fail=1; }
[[ "$(head -1 "$log")" == "groupadd -r -f jabali-ssh-deny" ]] || { echo "FAIL: group not created first"; fail=1; }

# Current -> no reload.
: >"$log"; SSHD_T_RC=0 run_deny
if grep -q 'systemctl reload' "$log"; then echo "FAIL: reload although content unchanged"; fail=1; fi

# Changed + sshd -t fails -> previous content back.
echo "# stale" >"$dst_deny"; SSHD_T_RC=1 run_deny
[[ "$(cat "$dst_deny")" == "# stale" ]] || { echo "FAIL: previous deny drop-in not restored on sshd -t failure"; fail=1; }
# No previous + sshd -t fails -> new file removed.
rm -f "$dst_deny"; SSHD_T_RC=1 run_deny
[[ ! -e "$dst_deny" ]] || { echo "FAIL: rejected deny drop-in left behind"; fail=1; }

# SFTP: the file is managed (admin's PasswordAuthentication choice), so the
# converger edits it in place and never copies the static template over it.
cat >"$dst_sftp" <<'FIXTURE'
Match Group jabali-sftp
    ForceCommand internal-sftp
    AllowTcpForwarding no
    X11Forwarding no
    PasswordAuthentication yes
    KbdInteractiveAuthentication yes
FIXTURE
cp "$dst_sftp" "$tmpdir/sftp.orig"
# sshd -t fails -> previous content restored byte for byte.
: >"$log"; SSHD_T_RC=1 run_sftp
cmp -s "$tmpdir/sftp.orig" "$dst_sftp" || { echo "FAIL: jabali-sftp.conf not restored after sshd -t failure"; fail=1; }
# sshd -t passes -> line added, nothing else touched, reload attempted.
: >"$log"; SSHD_T_RC=0 run_sftp
grep -qE '^    AllowStreamLocalForwarding no$' "$dst_sftp" || { echo "FAIL: AllowStreamLocalForwarding no not added"; fail=1; }
grep -qE '^    PasswordAuthentication yes$' "$dst_sftp" || { echo "FAIL: admin PasswordAuthentication yes was changed"; fail=1; }
diff <(grep -v AllowStreamLocalForwarding "$dst_sftp") "$tmpdir/sftp.orig" >/dev/null || { echo "FAIL: converger touched more than one line"; fail=1; }
grep -q 'systemctl reload' "$log" || { echo "FAIL: no reload after sftp drop-in change"; fail=1; }
# Second run is a no-op (no reload, no change).
cp "$dst_sftp" "$tmpdir/sftp.after"; : >"$log"; SSHD_T_RC=0 run_sftp
cmp -s "$tmpdir/sftp.after" "$dst_sftp" || { echo "FAIL: second run changed the file"; fail=1; }
if grep -q 'systemctl reload' "$log"; then echo "FAIL: second run reloaded sshd"; fail=1; fi
# Absent file: nothing created.
rm -f "$dst_sftp"; SSHD_T_RC=0 run_sftp
[[ ! -e "$dst_sftp" ]] || { echo "FAIL: converger created jabali-sftp.conf (fresh install owns that)"; fail=1; }

# --- 5. Both install paths call the convergers. ---
main_src=$(awk '/^main\(\) \{$/,/^\}$/' install.sh)
upd_src=$(awk '/^provision_new_software\(\) \{$/,/^\}$/' install.sh)
grep -q 'ensure_ssh_deny_group' <<<"$main_src" || { echo "FAIL: main() does not call ensure_ssh_deny_group"; fail=1; }
grep -q 'ensure_ssh_deny_group' <<<"$upd_src" || { echo "FAIL: provision_new_software does not call ensure_ssh_deny_group"; fail=1; }
grep -q 'ensure_sftp_sshd_dropin' <<<"$upd_src" || { echo "FAIL: provision_new_software does not call ensure_sftp_sshd_dropin"; fail=1; }

if [[ "$fail" -ne 0 ]]; then exit 1; fi
echo "PASS: sshd deny group + SFTP stream-local lockdown shipped on both install paths"
