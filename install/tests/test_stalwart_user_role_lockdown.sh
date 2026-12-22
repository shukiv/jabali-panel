#!/usr/bin/env bash
# install/tests/test_stalwart_user_role_lockdown.sh — GH #1581, Stalwart 1.1+.
#
# converge_stalwart_user_role_lockdown disables principal enumeration, API keys
# passkeys, and (1.3+) booking pages, meeting polls and video providers on
# Stalwart's built-in User role. A Stalwart that does not know a permission name
# refuses the whole patch (invalidPatch, "Invalid key for object property");
# only that refusal steps the set down: without the 1.3 names (before 1.3), then
# also without passkeys (before 1.1). Any other failure keeps the role's current
# set, so a server that fails once is never left with a weaker set by a fallback.
#
# _stalwart_with_role_permissions starts Stalwart once with
# STALWART_UPDATE_ROLE_PERMISSIONS=true and always unsets it, and a 1.x binary
# upgrade (and the migration's first start) goes through it, then re-runs the
# lockdown against the new binary.
#
# Behavioural: extracts the functions from install.sh and runs them against a
# fake stalwart-cli and a fake systemctl.
#
# Run from repo root:
#     bash install/tests/test_stalwart_user_role_lockdown.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

fail=0
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# Captured into a variable, never piped: see test_nginx_server_names_hash_on_update.sh.
fn() { awk -v name="$1" '$0 ~ "^"name"\\(\\) \\{$" {p=1} p {print} p && /^\}$/ {exit}' install.sh; }
for f in converge_stalwart_user_role_lockdown _stalwart_with_role_permissions; do
  src=$(fn "$f")
  if [[ -z "$src" ]]; then
    echo "FAIL: $f() not found in install.sh"
    exit 1
  fi
  eval "$src"
done

_log() { :; }
_ok() { printf 'OK %s\n' "$*" >>"$tmp/log"; }
_warn() { printf 'WARN %s\n' "$*" >>"$tmp/log"; }

# Fake stalwart-cli: `query x:Role --json` prints the roles; `update` records
# the patch and answers per FAKE_MODE:
#   ok        every update succeeds
#   v12       a patch naming sysBooking* is refused as Stalwart 1.1/1.2 does
#   old       a patch naming sysPasskey* is refused as Stalwart 1.0 does
#   v12down   as v12, then the second update fails for another reason (HTTP 503)
#   down      the first update fails for another reason (HTTP 503)
#   norole    no User role
cat >"$tmp/cli" <<'CLI'
#!/usr/bin/env bash
case "$1" in
  query)
    [[ "$FAKE_MODE" == norole ]] && { echo '{"id":"a","description":"System Administrator"}'; exit 0; }
    printf '%s\n' '{"id":"a","description":"System Administrator"}' '{"id":"t","description":"User","memberTenantId":"x"}' '{"id":"b","description":"User"}'
    ;;
  update)
    printf '%s %s\n' "$3" "$5" >>"$FAKE_DIR/updates"
    case "$FAKE_MODE" in
      v12) if [[ "$5" == *sysBooking* ]]; then
             printf 'error: invalidPatch\n  Invalid key for object property\n  Properties: disabledPermissions\nerror: update failed\n' >&2; exit 1
           fi ;;
      v12down) if [[ "$5" == *sysBooking* ]]; then
             printf 'error: invalidPatch\n  Invalid key for object property\n  Properties: disabledPermissions\nerror: update failed\n' >&2; exit 1
           fi
           echo 'error: server returned HTTP 503' >&2; exit 1 ;;
      old) if [[ "$5" == *sysPasskey* ]]; then
             printf 'error: invalidPatch\n  Invalid key for object property\n  Properties: disabledPermissions\nerror: update failed\n' >&2; exit 1
           fi ;;
      down) echo 'error: server returned HTTP 503' >&2; exit 1 ;;
    esac
    ;;
