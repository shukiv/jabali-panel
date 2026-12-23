#!/usr/bin/env bash
# GH #2942: the panel admin email is also the Let's Encrypt contact address, so
# the installer never settles for one that is not fully qualified (user@domain.tld).
#   - short hostname + no env      -> the install stops with the explanation
#   - FQDN hostname + no env       -> admin@<fqdn>
#   - invalid env value            -> stops (never replaced by a derived one)
#   - valid env value              -> used as given
#   - the stop comes before the installer changes anything on the host
#
# Run from repo root:
#     bash install/tests/test_install_admin_email_fq.sh
set -uo pipefail

INSTALL_SH="${INSTALL_SH:-install.sh}"
fail=0
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

src="$(grep -m1 '^_ADMIN_EMAIL_FQ_RE=' "$INSTALL_SH")"$'\n'
for fn in _derive_admin_username admin_email_is_fq admin_email_host admin_email_default \
  admin_email_stop_needed admin_email_interactive admin_email_preflight \
  prompt_admin_account seed_admin_env; do
  body=$(awk -v f="$fn() {" '$0 == f, /^\}$/' "$INSTALL_SH")
  if [[ -z "$body" ]]; then
    echo "FAIL: $fn not defined in $INSTALL_SH"
    exit 1
  fi
  src+="$body"$'\n'
done
src="${src//\/etc\/jabali\/.admin-seeded/$tmp/.admin-seeded}"

# run <fn> <hostname> <env-email|-> : runs fn non-interactively; prints the
# admin email it settled on (or the stop message).
run() {
  local fn="$1" host="$2" given="$3"
  rm -f "$tmp/.admin-seeded"; : >"$tmp/panel.env"
  (
    set -euo pipefail
    _log() { :; }; _ok() { :; }; _warn() { :; }
    _die() { echo "DIE: $*"; exit 1; }
    eval "$src"
    export ENV_FILE="$tmp/panel.env" JABALI_NONINTERACTIVE=1 JABALI_HOSTNAME="$host"
    unset JABALI_BOOTSTRAP_ADMIN_EMAIL JABALI_ADMIN_EMAIL
    [[ "$given" == "-" ]] || export JABALI_ADMIN_EMAIL="$given"
    "$fn"
    echo "email=${JABALI_ADMIN_EMAIL:-}"
    grep '^JABALI_BOOTSTRAP_ADMIN_EMAIL=' "$tmp/panel.env" || true
  ) 2>&1
}

expect() { # <name> <got> <substring>
  if [[ "$2" != *"$3"* ]]; then
    echo "FAIL: $1: want '$3' in:"; echo "$2"; fail=1
  fi
}
reject() { # <name> <got> <substring>
  if [[ "$2" == *"$3"* ]]; then
    echo "FAIL: $1: '$3' must not appear in:"; echo "$2"; fail=1
  fi
}

stopmsg='panel admin email needed: set JABALI_ADMIN_EMAIL=you@example.com (this server'"'"'s hostname "pickinteri-jabali" is not fully qualified)'

for fn in admin_email_preflight prompt_admin_account seed_admin_env; do
  out=$(run "$fn" pickinteri-jabali -)
  expect "$fn short host stops" "$out" "DIE: $stopmsg"
  reject "$fn short host does not invent one" "$out" "email=admin@"

  out=$(run "$fn" panel.example.com -)
  reject "$fn FQDN host does not stop" "$out" "DIE:"
  [[ "$fn" == admin_email_preflight ]] || expect "$fn FQDN default" "$out" "admin@panel.example.com"

  # prompt_admin_account leaves an env value alone (admin_email_preflight and
  # seed_admin_env judge it); the other two stop on an invalid one.
  if [[ "$fn" != prompt_admin_account ]]; then
    out=$(run "$fn" panel.example.com admin@host)
    expect "$fn invalid env stops" "$out" "DIE: panel admin email 'admin@host' is not a fully qualified address"
    reject "$fn invalid env not replaced" "$out" "admin@panel.example.com"
  fi

  out=$(run "$fn" pickinteri-jabali ops@example.org)
  reject "$fn valid env under a short host" "$out" "DIE:"
  [[ "$fn" == admin_email_preflight ]] || expect "$fn valid env used" "$out" "ops@example.org"
