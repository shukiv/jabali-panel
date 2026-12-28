#!/usr/bin/env bash
# install/tests/test_etc_jabali_root_owned.sh — checks directory setup in install.sh.
#
# Run from repo root:
#     bash install/tests/test_etc_jabali_root_owned.sh
set -euo pipefail

cd "$(dirname "$0")/../.."
install_source=${1:-install.sh}
fail=0
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

ok()  { echo "ok   $1"; }
bad() { echo "FAIL $1"; fail=1; }
fn() {
  awk -v name="$1" '$0 ~ "^"name"\\(\\) \\{$" {p=1} p {print} p && /^\}$/ {exit}' "$install_source"
}

ensure_src=$(fn ensure_user_and_dirs)
stalwart_src=$(fn install_stalwart)
converge_src=$(fn _converge_dkim_dir)
if [[ -z "$ensure_src" || -z "$stalwart_src" ]]; then
  echo "FAIL expected installer functions not found in $install_source"
  exit 1
fi

env_line=$(grep -F '"$(dirname "$ENV_FILE")"' <<<"$ensure_src" || true)
if [[ "$env_line" == *'install -d -m 0755 -o root -g root '* && "$env_line" != *'-o "$SERVICE_USER"'* ]]; then
  ok "the environment directory is root-owned and traversable"
else
  bad "ensure_user_and_dirs creates the environment directory as: ${env_line:-nothing}"
fi

dkim_line=$(grep -F '/etc/jabali-panel/dkim' <<<"$stalwart_src" | grep 'install -d' | head -1 || true)
if [[ "$dkim_line" == *'install -d -m 0700 -o root -g root /etc/jabali-panel/dkim'* && "$dkim_line" != *'$SERVICE_USER'* ]]; then
  ok "Stalwart setup creates the DKIM directory as root-only"
else
  bad "install_stalwart creates the DKIM directory as: ${dkim_line:-nothing}"
fi

if grep -Fxq '  _converge_dkim_dir' <<<"$ensure_src" &&
  grep -Fq '[[ -d "$dkim_dir" && ! -L "$dkim_dir" ]]' <<<"$converge_src"; then
  ok "the existing-directory convergence skips links and absent paths"
else
  bad "the DKIM convergence does not guard against absent paths and links"
fi

if [[ -z "$converge_src" ]]; then
  exit "$fail"
fi

install() {
  if [[ $(id -u) -eq 0 ]]; then
    command install "$@"
    return
  fi
  local -a args=()
  while (($#)); do
    case "$1" in
      -o|-g) shift 2 ;;
      *) args+=("$1"); shift ;;
    esac
  done
  command install "${args[@]}"
}
eval "$converge_src"

existing="$tmp/etc/jabali-panel/dkim"
mkdir -p "$existing"
chmod 0750 "$existing"
_converge_dkim_dir "$existing"
if [[ $(stat -c '%a' "$existing") == 700 ]]; then
  ok "an existing DKIM directory converges to mode 0700"
else
  bad "an existing DKIM directory has mode $(stat -c '%a' "$existing"), expected 700"
fi
if [[ $(id -u) -ne 0 ]] || [[ $(stat -c '%U:%G' "$existing") == root:root ]]; then
  ok "the existing DKIM directory is root-owned when run as root"
else
  bad "the existing DKIM directory owner is $(stat -c '%U:%G' "$existing"), expected root:root"
fi

absent="$tmp/absent/dkim"
mkdir -p "$(dirname "$absent")"
_converge_dkim_dir "$absent"
if [[ ! -e "$absent" && ! -L "$absent" ]]; then
  ok "an absent DKIM directory remains absent"
else
  bad "an absent DKIM directory was created"
fi

target="$tmp/target"
mkdir -p "$target"
chmod 0750 "$target"
link="$tmp/link"
ln -s "$target" "$link"
_converge_dkim_dir "$link"
if [[ -L "$link" && $(stat -c '%a' "$target") == 750 ]]; then
  ok "a DKIM directory link and its target remain untouched"
else
  bad "a DKIM directory link changed or its target mode became $(stat -c '%a' "$target")"
fi

exit "$fail"