esac
CLI
chmod +x "$tmp/cli"
cat >"$tmp/stalwart" <<'STALWART'
#!/usr/bin/env bash
[[ "${FAKE_VERSION:-}" == unreadable ]] && exit 1
printf '%s\n' "${FAKE_VERSION:-1.2.2}"
STALWART
chmod +x "$tmp/stalwart"
export JABALI_STALWART_CLI="$tmp/cli" JABALI_STALWART_BIN="$tmp/stalwart" FAKE_DIR="$tmp"

run() { # <mode> [version] -> rc; resets the record
  : >"$tmp/updates"; : >"$tmp/log"
  FAKE_MODE="$1" FAKE_VERSION="${2:-1.2.2}" converge_stalwart_user_role_lockdown 8446 tok && echo 0 || echo $?
}

rc=$(run ok)
[[ "$rc" == 0 ]] || { echo "FAIL ok: rc $rc"; fail=1; }
[[ $(wc -l <"$tmp/updates") == 1 ]] || { echo "FAIL ok: want 1 update, got $(wc -l <"$tmp/updates")"; fail=1; }
grep -q '^b .*"sysPasskeyCreate":true' "$tmp/updates" || { echo "FAIL ok: passkeys not disabled on role b"; cat "$tmp/updates"; fail=1; }
grep -q '"jmapPrincipalQuery":true.*"sysApiKeyDestroy":true' "$tmp/updates" || { echo "FAIL ok: base set missing"; fail=1; }
for n in sysBookingPageCreate sysBookingCreate sysBookingProfileUpdate calendarBookingPublish sysPollCreate sysPollResponseGet calendarPollInvite calendarPollPublicLink sysVideoProviderGet sysVideoProviderQuery taskBookingMessage taskPollMessage; do
  grep -q "\"$n\":true" "$tmp/updates" || { echo "FAIL ok: first patch does not disable $n"; fail=1; }
done
grep -q '^OK .*booking pages, polls and video providers disabled' "$tmp/log" || { echo "FAIL ok: _ok line does not name the v13 set"; fail=1; }
grep -q '"jmapPrincipalGetAvailability":true' "$tmp/updates" || { echo "FAIL ok: base set does not disable Principal/getAvailability"; fail=1; }
if grep -q '"jmapPrincipalGet":true' "$tmp/updates"; then echo "FAIL 1.2.2: Principal/get must stay enabled"; fail=1; fi
grep -q '"jmapPrincipalGetAvailability":true' "$tmp/updates" || { echo "FAIL 1.2.2: Principal/getAvailability not disabled"; fail=1; }

rc=$(run ok 2.0.0)
[[ "$rc" == 0 ]] || { echo "FAIL 2.0.0: rc $rc"; fail=1; }
if grep -q '"jmapPrincipalGet":true' "$tmp/updates"; then echo "FAIL 2.0.0: Principal/get must stay enabled"; fail=1; fi
grep -q '"jmapPrincipalGetAvailability":true' "$tmp/updates" || { echo "FAIL 2.0.0: Principal/getAvailability not disabled"; fail=1; }

rc=$(run ok 0.16.27)
[[ "$rc" == 0 ]] || { echo "FAIL 0.16.27: rc $rc"; fail=1; }
grep -q '"jmapPrincipalGet":true' "$tmp/updates" || { echo "FAIL 0.16.27: Principal/get not disabled"; fail=1; }
grep -q '"jmapPrincipalGetAvailability":true' "$tmp/updates" || { echo "FAIL 0.16.27: Principal/getAvailability not disabled"; fail=1; }

rc=$(run ok unreadable)
[[ "$rc" == 0 ]] || { echo "FAIL unreadable version: rc $rc"; fail=1; }
grep -q '"jmapPrincipalGet":true' "$tmp/updates" || { echo "FAIL unreadable version: Principal/get not disabled"; fail=1; }
grep -q '"jmapPrincipalGetAvailability":true' "$tmp/updates" || { echo "FAIL unreadable version: Principal/getAvailability not disabled"; fail=1; }

