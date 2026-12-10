#!/usr/bin/env bash
# install/tests/test_docker_port_firewall.sh: Docker-published ports must obey
# UFW. Docker publishes with DNAT + FORWARD, so UFW's INPUT rules never see that
# traffic; jabali-docker-port-firewall mirrors UFW into DOCKER-USER.
#
# Asserts (no host mutation, uses --print):
#   1. every UFW tuple shape (captured from `ufw --dry-run` on Debian 13) maps
#      to the right rule on the ORIGINAL destination port/address, in order;
#      outgoing and routed rules are ignored;
#   2. a port a panel app publishes publicly is allowed unless UFW names it;
#      loopback binds, non-panel containers and path tricks are not;
#   3. bad input (malformed tuple, missing ufw.conf, wrong address family)
#      fails CLOSED; UFW disabled -> no filtering; ACCEPT policy -> no final DROP;
#   4. install.sh installs it on fresh install AND on update, with the boot
#      ExecStartPre, the ExecStartPost and the UFW path unit.
#
# Run from repo root:
#     bash install/tests/test_docker_port_firewall.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

fail=0
fw=install/docker/jabali-docker-port-firewall
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
C=JABALI-DOCKER-IN

check() { # check <name> <output> <fixed-string line>
  if ! grep -qxF -- "$3" <<<"$2"; then echo "FAIL: $1: missing line: $3"; fail=1; fi
}
absent() { # absent <name> <output> <regex>
  if grep -qE -- "$3" <<<"$2"; then echo "FAIL: $1: unexpected match: $3"; fail=1; fi
}
section() { # section <4|6> <output>: the restore payload of one family
  awk -v want="# IPv$1" '/^# IPv/ {on = ($0 == want); next} on' <<<"$2"
}

cat >"$tmp/user.rules" <<'EOF'
*filter
:ufw-user-input - [0:0]
### RULES ###

### tuple ### allow tcp 22 0.0.0.0/0 any 0.0.0.0/0 in
-A ufw-user-input -p tcp --dport 22 -j ACCEPT

### tuple ### deny tcp 7000 0.0.0.0/0 any 0.0.0.0/0 in
### tuple ### allow tcp 7000 0.0.0.0/0 any 0.0.0.0/0 in
### tuple ### allow any 3000 0.0.0.0/0 any 0.0.0.0/0 in
### tuple ### deny udp 3005 0.0.0.0/0 any 0.0.0.0/0 in
### tuple ### reject tcp 4000 0.0.0.0/0 any 0.0.0.0/0 in
### tuple ### limit tcp 2222 0.0.0.0/0 any 0.0.0.0/0 in
### tuple ### allow tcp 3001 0.0.0.0/0 any 203.0.113.0/24 in
### tuple ### allow any any 0.0.0.0/0 any 203.0.113.5 in
### tuple ### allow tcp 3002 10.0.3.13 any 0.0.0.0/0 in
### tuple ### allow tcp 3003 0.0.0.0/0 any 0.0.0.0/0 in_eth0
### tuple ### allow tcp 6000:6010 0.0.0.0/0 any 0.0.0.0/0 in
### tuple ### allow tcp 80,443,8080 0.0.0.0/0 any 0.0.0.0/0 in
### tuple ### allow tcp 2200 0.0.0.0/0 any 0.0.0.0/0 OpenSSH - in
### tuple ### allow tcp 3006 0.0.0.0/0 any 0.0.0.0/0 in comment=68656c6c6f20776f726c64
### tuple ### route:allow tcp 5000 0.0.0.0/0 any 0.0.0.0/0 in
### tuple ### allow any 5001 0.0.0.0/0 any 0.0.0.0/0 out
### tuple ### allow tcp 3007 0.0.0.0/0 1234 0.0.0.0/0 in
### tuple ### allow_log tcp 3004 0.0.0.0/0 any 0.0.0.0/0 in

### END RULES ###
COMMIT
EOF
cat >"$tmp/user6.rules" <<'EOF'
### tuple ### allow tcp 22 ::/0 any ::/0 in
### tuple ### deny any any ::/0 any 2001:db8::/32 in
EOF
printf 'ENABLED=yes\nLOGLEVEL=low\n' >"$tmp/ufw.conf"
printf 'IPV6=yes\nDEFAULT_INPUT_POLICY="DROP"\nDEFAULT_FORWARD_POLICY="DROP"\n' >"$tmp/default"
cat >"$tmp/containers.json" <<'EOF'
[
 {"Config": {"Labels": {"com.docker.compose.project.working_dir": "/var/lib/jabali/docker-apps/forgejo"}},
  "HostConfig": {"PortBindings": {
    "22/tcp": [{"HostIp": "0.0.0.0", "HostPort": "2223"}, {"HostIp": "::", "HostPort": "2223"}],
    "3000/tcp": [{"HostIp": "127.0.0.1", "HostPort": "18080"}],
    "3005/udp": [{"HostIp": "", "HostPort": "3005"}],
    "9100/tcp": [{"HostIp": "", "HostPort": "9100-9102"}],
    "9200/tcp": [{"HostIp": "0.0.0.0", "HostPort": ""}]}}},
 {"Config": {"Labels": {"com.docker.compose.project.working_dir": "/root/handrun"}},
  "HostConfig": {"PortBindings": {"80/tcp": [{"HostIp": "", "HostPort": "9000"}]}}},
 {"Config": {"Labels": {"com.docker.compose.project.working_dir": "/var/lib/jabali/docker-apps/../../../root/x"}},
  "HostConfig": {"PortBindings": {"80/tcp": [{"HostIp": "", "HostPort": "9001"}]}}},
 {"Config": {"Labels": null}, "HostConfig": {"PortBindings": null}}
]
EOF

