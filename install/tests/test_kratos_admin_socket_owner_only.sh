#!/usr/bin/env bash
# install/tests/test_kratos_admin_socket_owner_only.sh — the Kratos admin
# socket is owner-only (0600) in all three places that pin it: the kratos.yml
# template, the systemd unit's ExecStartPost, and the install.sh postcondition.
# The public socket keeps its group-accessible mode.
#
# Run from repo root:  bash install/tests/test_kratos_admin_socket_owner_only.sh

set -euo pipefail

ROOT="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." >/dev/null && pwd)"
TMPL="$ROOT/install/kratos.yml.tmpl"
UNIT="$ROOT/install/systemd/jabali-kratos.service"
INSTALL="$ROOT/install.sh"
FAIL=0

check() { # <name> <want> <got>
  if [[ "$2" == "$3" ]]; then
    printf '[PASS] %s\n' "$1"
  else
    printf '[FAIL] %s — want %q, got %q\n' "$1" "$2" "$3" >&2
    FAIL=1
  fi
}

# serve.admin.socket.mode: first `mode:` after the admin socket host line.
tmpl_admin_mode="$(awk '/host: "unix:\/run\/jabali-kratos\/admin\.sock"/{f=1} f&&/^[[:space:]]*mode:/{print $2; exit}' "$TMPL")"
check "kratos.yml.tmpl admin socket mode" "0600" "$tmpl_admin_mode"

tmpl_public_mode="$(awk '/host: "unix:\/run\/jabali-kratos\/public\.sock"/{f=1} f&&/^[[:space:]]*mode:/{print $2; exit}' "$TMPL")"
check "kratos.yml.tmpl public socket mode unchanged" "0660" "$tmpl_public_mode"

unit_admin_mode="$(sed -n 's|^ExecStartPost=/bin/chmod \([0-7]*\) /run/jabali-kratos/admin\.sock$|\1|p' "$UNIT")"
check "jabali-kratos.service admin chmod" "0600" "$unit_admin_mode"

unit_public_mode="$(sed -n 's|^ExecStartPost=/bin/chmod \([0-7]*\) /run/jabali-kratos/public\.sock$|\1|p' "$UNIT")"
check "jabali-kratos.service public chmod unchanged" "0660" "$unit_public_mode"

inst_admin="$(sed -n 's|^[[:space:]]*if ! verify_socket_perms /run/jabali-kratos/admin\.sock \([a-z-]*\) \([a-z-]*\) \([0-7]*\); then$|\1 \2 \3|p' "$INSTALL")"
check "install.sh admin verify_socket_perms (user group mode)" "jabali jabali-sockets 600" "$inst_admin"

inst_public="$(sed -n 's|^[[:space:]]*if ! verify_socket_perms /run/jabali-kratos/public\.sock \([a-z-]*\) \([a-z-]*\) \([0-7]*\); then$|\1 \2 \3|p' "$INSTALL")"
check "install.sh public verify_socket_perms unchanged" "jabali jabali-sockets 660" "$inst_public"

exit "$FAIL"
