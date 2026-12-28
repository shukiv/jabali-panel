#!/usr/bin/env bash
# install.sh runs as root, and /tmp is shared with every account on the host.
# Whatever the installer downloads, unpacks, installs from or writes there goes
# into a private temp dir or file made by mktemp, never into a fixed name.
#
# Fails on any /tmp/<name> path in install.sh's code that is not a mktemp
# template (one with XXXXXX in it), and on /tmp itself as a tar -C or cd
# target. Comment lines are skipped. A reviewed exception goes in ALLOW, by its
# exact line text with the indentation trimmed.
#
# Run from repo root:
#     bash install/tests/test_install_private_tmp_paths.sh
set -uo pipefail

INSTALL_SH="${INSTALL_SH:-install.sh}"

# Reviewed lines that may name a fixed path under /tmp.
ALLOW=()

if [[ ! -f "$INSTALL_SH" ]]; then
  echo "FAIL: $INSTALL_SH not found"
  exit 1
fi

hits=$(awk '
  /^[[:space:]]*#/ { next }
  {
    bad = 0
    s = $0
    while (match(s, /\/tmp\/[A-Za-z0-9_.${}@%+-]*/)) {
      if (substr(s, RSTART, RLENGTH) !~ /XXXXXX/) bad = 1
      s = substr(s, RSTART + RLENGTH)
    }
    if ($0 ~ /(-C|--directory[= ]|cd)[[:space:]]*\/tmp\/?([[:space:];"]|$)/) bad = 1
    if (bad) printf "%d:%s\n", NR, $0
  }' "$INSTALL_SH")

fail=0
while IFS= read -r hit; do
  [[ -n "$hit" ]] || continue
  text="${hit#*:}"
  text="${text#"${text%%[![:space:]]*}"}"
  allowed=0
  for a in "${ALLOW[@]}"; do
    [[ "$text" == "$a" ]] && allowed=1 && break
  done
  if (( ! allowed )); then
    echo "FAIL: $INSTALL_SH:${hit%%:*} uses a fixed path under /tmp: $text"
    fail=1
  fi
done <<<"$hits"

if (( fail )); then
  echo "Use a private temp dir or file instead, e.g. d=\"\$(mktemp -d /tmp/jabali-<name>.XXXXXXXX)\"."
  echo "RESULT: FAIL"
  exit 1
fi
echo "RESULT: PASS"
