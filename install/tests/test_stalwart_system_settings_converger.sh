#!/usr/bin/env bash
# Check conditional SystemSettings repair in the installer and update path.
set -euo pipefail

cd "$(dirname "$0")/../.."
fail() { echo "FAIL: $*" >&2; exit 1; }

install_source="${INSTALL_SOURCE:-install.sh}"
fn_src=$(awk '/^converge_stalwart_system_settings\(\) \{$/,/^\}$/' "$install_source")
[[ -n "$fn_src" ]] || fail 'converge_stalwart_system_settings() not found'
eval "$fn_src"
_log() { printf '%s\n' "$*"; }
_ok() { :; }
_warn() { printf '%s\n' "$*" >&2; }
_panel_mail_hostname() { printf 'mail.%s\n' "$1"; }

apply_fn=$(awk '/^_install_stalwart_apply_plan\(\) \{$/,/^\}$/' "$install_source")
primary_fn=$(awk '/^install_panel_primary_domain\(\) \{$/,/^\}$/' "$install_source")
grep -Fq 'converge_stalwart_system_settings "$jmap_port" "$admin_token"' <<<"$apply_fn" \
  || fail 'apply-plan path does not run the conditional SystemSettings converger'
grep -Fq 'converge_stalwart_system_settings || true' <<<"$primary_fn" \
  || fail 'fresh primary-domain path does not retry the SystemSettings converger'
grep -Fq 'if [[ -n "$default_hostname" ]]' <<<"$fn_src" \
  || fail 'settings update is not conditional on hostname/domain validity'
grep -Fq 'update x:SystemSettings --json "$patch_json"' <<<"$fn_src" \
  || fail 'settings fields are not sent together in one update'

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export FAKE_SETTINGS_DIR="$tmp"
cat >"$tmp/stalwart-cli" <<'STUB'
#!/usr/bin/env bash
case "$1 $2" in
  "query x:Domain")
    [[ "${FAKE_DOMAIN_FAIL:-0}" == 1 ]] && { echo 'connection refused' >&2; exit 8; }
    [[ "${FAKE_DOMAIN_MISSING:-0}" == 1 ]] && exit 0
    printf '%s\n' '{"name":"panel.example.test","id":"domain-1"}' ;;
  "get x:SystemSettings")
    [[ "${FAKE_GET_FAIL:-0}" == 1 ]] && { echo 'get refused' >&2; exit 9; }
    printf '%s\n' "$FAKE_SETTINGS" ;;
  "update x:SystemSettings")
    [[ "${FAKE_UPDATE_FAIL:-0}" == 1 ]] && { echo 'update refused' >&2; exit 10; }
    printf '%s' "$4" >"$FAKE_SETTINGS_DIR/patch.json" ;;
esac
STUB
chmod +x "$tmp/stalwart-cli"
export JABALI_STALWART_CLI="$tmp/stalwart-cli"
mariadb() {
  [[ "${FAKE_NO_PRIMARY:-0}" == 1 ]] && return 0
  printf '%s\n' 'panel.example.test'
}

# Missing cli and token are expected on hosts without the mail module.
export JABALI_STALWART_TOKEN_FILE="$tmp/missing-token"
JABALI_STALWART_CLI="$tmp/missing-cli" converge_stalwart_system_settings >"$tmp/out" 2>"$tmp/err" \
  || fail 'missing CLI/token did not return zero'
[[ ! -s "$tmp/err" ]] || fail 'missing CLI/token wrote to stderr'
converge_stalwart_system_settings >"$tmp/out" 2>"$tmp/err" \
  || fail 'missing token file did not return zero'
[[ ! -s "$tmp/err" ]] || fail 'missing token file wrote to stderr'

# A present but empty token file is a real configuration error.
: >"$tmp/empty-token"
JABALI_STALWART_TOKEN_FILE="$tmp/empty-token" \
  converge_stalwart_system_settings >"$tmp/out" 2>"$tmp/err" && fail 'empty token file returned zero'
grep -Fq 'token file is empty' "$tmp/err" || fail 'empty token file warning missing'

# Fresh-install states are expected and are logged without warning or failure.
FAKE_NO_PRIMARY=1 converge_stalwart_system_settings 8446 token >"$tmp/out" 2>"$tmp/err" \
  || fail 'missing panel-primary row returned non-zero'
[[ ! -s "$tmp/err" ]] || fail 'missing panel-primary row wrote a warning'
FAKE_DOMAIN_MISSING=1 converge_stalwart_system_settings 8446 token >"$tmp/out" 2>"$tmp/err" \
  || fail 'missing Stalwart x:Domain returned non-zero'
[[ ! -s "$tmp/err" ]] || fail 'missing Stalwart x:Domain wrote a warning'
unset FAKE_NO_PRIMARY FAKE_DOMAIN_MISSING

# Already-valid admin values are left untouched.
FAKE_SETTINGS='{"defaultHostname":"mail.admin.example","defaultDomainId":"domain-1"}' \
  converge_stalwart_system_settings 8446 token
[[ ! -e "$tmp/patch.json" ]] || fail 'valid administrator settings were overwritten'

# An empty hostname triggers one update containing the desired hostname and
# the resolved primary-domain id, even when the old domain id is also invalid.
FAKE_SETTINGS='{"defaultHostname":"","defaultDomainId":"missing-domain"}' \
  converge_stalwart_system_settings 8446 token
python3 - "$tmp/patch.json" <<'PY'
import json,sys
patch=json.load(open(sys.argv[1]))
assert patch == {"defaultHostname":"mail.panel.example.test","defaultDomainId":"domain-1"}, patch
PY

# Read and update failures remain warnings with non-zero status.
FAKE_SETTINGS='{}' FAKE_GET_FAIL=1 \
  converge_stalwart_system_settings 8446 token >"$tmp/out" 2>"$tmp/err" \
  && fail 'SystemSettings get failure returned zero'
grep -Fq 'get refused' "$tmp/err" || fail 'SystemSettings get error was not reported'
FAKE_SETTINGS='{}' FAKE_UPDATE_FAIL=1 \
  converge_stalwart_system_settings 8446 token >"$tmp/out" 2>"$tmp/err" \
  && fail 'SystemSettings update failure returned zero'
grep -Fq 'update refused' "$tmp/err" || fail 'SystemSettings update error was not reported'

echo 'OK: Stalwart SystemSettings are repaired only when defaults are invalid'