rc=$(run v12)
[[ "$rc" == 0 ]] || { echo "FAIL v12: rc $rc"; fail=1; }
[[ $(wc -l <"$tmp/updates") == 2 ]] || { echo "FAIL v12: want full then base+passkeys (2 updates), got $(wc -l <"$tmp/updates")"; fail=1; }
tail -1 "$tmp/updates" | grep -q sysBooking && { echo "FAIL v12: fallback still names booking permissions"; fail=1; }
tail -1 "$tmp/updates" | grep -q '"sysPasskeyCreate":true' || { echo "FAIL v12: fallback dropped passkeys"; fail=1; }
tail -1 "$tmp/updates" | grep -q '"sysApiKeyCreate":true' || { echo "FAIL v12: fallback lost the API-key lockdown"; fail=1; }
grep -q '^OK .*passkeys disabled.*no booking pages' "$tmp/log" || { echo "FAIL v12: _ok line does not name the base+passkeys set"; fail=1; }

rc=$(run v12down)
[[ "$rc" == 1 ]] || { echo "FAIL v12down: rc $rc, want 1"; fail=1; }
[[ $(wc -l <"$tmp/updates") == 2 ]] || { echo "FAIL v12down: a non-refusal failure on the second update must not step down further (updates: $(wc -l <"$tmp/updates"))"; fail=1; }

rc=$(run old 1.0.2)
[[ "$rc" == 0 ]] || { echo "FAIL old: rc $rc"; fail=1; }
[[ $(wc -l <"$tmp/updates") == 3 ]] || { echo "FAIL old: want full, base+passkeys, base (3 updates), got $(wc -l <"$tmp/updates")"; fail=1; }
tail -1 "$tmp/updates" | grep -q sysPasskey && { echo "FAIL old: fallback still names passkeys"; fail=1; }
tail -1 "$tmp/updates" | grep -q '"sysApiKeyCreate":true' || { echo "FAIL old: fallback lost the API-key lockdown"; fail=1; }
tail -1 "$tmp/updates" | grep -q '"jmapPrincipalGetAvailability":true' || { echo "FAIL old: fallback lost Principal/getAvailability lockdown"; fail=1; }
if tail -1 "$tmp/updates" | grep -q '"jmapPrincipalGet":true'; then echo "FAIL old 1.2.2: fallback disables Principal/get"; fail=1; fi

rc=$(run old 0.16.27)
[[ "$rc" == 0 ]] || { echo "FAIL old 0.16.27: rc $rc"; fail=1; }
tail -1 "$tmp/updates" | grep -q '"jmapPrincipalGet":true' || { echo "FAIL old 0.16.27: fallback lost Principal/get lockdown"; fail=1; }
tail -1 "$tmp/updates" | grep -q '"jmapPrincipalGetAvailability":true' || { echo "FAIL old 0.16.27: fallback lost Principal/getAvailability lockdown"; fail=1; }

# A refusal on a release that should know the names means a wrong name: the
# role is left more open than intended, so it is a warning and rc 1, not an _ok.
rc=$(run v12 1.3.2)
[[ "$rc" == 1 ]] || { echo "FAIL v12 on 1.3.2: rc $rc, want 1"; fail=1; }
[[ $(wc -l <"$tmp/updates") == 2 ]] || { echo "FAIL v12 on 1.3.2: want 2 updates, got $(wc -l <"$tmp/updates")"; fail=1; }
grep -q '^WARN .*NOT disabled' "$tmp/log" || { echo "FAIL v12 on 1.3.2: no 'NOT disabled' warning"; fail=1; }
if grep -q '^OK ' "$tmp/log"; then echo "FAIL v12 on 1.3.2: _ok printed for a role left open"; fail=1; fi

rc=$(run v12 1.2.2)
[[ "$rc" == 0 ]] || { echo "FAIL v12 on 1.2.2: rc $rc, want 0"; fail=1; }
[[ $(wc -l <"$tmp/updates") == 2 ]] || { echo "FAIL v12 on 1.2.2: want 2 updates, got $(wc -l <"$tmp/updates")"; fail=1; }
grep -q '^OK .*no booking pages' "$tmp/log" || { echo "FAIL v12 on 1.2.2: no _ok line"; fail=1; }

