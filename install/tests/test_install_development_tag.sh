#!/usr/bin/env bash
# Development installs resolve the movable development tag and fall back to
# main when no weekly release has been published yet.
set -euo pipefail

cd "$(dirname "$0")/../.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

fn() { awk -v name="$1" '$0 ~ "^"name"\\(\\) \\{$" {p=1} p {print} p && /^\}$/ {exit}' install.sh; }
for f in _development_tag_commit follow_stable_release; do
  src=$(fn "$f")
  [[ -n "$src" ]] || { echo "FAIL: $f() not found in install.sh"; exit 1; }
  eval "$src"
done

expect() {
  if [[ "$2" == "$3" ]]; then echo "ok   $1"; else echo "FAIL $1: got '$2', want '$3'"; exit 1; fi
}

S=1111111111111111111111111111111111111111
T=2222222222222222222222222222222222222222
printf '%s refs/tags/development\n' "$S" >"$tmp/light"
printf '%s refs/tags/development\n%s refs/tags/development^{}\n' "$T" "$S" >"$tmp/annotated"
printf '%s refs/tags/development-preview\n' "$S" >"$tmp/absent"
expect "lightweight development tag names its commit" "$(_development_tag_commit "$tmp/light")" "$S"
expect "annotated development tag uses its peeled commit" "$(_development_tag_commit "$tmp/annotated")" "$S"
expect "look-alike tag is not treated as development" "$(_development_tag_commit "$tmp/absent")" ""

FAKE_REFS="$tmp/absent"
curl_ipv4_retry() {
  local out=""
  while (($#)); do case "$1" in -o) out="$2"; shift 2;; *) shift;; esac; done
  cp "$FAKE_REFS" "$out"
}
_installed_release_channel() { :; }
_log() { :; }
_warn() { printf '%s\n' "$*" >"$tmp/warn"; }
_die() { echo "FAIL unexpected fatal: $*"; exit 1; }
REPO_BRANCH=main
_cli_args=()
unset JABALI_INSTALL_COMMIT JABALI_PREBUILT_BIN JABALI_RELEASE_MANIFEST JABALI_REPO_URL JABALI_REPO_BRANCH
JABALI_RELEASE_CHANNEL=development
export JABALI_RELEASE_CHANNEL
follow_stable_release
expect "missing development tag falls back to main install" "$(cat "$tmp/warn")" \
  "GitHub has no development release tag yet; installing the newest main instead"

curl_ipv4_retry() { return 22; }
: >"$tmp/warn"
follow_stable_release
expect "failed refs read warns and falls back on development" "$(cat "$tmp/warn")" \
  "could not read the development release tag from GitHub; installing the newest main instead"

JABALI_RELEASE_CHANNEL=stable
export JABALI_RELEASE_CHANNEL
_die() { printf '%s\n' "$*" >"$tmp/die"; exit 99; }
if (follow_stable_release); then
  echo "FAIL stable refs read failure did not stop installation"
  exit 1
fi
expect "failed refs read keeps the stable error" "$(cat "$tmp/die")" \
  "could not read the stable release's commit from GitHub. To install the newest main instead, set JABALI_RELEASE_CHANNEL=development"
