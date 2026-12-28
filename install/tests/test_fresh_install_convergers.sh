#!/usr/bin/env bash
# install/tests/test_fresh_install_convergers.sh — a step that only
# provision_new_software (the `jabali update` path) calls never runs on a fresh
# install, because main() does not call provision_new_software. A host that has
# not updated since its install then misses the step for good (the Cloudflare
# real-IP config was missed this way).
#
# Every function provision_new_software calls must also be reachable from
# main() (directly or through the functions main calls), or be listed in
# HEALERS below with the reason a fresh install does not need it.
#
# Run from repo root:
#     bash install/tests/test_fresh_install_convergers.sh
set -uo pipefail
cd "$(dirname "$0")/../.."
f=install.sh

# name:reason — heals hosts installed before the fix, or the fresh-install
# path already gets the same result by another route.
HEALERS=(
  "converge_crowdsec_jabali_parsers:heals hosts installed before the Jabali parsers"
  "converge_crowdsec_masking:enforces the security opt-in from the database; install honours the selection itself"
  "converge_default_vhost_ipv6:heals default vhosts written before IPv6 listeners"
  "converge_ftp_masking:fresh install masks vsftpd itself when the ftp module is off"
  "converge_hostname_docroot_perms:heals docroot modes of hosts installed before the root-owned rule"
  "converge_vsftpd_passwd_chroot:heals vsftpd configs written before the passwd chroot fix"
  "ensure_crowdsec_bouncer_poll_frequency:heals bouncer configs written before the poll setting"
  "ensure_crowdsec_firewall_bouncer_lapi_url:heals bouncer configs written before the LAPI URL fix"
  "ensure_crowdsec_nginx_bouncer_lapi_url:heals bouncer configs written before the LAPI URL fix"
  "ensure_fpm_process_control_timeout:heals FPM masters written before the timeout setting"
  "ensure_go_toolchain_current:install_go installs the pinned Go on a fresh host"
  "ensure_jabali_panel_dir_traversable:heals the directory mode of hosts installed before it was 0755"
  "ensure_jabali_sendmail_binary:build_backend installs the shim on a fresh host"
  "ensure_pdns_axfr_deny:the install_powerdns template already pins the ACL"
  "ensure_pdns_conf_no_stray_lines:heals pdns.conf files with lines older installers left"
  "ensure_pdns_primary:heals pdns configs written before the primary setting"
  "ensure_pdns_tcp_limits:the install_powerdns template already sets the limits"
  "ensure_pdns_zone_cache:the install_powerdns template already turns the zone cache off"
  "ensure_sftp_sshd_dropin:heals a drop-in written before the setting; a fresh install writes the current one"
  "ensure_snuffleupagus_loadable:heals paths created with the wrong mode by older installers"
  "ensure_snuffleupagus_rules_readable:heals rule files created with the wrong mode by older installers"
  "ensure_stalwart_not_in_panel_group:heals units written with the broad group; the fresh unit has none"
  "ensure_wpcli_symlink:heals hosts installed before the symlink"
  "provision_php_extensions:install_base_packages installs the extension set on a fresh host"
  "reap_orphan_nspawn_php_units:heals units left by older releases"
  "remove_stray_stalwart_unit:heals a unit older installers left"
  "seed_panel_mail_lineage_marker:heals certificates deployed before the marker; the deploy hook writes it afterwards"
  "sweep_leaked_policy_rcd:heals a policy-rc.d leaked by older installers"
)

fns=$(grep -oE '^[a-zA-Z_][a-zA-Z0-9_]*\(\) \{' "$f" | sed 's/() {//' | sort -u)
# A body runs to the next top-level definition: a heredoc may hold a "}" in
# column 0, so the first "^}$" is not a safe end.
body() {
  awk -v n="$1" '$0==n"() {"{p=1;print;next} p&&/^[A-Za-z_][A-Za-z0-9_]*\(\) \{/{exit} p{print}' "$f" |
    grep -v '^[[:space:]]*#'
}
calls() { body "$1" | grep -oE '[A-Za-z_][A-Za-z0-9_]*' | sort -u | grep -Fxf <(echo "$fns") | grep -vx "$1"; }

declare -A reach
queue=(main)
reach[main]=1
while ((${#queue[@]})); do
  cur=${queue[0]}
  queue=("${queue[@]:1}")
  for x in $(calls "$cur"); do
    [[ $x == provision_new_software ]] && continue
    [[ -z ${reach[$x]:-} ]] && { reach[$x]=1; queue+=("$x"); }
  done
done

declare -A healer
for h in "${HEALERS[@]}"; do healer[${h%%:*}]=1; done

fail=0
update_calls=$(calls provision_new_software)
for x in $update_calls; do
  [[ -n ${reach[$x]:-} || -n ${healer[$x]:-} ]] && continue
  echo "FAIL: $x runs only on 'jabali update' — call it from main() or add it to HEALERS with a reason"
  fail=1
done
# A healer that main now reaches, or that update no longer calls, is a stale entry.
for x in "${!healer[@]}"; do
  if [[ -n ${reach[$x]:-} ]]; then echo "FAIL: HEALERS lists $x but main() already reaches it"; fail=1
  elif ! grep -qx "$x" <<<"$update_calls"; then echo "FAIL: HEALERS lists $x but provision_new_software does not call it"; fail=1
  fi
done

((fail)) && exit 1
echo "PASS: every update-only step is a listed healer or runs on a fresh install"