rc=$(run old 1.1.0)
[[ "$rc" == 1 ]] || { echo "FAIL old on 1.1.0: rc $rc, want 1"; fail=1; }
[[ $(wc -l <"$tmp/updates") == 3 ]] || { echo "FAIL old on 1.1.0: want 3 updates, got $(wc -l <"$tmp/updates")"; fail=1; }
grep -q '^WARN .*passkeys are NOT disabled' "$tmp/log" || { echo "FAIL old on 1.1.0: no passkeys warning"; fail=1; }
if grep -q '^OK ' "$tmp/log"; then echo "FAIL old on 1.1.0: _ok printed for a role left open"; fail=1; fi

rc=$(run down)
[[ "$rc" == 1 ]] || { echo "FAIL down: rc $rc, want 1"; fail=1; }
[[ $(wc -l <"$tmp/updates") == 1 ]] || { echo "FAIL down: a non-refusal failure must not fall back (updates: $(wc -l <"$tmp/updates"))"; fail=1; }
grep -q '^WARN .*lockdown failed' "$tmp/log" || { echo "FAIL down: no warning"; fail=1; }

rc=$(run norole)
[[ "$rc" == 1 ]] || { echo "FAIL norole: rc $rc, want 1"; fail=1; }
[[ ! -s "$tmp/updates" ]] || { echo "FAIL norole: updated a role"; fail=1; }

# --- _stalwart_with_role_permissions -------------------------------------------
systemctl() { printf '%s\n' "$*" >>"$tmp/sysctl"; [[ "$1 $2" == "restart jabali-stalwart" && -n "${FAKE_RESTART_FAIL:-}" ]] && return 3; return 0; }
: >"$tmp/sysctl"
_stalwart_with_role_permissions restart || { echo "FAIL perms: rc $?"; fail=1; }
want=$'set-environment STALWART_UPDATE_ROLE_PERMISSIONS=true\nrestart jabali-stalwart\nunset-environment STALWART_UPDATE_ROLE_PERMISSIONS'
[[ "$(cat "$tmp/sysctl")" == "$want" ]] || { echo "FAIL perms: calls were:"; cat "$tmp/sysctl"; fail=1; }
: >"$tmp/sysctl"
rc=0; FAKE_RESTART_FAIL=1 _stalwart_with_role_permissions restart || rc=$?
[[ "$rc" == 3 ]] || { echo "FAIL perms: failed restart returned $rc, want 3"; fail=1; }
tail -1 "$tmp/sysctl" | grep -q '^unset-environment STALWART_UPDATE_ROLE_PERMISSIONS$' || { echo "FAIL perms: variable left set after a failed restart"; fail=1; }
unset -f systemctl

# --- wiring --------------------------------------------------------------------
grep -q '^  converge_stalwart_user_role_lockdown "\$jmap_port" "\$admin_token" || true$' <<<"$(fn _install_stalwart_apply_plan)" \
  || { echo "FAIL: _install_stalwart_apply_plan never calls converge_stalwart_user_role_lockdown"; fail=1; }
restart_src=$(fn _stalwart_restart_if_active)
[[ "$restart_src" == *"_stalwart_with_role_permissions restart"* && "$restart_src" == *_stalwart_relock_user_role* ]] \
  || { echo "FAIL: a 1.x binary upgrade does not restart with the role permissions and relock"; fail=1; }
grep -q 'converge_stalwart_user_role_lockdown "\$port"' <<<"$(fn _stalwart_relock_user_role)" \
  || { echo "FAIL: _stalwart_relock_user_role does not run the lockdown"; fail=1; }
grep -q '^  _stalwart_with_role_permissions start$' <<<"$(fn _stwm_run)" \
  || { echo "FAIL: the migration's first start does not add the role permissions"; fail=1; }

if (( fail )); then exit 1; fi
echo "PASS: test_stalwart_user_role_lockdown.sh"
