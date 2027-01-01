#!/usr/bin/env bash
# Run just the closing steps of main() with a stubbed health check.
set -euo pipefail
cd "$(dirname "$0")/../.."

script=${INSTALL_SH:-install.sh}
link='⭐ Like Jabali? Star it on GitHub: https://github.com/shukiv/jabali-panel'
finish=$(awk '/^main\(\) \{$/,/^}$/ {if (/^  verify_runtime_health$/) show=1; if (show && !/^}$/) print}' "$script")
run_finish() {
  bash -euc '
    verify_runtime_health() { return "$status"; }
    check_ptr_rdns() { echo "PTR checked"; }
    clear_installer_marker() { :; }
    status=$1
    eval "$2"
  ' _ "$1" "$finish"
}

out=$(run_finish 0)
if [[ "${out##*$'\n'}" != "$link" || $(grep -Fc "$link" "$script") != 1 ]]; then
  echo "FAIL: expected one star request as the last line of main()"
  exit 1
fi
if out=$(run_finish 1) || [[ "$out" == *"$link"* ]]; then
  echo "FAIL: failed health check should stop before the star request"
  exit 1
fi
echo "PASS: star request only after successful installation"
