#!/usr/bin/env bash
# install/tests/test_apparmor_quiet_probes.sh — harmless start-up reads of
# Stalwart and cscli are denied (a deny rule is not logged), never allowed.
#
# In complain mode every read the profile does not allow is logged as ALLOWED,
# which jabali-apparmor-flip-mature counts as a violation. Stalwart and cscli
# make a few reads they do without, so the profiles deny them on purpose.
#
# Asserts:
#   a. each deny line is present verbatim.
#   b. no non-deny rule line mentions those paths (guards against "fixing"
#      them with an allow).
#   c. where apparmor_parser and the system abstractions are present, both
#      profiles compile.
#
# Run from repo root:
#     bash install/tests/test_apparmor_quiet_probes.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

stalwart=install/apparmor/usr.local.bin.stalwart-mail
panel=install/apparmor/usr.local.bin.jabali-panel-api
fail=0
ok() { echo "PASS: $1"; }
bad() { echo "FAIL: $1"; fail=1; }

stalwart_allows=(
  '  @{PROC}/@{pid}/cgroup r,'
  '  /sys/fs/cgroup/jabali.slice/memory.{max,high} r,'
  '  /sys/fs/cgroup/jabali.slice/jabali-stalwart.service/memory.{max,high} r,'
)
stalwart_denies=(
  '  deny @{PROC}/@{pid}/mountinfo r,'
  '  deny @{PROC}/@{pid}/task/[0-9]*/comm rw,'
  '  deny /sys/fs/cgroup/{,**/}cpu.max r,'
  '  deny @{PROC}/sys/kernel/random/uuid r,'
  '  deny @{sys}/kernel/mm/transparent_hugepage/enabled r,'
  '  deny @{sys}/devices/**/queue/{max_sectors_kb,logical_block_size} r,'
)
panel_deny='  deny /sys/kernel/mm/hugepages/ r,'

# a. the allow and deny lines are present verbatim
for l in "${stalwart_allows[@]}"; do
  if grep -qxF -- "$l" "$stalwart"; then ok "stalwart allows: ${l#  }"; else bad "stalwart missing allow: ${l#  }"; fi
done
for l in "${stalwart_denies[@]}"; do
  if grep -qxF -- "$l" "$stalwart"; then ok "stalwart has: ${l#  }"; else bad "stalwart missing: ${l#  }"; fi
done
if grep -qxF -- "$panel_deny" "$panel"; then ok "panel has: ${panel_deny#  }"; else bad "panel missing: ${panel_deny#  }"; fi

# b. a deny rule wins over an allow: no deny may cover the allowed files, and
# no broader allow may sneak in (drop comments first).
hits=$(grep -E '^[[:space:]]*deny[[:space:]]' "$stalwart" | grep -E 'cgroup|memory\.max|memory\.high' | grep -vF 'deny /sys/fs/cgroup/{,**/}cpu.max r,' || true)
if [[ -z $hits ]]; then ok "stalwart: no deny covers the cgroup lookup or memory.max/high"; else bad "stalwart denies an allowed file:"$'\n'"$hits"; fi
allowed_re='^  (@\{PROC\}/@\{pid\}/cgroup r,|/sys/fs/cgroup/jabali\.slice/memory\.\{max,high\} r,|/sys/fs/cgroup/jabali\.slice/jabali-stalwart\.service/memory\.\{max,high\} r,)$'
hits=$(grep -vE '^[[:space:]]*(#|deny[[:space:]])' "$stalwart" | grep -E '/sys/fs/cgroup|/cgroup|mountinfo|task/|random/uuid|transparent_hugepage/enabled|max_sectors_kb|logical_block_size' | grep -vE "$allowed_re" || true)
if [[ -z $hits ]]; then ok "stalwart: no other allow rule for the probes or cgroup files"; else bad "stalwart has a broader allow:"$'\n'"$hits"; fi
hits=$(grep -vE '^[[:space:]]*(#|deny[[:space:]])' "$panel" | grep -E '/sys/kernel/mm/hugepages' || true)
if [[ -z $hits ]]; then ok "panel: no allow rule for hugepages"; else bad "panel allows hugepages:"$'\n'"$hits"; fi

# c. compile
if command -v apparmor_parser >/dev/null 2>&1 && [[ -f /etc/apparmor.d/tunables/global ]]; then
  for f in "$stalwart" "$panel"; do
    if out=$(apparmor_parser --skip-kernel-load --skip-cache -I /etc/apparmor.d "$f" 2>&1); then
      ok "compiles: $f"
    else
      bad "does not compile: $f"$'\n'"$out"
    fi
  done
else
  echo "SKIP: (c) apparmor_parser or /etc/apparmor.d/tunables/global missing"
fi

exit "$fail"