runfw() { python3 "$fw" --print --ufw-dir "$tmp" --ufw-conf "$tmp/ufw.conf" --ufw-default "$tmp/default" --containers "$tmp/containers.json" 2>"$tmp/err"; }

# --- 1 + 2: normal mirror ---
out=$(runfw)
v4=$(section 4 "$out")
v6=$(section 6 "$out")
first=$(grep -m1 -- "^-A $C" <<<"$v4" || true)
[[ "$first" == "-A $C -m conntrack --ctstate RELATED,ESTABLISHED -j RETURN" ]] || { echo "FAIL: first rule must return established traffic, got: $first"; fail=1; }
check head "$v4" "-A $C -i docker0 -j RETURN"
check head "$v4" "-A $C -i br-+ -j RETURN"
check allow "$v4" "-A $C -p tcp -m conntrack --ctorigdstport 22 -j RETURN"
check any-proto "$v4" "-A $C -p tcp -m conntrack --ctorigdstport 3000 -j RETURN"
check any-proto "$v4" "-A $C -p udp -m conntrack --ctorigdstport 3000 -j RETURN"
check reject "$v4" "-A $C -p tcp -m conntrack --ctorigdstport 4000 -j DROP"
check limit "$v4" "-A $C -p tcp -m conntrack --ctorigdstport 2222 -j RETURN"
check from-net "$v4" "-A $C -s 203.0.113.0/24 -p tcp -m conntrack --ctorigdstport 3001 -j RETURN"
check from-ip "$v4" "-A $C -s 203.0.113.5/32 -j RETURN"
check to-ip "$v4" "-A $C -p tcp -m conntrack --ctorigdst 10.0.3.13/32 --ctorigdstport 3002 -j RETURN"
check iface "$v4" "-A $C -i eth0 -p tcp -m conntrack --ctorigdstport 3003 -j RETURN"
check range "$v4" "-A $C -p tcp -m conntrack --ctorigdstport 6000:6010 -j RETURN"
for p in 80 443 8080; do check multiport "$v4" "-A $C -p tcp -m conntrack --ctorigdstport $p -j RETURN"; done
check app "$v4" "-A $C -p tcp -m conntrack --ctorigdstport 2200 -j RETURN"
check comment "$v4" "-A $C -p tcp -m conntrack --ctorigdstport 3006 -j RETURN"
check sport "$v4" "-A $C -p tcp -m conntrack --ctorigdstport 3007 --ctorigsrcport 1234 -j RETURN"
check log "$v4" "-A $C -p tcp -m conntrack --ctorigdstport 3004 -j RETURN"
absent route "$v4" "ctorigdstport 5000"
absent out "$v4" "ctorigdstport 5001"
# UFW order: the earlier deny for 7000 must come before the later allow.
d=$(grep -nxF -- "-A $C -p tcp -m conntrack --ctorigdstport 7000 -j DROP" <<<"$v4" | cut -d: -f1)
a=$(grep -nxF -- "-A $C -p tcp -m conntrack --ctorigdstport 7000 -j RETURN" <<<"$v4" | cut -d: -f1)
[[ -n "$d" && -n "$a" && "$d" -lt "$a" ]] || { echo "FAIL: UFW rule order lost for port 7000 (deny line ${d:-none}, allow line ${a:-none})"; fail=1; }
last=$(grep -- "^-A $C" <<<"$v4" | tail -1)
[[ "$last" == "-A $C -j DROP" ]] || { echo "FAIL: last IPv4 rule must be DROP, got: $last"; fail=1; }
# panel app public ports
check panel-public "$v4" "-A $C -p tcp -m conntrack --ctorigdstport 2223 -j RETURN"
check panel-public "$v6" "-A $C -p tcp -m conntrack --ctorigdstport 2223 -j RETURN"
check panel-range "$v4" "-A $C -p tcp -m conntrack --ctorigdstport 9100:9102 -j RETURN"
absent panel-loopback "$v4" "ctorigdstport 18080"
absent non-panel "$v4" "ctorigdstport 9000"
absent traversal "$v4" "ctorigdstport 9001"
absent ufw-named "$v4" "-p udp -m conntrack --ctorigdstport 3005 -j RETURN"
check ufw-named "$v4" "-A $C -p udp -m conntrack --ctorigdstport 3005 -j DROP"
# IPv6 file only feeds the IPv6 chain
check v6 "$v6" "-A $C -s 2001:db8::/32 -j DROP"
absent v6-only "$v4" "2001:db8"
absent v4-only "$v6" "203\.0\.113"
check jump "$out" "-I DOCKER-USER -m conntrack --ctstate DNAT -o docker0 -j $C"
check jump "$out" "-I DOCKER-USER -m conntrack --ctstate DNAT -o br-+ -j $C"

