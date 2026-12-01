#!/usr/bin/env bash
# install/tests/test_crowdsec_masked_when_security_off.sh — Security off must
# stay off (GH #2640).
#
# Server Settings → Modules → Security off stopped and disabled crowdsec, but
# every `jabali update` started it again (install_crowdsec_appsec reloads or
# restarts it), and so did every WAF config reload. The agent now masks
# crowdsec and its firewall bouncer; install.sh converges the mask from the
# panel's flag on update, skips its restarts while masked, and the module's
# install unmasks.
#
# 1. Functional: converge_crowdsec_masking and heal_crowdsec_firewall_bouncer
#    with cscli, mariadb and systemctl stubbed.
# 2. Static: where the converge runs, the unmask in install_module_security,
#    and the guards in the update-path functions that start crowdsec.
#
# Run from repo root:
#     bash install/tests/test_crowdsec_masked_when_security_off.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

fail=0

fn_body() { awk -v f="$1" '$0 ~ "^"f"\\(\\)" {p=1} p {print} p && /^\}/ {exit}' install.sh; }

helpers="$(fn_body crowdsec_masked)
$(fn_body converge_crowdsec_masking)
$(fn_body heal_crowdsec_firewall_bouncer)"
for f in crowdsec_masked converge_crowdsec_masking heal_crowdsec_firewall_bouncer; do
  grep -q "^$f()" <<<"$helpers" || { echo "FAIL: $f() not found in install.sh"; exit 1; }
done

# run_case <fn> <security_enabled flag ("" = unreadable)> <masked units> [active units]
# [enabled units] (comma separated; any other unit is disabled and stopped);
# prints the systemctl calls that change unit state.
run_case() {
  (
    FN=$1 FLAG=$2 MASKED=",$3," ACTIVE=",${4:-}," ENABLED=",${5:-},"
    PATH=/nonexistent
    _log() { :; }
    _ok() { :; }
    _warn() { :; }
    sleep() { :; }
    cscli() { :; }
    mariadb() { [[ -n "$FLAG" ]] && printf '%s\n' "$FLAG"; }
    dpkg-query() { printf 'install ok installed'; }
    systemctl() {
      case "$1" in
        is-enabled)
          local u="${*: -1}"; u="${u%.service}"
          if [[ "$MASKED" == *",$u,"* ]]; then echo masked; return 1; fi
          if [[ "$ENABLED" == *",$u,"* ]]; then echo enabled; return 0; fi
          echo disabled; return 1 ;;
        is-active)
          local a="${*: -1}"; a="${a%.service}"
          [[ "$ACTIVE" == *",$a,"* ]] ;;
        cat) return 0 ;;
        *) echo "systemctl $*" >&3 ;;
      esac
    }
    eval "$helpers"
    "$FN" >/dev/null 2>&1
  ) 3>&1
}

expect() { # <description> <calls> <wanted calls, newline separated>
  if [[ "$2" != "$3" ]]; then
    echo "FAIL: $1"
    echo "  got:  ${2:-none}" | sed '2,$s/^/        /'
    echo "  want: ${3:-none}" | sed '2,$s/^/        /'
    fail=1
  fi
}

# What the Security switch leaves: crowdsec disabled and stopped. Masked.
expect "flag 0, crowdsec disabled and stopped: mask it" \
  "$(run_case converge_crowdsec_masking 0 '')" "systemctl mask crowdsec.service"

# The bouncer needs crowdsec; its unit file can't be masked, so it is stopped.
expect "flag 0, crowdsec disabled and stopped, bouncer crash-looping: mask, stop the bouncer" \
  "$(run_case converge_crowdsec_masking 0 '' crowdsec-firewall-bouncer crowdsec-firewall-bouncer)" \
  "systemctl mask crowdsec.service
systemctl disable --now crowdsec-firewall-bouncer.service"

# Never stop a WAF on an unattended update: before #2447 `--install-module
# security` left the flag at 0 with CrowdSec meant to be on.
expect "flag 0, crowdsec running: left as it is" \
  "$(run_case converge_crowdsec_masking 0 '' crowdsec,crowdsec-firewall-bouncer)" ""
expect "flag 0, crowdsec enabled but stopped: left as it is" \
  "$(run_case converge_crowdsec_masking 0 '' '' crowdsec,crowdsec-firewall-bouncer)" ""

expect "flag 0, masked, bouncer running: stop the bouncer" \
  "$(run_case converge_crowdsec_masking 0 crowdsec crowdsec-firewall-bouncer)" \
  "systemctl disable --now crowdsec-firewall-bouncer.service"

expect "flag 0, masked, bouncer stopped and disabled: nothing to do" \
  "$(run_case converge_crowdsec_masking 0 crowdsec)" ""

expect "flag 1, masked: unmask, start nothing" \
  "$(run_case converge_crowdsec_masking 1 crowdsec)" "systemctl unmask crowdsec.service"

expect "flag 1, not masked: nothing to do" "$(run_case converge_crowdsec_masking 1 '' crowdsec)" ""

expect "flag unreadable: nothing changes, even when masked" \
  "$(run_case converge_crowdsec_masking '' crowdsec)" ""

expect "heal with crowdsec masked: the bouncer is not enabled or started" \
  "$(run_case heal_crowdsec_firewall_bouncer 0 crowdsec)" ""

# Falsifies the harness: an unmasked, stopped bouncer is still enabled and started.
expect "heal with an unmasked, stopped bouncer: enable and start (unchanged)" \
  "$(run_case heal_crowdsec_firewall_bouncer 1 '')" \
  "systemctl enable crowdsec-firewall-bouncer.service
systemctl start crowdsec-firewall-bouncer.service"

# --- static -------------------------------------------------------------------

pns="$(fn_body provision_new_software)"
conv=$(grep -n '^  converge_crowdsec_masking$' <<<"$pns" | head -1 | cut -d: -f1 || true)
appsec=$(grep -n 'install_crowdsec_appsec' <<<"$pns" | head -1 | cut -d: -f1 || true)
if [[ -z "$conv" ]]; then
  echo "FAIL: provision_new_software does not call converge_crowdsec_masking"
  fail=1
elif [[ -n "$appsec" && "$conv" -gt "$appsec" ]]; then
  echo "FAIL: converge_crowdsec_masking runs after install_crowdsec_appsec (line $conv > $appsec)"
  fail=1
fi

ims="$(fn_body install_module_security)"
um=$(grep -n 'systemctl unmask crowdsec.service' <<<"$ims" | cut -d: -f1 || true)
ic=$(grep -n '^  install_crowdsec$' <<<"$ims" | cut -d: -f1 || true)
if [[ -z "$um" || -z "$ic" || "$um" -gt "$ic" ]]; then
  echo "FAIL: install_module_security must unmask crowdsec before install_crowdsec"
  fail=1
fi

for f in install_crowdsec_appsec configure_crowdsec_mariadb ensure_crowdsec_agent_lapi_url \
         ensure_crowdsec_firewall_bouncer_lapi_url ensure_crowdsec_bouncer_poll_frequency \
         install_crowdsec_bouncer_apt_heal_hook; do
  if ! fn_body "$f" | grep -qE 'crowdsec_masked|== masked'; then
    echo "FAIL: $f starts or restarts crowdsec or its bouncer without checking the mask"
    fail=1
  fi
done

if [[ "$fail" -ne 0 ]]; then
  exit 1
fi
echo "PASS: Security off keeps crowdsec masked through the update path"
