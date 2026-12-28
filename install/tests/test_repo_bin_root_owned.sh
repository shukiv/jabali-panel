#!/usr/bin/env bash
# The install build stages binaries in a directory owned by root.
set -euo pipefail

cd "$(dirname "$0")/../.."
fail=0

ok()  { echo "ok   $1"; }
bad() { echo "FAIL $1"; fail=1; }

fn() { awk -v name="$1" '$0 ~ "^"name"\\(\\) \\{$" {p=1} p {print} p && /^\\}$/ {exit}' install.sh; }
src=$(fn build_backend)
if [[ -z "$src" ]]; then
  echo "FAIL build_backend() not found in install.sh"
  exit 1
fi

install_line=$(awk '/install -d .*"\$REPO_DIR\/bin"/ {print; exit}' <<<"$src")
if [[ "$install_line" == *"-o root -g root"* && "$install_line" != *'"$SERVICE_USER"'* ]]; then
  ok "build_backend creates bin/ owned by root"
else
  bad "build_backend bin/ install line does not specify root ownership: ${install_line:-missing}"
fi

clean_line=$(awk '/rm -f -- "\$REPO_DIR"\/bin\/\*\.new/ {print NR; exit}' <<<"$src")
stage_line=$(awk '/local tmp_panel="\$REPO_DIR\/bin\/.*\.new"/ {print NR; exit}' <<<"$src")
if [[ -n "$clean_line" && -n "$stage_line" && "$clean_line" -lt "$stage_line" ]]; then
  ok "build_backend clears staged files before staging"
else
  bad "build_backend does not clear bin/*.new before the first staging line"
fi

exit "$fail"