# --- 3: fail closed / UFW off / ACCEPT policy ---
closed="-A $C -m conntrack --ctstate RELATED,ESTABLISHED -j RETURN
-A $C -i docker0 -j RETURN
-A $C -i br-+ -j RETURN
-A $C -j DROP"
expect_closed() { # expect_closed <name>
  local o; o=$(runfw)
  for fam in 4 6; do
    if [[ "$(section "$fam" "$o" | grep -- "^-A $C")" != "$closed" ]]; then
      echo "FAIL: $1: IPv$fam chain is not the fail-closed chain"; fail=1
    fi
  done
  grep -q "failing closed" "$tmp/err" || { echo "FAIL: $1: no 'failing closed' log line"; fail=1; }
}
cp "$tmp/user.rules" "$tmp/user.rules.good"
echo '### tuple ### allow tcp 22;reboot 0.0.0.0/0 any 0.0.0.0/0 in' >>"$tmp/user.rules"
expect_closed malformed-tuple
cp "$tmp/user.rules.good" "$tmp/user.rules"
echo '### tuple ### allow tcp 22 0.0.0.0/0 any 10.0.0.0/8 in' >>"$tmp/user6.rules"
expect_closed wrong-family
sed -i '$d' "$tmp/user6.rules"
mv "$tmp/ufw.conf" "$tmp/ufw.conf.good"
expect_closed missing-ufw-conf
mv "$tmp/ufw.conf.good" "$tmp/ufw.conf"

printf 'ENABLED=no\n' >"$tmp/ufw.conf"
o=$(runfw)
absent ufw-off "$o" "^-A $C"
printf 'ENABLED=yes\n' >"$tmp/ufw.conf"
# IPV6=no: UFW then accepts IPv6 on loopback only, so Docker's IPv6 ports close.
sed -i 's/^IPV6=yes/IPV6=no/' "$tmp/default"
o=$(runfw)
[[ "$(section 6 "$o" | grep -- "^-A $C")" == "$closed" ]] || { echo "FAIL: IPV6=no must give the fail-closed IPv6 chain"; fail=1; }
check ipv6-off "$(section 4 "$o")" "-A $C -p tcp -m conntrack --ctorigdstport 22 -j RETURN"
sed -i 's/^IPV6=no/IPV6=yes/' "$tmp/default"
sed -i 's/DEFAULT_INPUT_POLICY="DROP"/DEFAULT_INPUT_POLICY="ACCEPT"/' "$tmp/default"
o=$(runfw)
absent accept-policy "$o" "^-A $C -j DROP$"
check accept-policy "$(section 4 "$o")" "-A $C -p tcp -m conntrack --ctorigdstport 4000 -j DROP"

# --- 4: wiring ---
grep -qE '^ensure_docker_port_firewall\(\)' install.sh || { echo "FAIL: install.sh must define ensure_docker_port_firewall"; fail=1; }
for fn in install_docker_engine provision_new_software; do
  # Body ends at the next function header: install_docker_engine holds a JSON
  # heredoc whose "}" sits in column 0.
  body=$(awk -v f="$fn" 'on && /^[a-z_]+\(\) *\{/ {exit} $0 ~ "^"f"\\(\\)" {on=1} on {print}' install.sh)
  grep -qE '^\s+ensure_docker_port_firewall\b' <<<"$body" || { echo "FAIL: $fn must call ensure_docker_port_firewall (update path: install_docker_engine never runs on jabali update)"; fail=1; }
done
dropin=install/systemd/docker-jabali-port-firewall.conf
grep -qxF 'ExecStartPre=-/usr/local/bin/jabali-docker-port-firewall --pre' "$dropin" || { echo "FAIL: $dropin needs the boot ExecStartPre"; fail=1; }
grep -qxF 'ExecStartPost=-/usr/local/bin/jabali-docker-port-firewall' "$dropin" || { echo "FAIL: $dropin needs the ExecStartPost"; fail=1; }
for f in /etc/ufw/user.rules /etc/ufw/user6.rules /etc/ufw/ufw.conf /etc/default/ufw; do
  grep -qxF "PathChanged=$f" install/systemd/jabali-docker-port-firewall.path || { echo "FAIL: path unit must watch $f"; fail=1; }
done
grep -qxF 'ExecStart=/usr/local/bin/jabali-docker-port-firewall' install/systemd/jabali-docker-port-firewall.service || { echo "FAIL: service must run the script"; fail=1; }

if [[ "$fail" -ne 0 ]]; then exit 1; fi
echo "OK: Docker-published ports mirror UFW, fail closed, and install on fresh install + update"
