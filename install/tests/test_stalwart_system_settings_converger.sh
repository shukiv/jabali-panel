#!/usr/bin/env bash
# Check conditional SystemSettings repair in the installer and update path.
set -euo pipefail

cd "$(dirname "$0")/../.."
fail() { echo "FAIL: $*" >&2; exit 1; }

install_source="${INSTALL_SOURCE:-install.sh}"
fn_src=$(awk '/^converge_stalwart_system_settings\(\) \{$/,/^\}$/' "$install_source")
[[ -n "$fn_src" ]] || fail 'converge_stalwart_system_settings() not found'
eval "$fn_src"
_log() { :; }
_ok() { :; }
_warn() { :; }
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
  "query x:Domain") printf '%s\n' '{"name":"panel.example.test","id":"domain-1"}' ;;
  "get x:SystemSettings") printf '%s\n' "$FAKE_SETTINGS" ;;
  "update x:SystemSettings") printf '%s' "$4" >"$FAKE_SETTINGS_DIR/patch.json" ;;
esac
STUB
chmod +x "$tmp/stalwart-cli"
export JABALI_STALWART_CLI="$tmp/stalwart-cli"
mariadb() { printf '%s\n' 'panel.example.test'; }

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

echo 'OK: Stalwart SystemSettings are repaired only when defaults are invalid'
