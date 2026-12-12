#!/usr/bin/env bash
# Refresh trusted Cloudflare ranges in the hosted service nginx vhost.
set -euo pipefail

VHOST=${JABALI_CF_VHOST:-/etc/nginx/sites-available/jabalihosted-api.conf}
V4=$(mktemp)
V6=$(mktemp)
RANGES=$(mktemp)
CANDIDATE=$(mktemp "$(dirname "$VHOST")/.jabalihosted-api.XXXXXX")
BACKUP=$(mktemp "${VHOST}.backup.XXXXXX")
trap 'rm -f "$V4" "$V6" "$RANGES" "$CANDIDATE" "$BACKUP"' EXIT

curl -fsS --max-time 20 https://www.cloudflare.com/ips-v4 > "$V4"
curl -fsS --max-time 20 https://www.cloudflare.com/ips-v6 > "$V6"
python3 - "$V4" "$V6" "$RANGES" <<'PY'
import ipaddress
import pathlib
import sys

v4_path, v6_path, out_path = map(pathlib.Path, sys.argv[1:])
all_ranges = []
for path, version in ((v4_path, 4), (v6_path, 6)):
    lines = [line.strip() for line in path.read_text().splitlines() if line.strip()]
    if not lines:
        raise SystemExit(f"refresh-cf-ranges: IPv{version} range list is empty")
    for value in lines:
        if "/" not in value:
            raise SystemExit(f"refresh-cf-ranges: invalid IPv{version} CIDR")
        try:
            network = ipaddress.ip_network(value, strict=False)
        except ValueError as exc:
            raise SystemExit(f"refresh-cf-ranges: invalid CIDR: {exc}")
        if network.version != version:
            raise SystemExit(f"refresh-cf-ranges: wrong address family in IPv{version} list")
        all_ranges.append(str(network))
if len(all_ranges) < 10:
    raise SystemExit(f"refresh-cf-ranges: fetched too few ranges ({len(all_ranges)})")
body = "# Cloudflare ranges — auto-refreshed by refresh-cf-ranges.sh\n"
body += "".join(f"set_real_ip_from {network};\n" for network in all_ranges)
body += "real_ip_header CF-Connecting-IP;"
out_path.write_text(body)
PY

START='# --- BEGIN cf-ranges ---'
END='# --- END cf-ranges ---'
if ! grep -qF "$START" "$VHOST" || ! grep -qF "$END" "$VHOST"; then
  echo "refresh-cf-ranges: markers not found in $VHOST — nothing to update" >&2
  exit 1
fi
cp -p "$VHOST" "$CANDIDATE"
python3 - "$VHOST" "$RANGES" "$CANDIDATE" "$START" "$END" <<'PY'
import pathlib
import sys

vhost, ranges, candidate = map(pathlib.Path, sys.argv[1:4])
start, end = sys.argv[4:6]
body = vhost.read_text()
block = ranges.read_text().strip()
pre, rest = body.split(start, 1)
_, post = rest.split(end, 1)
candidate.write_text(pre + start + "\n" + block + "\n" + end + post)
PY

if cmp -s "$VHOST" "$CANDIDATE"; then
  echo "refresh-cf-ranges: unchanged"
  exit 0
fi
cp -p "$VHOST" "$BACKUP"
mv "$CANDIDATE" "$VHOST"
if nginx -t; then
  systemctl reload nginx
  echo "refresh-cf-ranges: reloaded nginx"
else
  cp -p "$BACKUP" "$VHOST"
  echo "refresh-cf-ranges: nginx -t FAILED — restored the previous vhost" >&2
  exit 1
fi
