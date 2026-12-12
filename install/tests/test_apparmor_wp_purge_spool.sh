#!/usr/bin/env bash
# Keep PHP-FPM's shared page-cache purge access limited to owner-written request files.
set -euo pipefail
cd "$(dirname "$0")/../.."
profile=install/apparmor/usr.local.libexec.jabali.fpm-exec
rules=(
  '  owner /run/jabali-wp-purge/jc*.tmp rwk,'
  '  owner /run/jabali-wp-purge/jc*.json w,'
)

for rule in "${rules[@]}"; do
  count=$(grep -Fxc "$rule" "$profile" || true)
  if [[ "$count" -ne 1 ]]; then
    echo "FAIL: expected exactly one profile rule: $rule"
    exit 1
  fi
done
spool_rule_count=$(grep -Fc '/run/jabali-wp-purge/' "$profile" || true)
if [[ "$spool_rule_count" -ne 2 ]]; then
  echo "FAIL: profile has $spool_rule_count purge spool rules, want exactly 2"
  exit 1
fi
if grep -nE '/run/jabali-wp-purge/[[:space:]]+r|/run/jabali-wp-purge/\{,\*\*\}' "$profile"; then
  echo "FAIL: profile grants access to the purge spool directory"
  exit 1
fi

# jabali update calls provision_new_software, which refreshes the installed
# profile through install_apparmor after the updated checkout is in place.
provision=$(awk '/^provision_new_software\(\)/,/^}/' install.sh)
if ! grep -Fq 'install_apparmor' <<<"$provision"; then
  echo "FAIL: provision_new_software does not refresh AppArmor profiles"
  exit 1
fi
if ! grep -Fq 'source "+installSh+" && provision_new_software' panel-api/cmd/server/update.go; then
  echo "FAIL: jabali update no longer invokes provision_new_software"
  exit 1
fi

if command -v apparmor_parser >/dev/null 2>&1 && [[ -f /etc/apparmor.d/tunables/global ]]; then
  apparmor_parser --skip-kernel-load --skip-cache -I /etc/apparmor.d -p "$profile" >/dev/null
  echo "PASS: profile has exactly the two owner-scoped spool rules and parses successfully"
else
  echo "SKIP: apparmor_parser or /etc/apparmor.d/tunables/global missing; profile compile check skipped"
  echo "PASS: profile has exactly the two owner-scoped spool rules and update convergence is wired"
fi