done

# seed_admin_env writes the address it settled on.
out=$(run seed_admin_env panel.example.com -)
expect "seed writes the derived email" "$out" "JABALI_BOOTSTRAP_ADMIN_EMAIL=admin@panel.example.com"
out=$(run seed_admin_env pickinteri-jabali ops@example.org)
expect "seed writes the env email" "$out" "JABALI_BOOTSTRAP_ADMIN_EMAIL=ops@example.org"

# The regex is not looser than the old CLI check: bad labels and over-long
# addresses are not qualified.
fq() { bash -c "$src"$'\nadmin_email_is_fq "$1"' _ "$1"; }
for bad in 'a@..com' 'a@-x.com' 'a@x-.com' "a@$(printf 'x%.0s' {1..64}).com" "$(printf 'a%.0s' {1..310})@b.example.com"; do
  fq "$bad" && { echo "FAIL: '${bad:0:40}' must not be fully qualified"; fail=1; }
done
for good in a@b.co a@x.xn--p1ai first.last+tag@sub.example.org; do
  fq "$good" || { echo "FAIL: '$good' must be fully qualified"; fail=1; }
done

# A failed ask (tty read fails -> _die inside the command substitution) must stop
# the install in the caller, not carry on with an empty email.
for fn in prompt_admin_account seed_admin_env; do
  rm -f "$tmp/.admin-seeded"; : >"$tmp/panel.env"
  out=$(
    exec 2>&1
    set -euo pipefail
    _log() { :; }; _ok() { :; }; _warn() { :; }
    _die() { echo "DIE: $*" >&2; exit 1; }
    eval "$src"
    export ENV_FILE="$tmp/panel.env" JABALI_HOSTNAME=pickinteri-jabali
    unset JABALI_NONINTERACTIVE JABALI_BOOTSTRAP_ADMIN_EMAIL JABALI_ADMIN_EMAIL
    admin_email_interactive() { return 0; }
    admin_email_ask() { admin_email_stop_needed "$1"; }
    "$fn"
    echo "CONTINUED email=${JABALI_ADMIN_EMAIL:-}"
  ) 2>&1
  expect "$fn failed ask stops with the message" "$out" "DIE: $stopmsg"
  reject "$fn failed ask does not continue" "$out" "CONTINUED"
done

# The old fallback is gone.
if grep -q "looks invalid — using" "$INSTALL_SH"; then
  echo "FAIL: the 'looks invalid — using admin@host' fallback is still in $INSTALL_SH"; fail=1
fi

# The stop runs before anything on the host changes.
main_pf=$(grep -n '^  admin_email_preflight$' "$INSTALL_SH" | tail -1 | cut -d: -f1)
main_host=$(grep -n '^  apply_system_hostname$' "$INSTALL_SH" | tail -1 | cut -d: -f1)
main_swap=$(grep -n '^  ensure_swap$' "$INSTALL_SH" | tail -1 | cut -d: -f1)
main_pkgs=$(grep -n '^  install_base_packages$' "$INSTALL_SH" | tail -1 | cut -d: -f1)
if [[ -z "$main_pf" || -z "$main_host" || -z "$main_swap" || -z "$main_pkgs" ]] \
  || (( main_pf > main_host || main_pf > main_swap || main_pf > main_pkgs )); then
  echo "FAIL: admin_email_preflight must run before apply_system_hostname, ensure_swap and install_base_packages"
  fail=1
fi

if (( fail )); then exit 1; fi
echo "PASS: install admin email must be fully qualified"
