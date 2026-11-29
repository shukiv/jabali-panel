#!/usr/bin/env bash
# install/tests/test_crowdsec_appsec_routines.sh — the AppSec acquisition that
# install_crowdsec_appsec writes runs one engine routine per CPU, at most 4.
#
# CrowdSec's default is one routine: one slow request then holds up every other
# request on the box. This runs install.sh's own lines with a fake nproc:
#   1. the routines value: nproc 1 -> 1, 2 -> 2, 8 -> 4, failing/garbage -> 1;
#   2. the singular acquis (desired_acquis) carries it;
#   3. a bot-detection (plural, agent-owned) acquis gets only its routines line
#      set, in the place appseccfg.RenderAcquis puts it, composition untouched.
# appseccfg.AppsecRoutines (Go, the agent's copy of the acquis) uses the same
# rule; internal/appseccfg tests pin that side.
#
# Run from repo root:  bash install/tests/test_crowdsec_appsec_routines.sh
# INSTALL_SH=<path> tests another copy of install.sh. Exit 0 = pass.
set -euo pipefail
cd "$(dirname "$0")/../.."
INSTALL_SH="${INSTALL_SH:-install.sh}"

fail=0
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

fn="$(awk '$0 == "install_crowdsec_appsec() {" {p=1} p {print} p && /^}$/ {exit}' "$INSTALL_SH")"
routines_block="$(awk '/^  local _appsec_routines$/{p=1} p{print} p&&/^  fi$/{exit}' <<<"$fn")"
desired_line="$(grep -m1 '^  local desired_acquis=' <<<"$fn" || true)"
plural_sed="$(grep -m1 "^      sed -i -e '/^routines:/d'" <<<"$fn" || true)"
if [[ -z "$routines_block" || -z "$desired_line" || -z "$plural_sed" ]]; then
  echo "FAIL: install_crowdsec_appsec lacks the routines computation, the singular acquis or the plural routines edit"
  exit 1
fi

mkdir -p "$tmp/bin"
cat >"$tmp/bin/nproc" <<'EOF'
#!/bin/sh
[ "$FAKE_NPROC" = fail ] && exit 1
printf '%s\n' "$FAKE_NPROC"
EOF
chmod +x "$tmp/bin/nproc"

# Runs install.sh's lines in a function (they use `local`).
run() {
  FAKE_NPROC="$1" PATH="$tmp/bin:$PATH" acquis_file="$2" bash -c "f() {
$routines_block
$3
}; f"
}

plural=$'# Managed by jabali — AppSec acquisition\nappsec_configs:\n - crowdsecurity/jabali-appsec\n - crowdsecurity/jabali-bot-exempt\n - crowdsecurity/appsec-bot-challenge-scoring\nlabels:\n  type: appsec\nlisten_addr: 127.0.0.1:7422\nsource: appsec\n'

for case in 1:1 2:2 8:4 fail:1 abc:1 0:1; do
  in="${case%%:*}" want="${case##*:}"

  out="$(run "$in" "" "$desired_line
printf '%s' \"\$desired_acquis\"")"
  if ! grep -qxF "routines: $want" <<<"$out"; then
    echo "FAIL: nproc=$in: singular acquis lacks 'routines: $want':"
    printf '%s\n' "$out"
    fail=1
  fi
  for line in 'appsec_config: crowdsecurity/jabali-appsec' 'listen_addr: 127.0.0.1:7422' 'source: appsec'; do
    if ! grep -qxF "$line" <<<"$out"; then
      echo "FAIL: nproc=$in: singular acquis lost '$line'"
      fail=1
    fi
  done

  # Plural: no routines line yet, then a stale one; both end as exactly one.
  for start in none stale; do
    f="$tmp/plural-$in-$start.yaml"
    if [[ $start == none ]]; then printf '%s' "$plural" >"$f"; else printf '%s' "${plural/source: appsec/routines: 9$'\n'source: appsec}" >"$f"; fi
    run "$in" "$f" "$plural_sed"
    want_file="${plural/source: appsec/routines: $want$'\n'source: appsec}"
    if ! cmp -s <(printf '%s' "$want_file") "$f"; then
      echo "FAIL: nproc=$in ($start): plural acquis is not the composition + 'routines: $want' before source:"
      diff <(printf '%s' "$want_file") "$f" || true
      fail=1
    fi
  done
done

if [[ $fail -eq 0 ]]; then
  echo "PASS: AppSec acquis routines = min(nproc, 4), singular and bot-detection forms"
fi
exit "$fail"
