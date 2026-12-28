#!/usr/bin/env bash
# install/tests/test_maldet_report_only.sh — maldet only detects and reports;
# Jabali's agent moves each hit to quarantine itself, and scans Jabali starts
# skip the shared temporary folders.
#
#   - The Jabali drop-in sets quarantine_hits="0", and install_malware_stack
#     (re-run on every update) asks a running monitor to reload it.
#   - Every maldet scan in install.sh passes -co scan_tmpdir_paths= so -a/-r
#     do not also scan /tmp, /var/tmp, /dev/shm and /var/fcgi_ipc.
#   - The post-scan hook forwards LMD's hash and the exact path bytes for each
#     hit, builds valid JSON whatever the file name holds (the panel acts on
#     these paths), and sends every hit, on stdin, in requests under 1 MiB.
#
# Run from repo root:  bash install/tests/test_maldet_report_only.sh
# INSTALL_SH=<path> tests another copy of install.sh. Exit 0 = pass.
set -euo pipefail
cd "$(dirname "$0")/../.."
INSTALL_SH="${INSTALL_SH:-install.sh}"

fail=0
pass() { echo "PASS: $*"; }
bad() { echo "FAIL: $*"; fail=1; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# --- The maldet drop-in. ---
awk "/<<'MALDET_DROPIN'/{p=1; next} p && /^MALDET_DROPIN\$/{exit} p" "$INSTALL_SH" >"$tmp/dropin"
if [[ ! -s "$tmp/dropin" ]]; then
  echo "FAIL: 00-jabali.conf heredoc not found in $INSTALL_SH"
  exit 1
fi
last_qh="$(grep '^quarantine_hits=' "$tmp/dropin" | tail -n1 || true)"
if [[ "$last_qh" != 'quarantine_hits="0"' ]]; then
  bad "the drop-in does not end with quarantine_hits=\"0\" (got: ${last_qh:-none})"
else
  pass 'the drop-in sets quarantine_hits="0"'
fi

# A running monitor reads its config at start and then only hourly or on a
# reload: the update must ask it to reload after the merge.
merge_line="$(grep -n 'echo "# JABALI-DROPIN-END"' "$INSTALL_SH" | head -n1 | cut -d: -f1 || true)"
reload_line="$(grep -n 'systemctl try-reload-or-restart jabali-maldet-monitor.service' "$INSTALL_SH" | head -n1 | cut -d: -f1 || true)"
if [[ -z "$merge_line" || -z "$reload_line" || "$reload_line" -lt "$merge_line" ]]; then
  bad "install.sh does not reload a running monitor after merging the drop-in"
else
  pass "a running monitor reloads the merged config"
fi

# --- Every maldet scan Jabali starts skips the shared temp folders. ---
scan_lines="$(grep -nE '^[^#]*maldet(ect/maldet)?([[:space:]].*)?[[:space:]](-a|-r|--scan-all|--scan-recent)([[:space:]]|$)' "$INSTALL_SH" || true)"
if [[ -z "$scan_lines" ]]; then
  bad "no maldet scan line found in $INSTALL_SH"
else
  while IFS= read -r line; do
    if [[ "$line" == *"-co scan_tmpdir_paths="* ]]; then
      pass "scan line passes scan_tmpdir_paths=: ${line#*:}"
    else
      bad "scan line also scans the shared temp folders: $line"
    fi
  done <<<"$scan_lines"
fi
awk "/<<'SCAN_UNIT'/{p=1; next} p && /^SCAN_UNIT\$/{exit} p" "$INSTALL_SH" >"$tmp/scan-unit"
if ! grep -q '^ExecStart=.*maldet.* -co scan_tmpdir_paths=' "$tmp/scan-unit"; then
  bad "the daily scan unit does not pass -co scan_tmpdir_paths="
else
  pass "the daily scan unit skips the shared temp folders"
fi

# --- The post-scan hook. ---
awk "/<<'POST_SCAN_HOOK'/{p=1; next} p && /^POST_SCAN_HOOK\$/{exit} p" "$INSTALL_SH" >"$tmp/hook.sh"
if [[ ! -s "$tmp/hook.sh" ]]; then
  echo "FAIL: post-scan-hook.sh heredoc not found in $INSTALL_SH"
  exit 1
fi
sed -i "s|^PANEL_SOCK=.*|PANEL_SOCK=\"$tmp/api.sock\"|" "$tmp/hook.sh"
python3 -c 'import socket, sys; socket.socket(socket.AF_UNIX).bind(sys.argv[1])' "$tmp/api.sock"
mkdir -p "$tmp/bin" "$tmp/posts"
# The fake curl stores each request body; the hook must send it on stdin.
cat >"$tmp/bin/curl" <<'FAKE_CURL'
#!/usr/bin/env bash
n=$(ls "$POSTS" | wc -l)
for a in "$@"; do
  if [[ "$a" == "@-" ]]; then cat >"$POSTS/$(printf '%04d' "$n").json"; fi
done
FAKE_CURL
chmod +x "$tmp/bin/curl"

# LMD 2.0.1 session TSV: sig, path, quarpath, hit_type, label, hash, size,
# owner, group, mode, mtime. Written as bytes: paths may hold quotes,
# backslashes, control characters, tabs and bytes that are not UTF-8.
python3 - "$tmp/session.tsv" "$tmp/expected.json" <<'MAKE_SESSION'
import json, sys
session, expected = sys.argv[1:3]
md5 = "0123456789abcdef0123456789abcdef"
rows, want = [], []
def hit(sig, path, hashv, quar=b"-"):
    rows.append(b"\t".join([sig, path, quar, b"HEX", b"HEX Pattern", hashv, b"17", b"alice", b"alice", b"644", b"1700000000"]))
    want.append({"signature": sig.decode(), "path_hex": path.hex(), "quarantine_path": "", "hash": hashv.decode()})
hit(b"{HEX}php.test.1", b'/home/alice/site/a\\",\\"original_path\\":\\"/home/bob/wp-config.php.php', md5.encode())
hit(b"{YARA}x", b"/home/alice/site/c\x01d.php", b"unknown")
# A tab in the name: the fields after it must not be read as the quarantine path.
hit(b"{HEX}php.test.1", b"/home/alice/site/t\t/usr/local/maldetect/quarantine/forged.php", md5.encode())
hit(b"{HEX}php.test.1", b"/home/alice/site/\xff\xfe.php", md5.encode())
# Enough hits with long names for several requests.
for i in range(1200):
    hit(b"{HEX}php.test.2", b"/home/alice/many/" + (b"n%04d-" % i) + b"x" * 300 + b".php", md5.encode())
with open(session, "wb") as f:
    f.write(b"# scan session\n" + b"\n".join(rows) + b"\n")
with open(expected, "w") as f:
    json.dump(want, f)
MAKE_SESSION

printf '{"path":"/home"}' | PATH="$tmp/bin:$PATH" LMD_SESSION_FILE="$tmp/session.tsv" LMD_HITS=1204 POSTS="$tmp/posts" \
  bash "$tmp/hook.sh" || true
if python3 - "$tmp/posts" "$tmp/expected.json" <<'CHECK_POSTS'
import json, os, sys
posts_dir, expected = sys.argv[1:3]
want = json.load(open(expected))
names = sorted(os.listdir(posts_dir))
assert len(names) >= 2, "all hits went in one request: %d" % len(names)
got = []
for n in names:
    raw = open(os.path.join(posts_dir, n), "rb").read()
    assert len(raw) < 1 << 20, "%s is %d bytes" % (n, len(raw))
    doc = json.loads(raw.decode("utf-8", "surrogateescape"))
    assert doc["source"] == "maldet" and doc["event_type"] == "file_hit" and doc["raw_json"] == {"path": "/home"}, doc.keys()
    got.extend(doc["hits"])
assert len(got) == len(want), (len(got), len(want))
for g, w in zip(got, want):
    assert set(g) == {"signature", "original_path", "path_hex", "quarantine_path", "hash"}, g
    for k in ("signature", "path_hex", "quarantine_path", "hash"):
        assert g[k] == w[k], (k, g[k], w[k])
    path = bytes.fromhex(w["path_hex"])
    assert g["original_path"].encode("utf-8", "surrogateescape") == path, (g["original_path"], path)
print("%d hits in %d requests" % (len(got), len(names)))
CHECK_POSTS
then
  pass "the hook sends every hit, on stdin, in requests under 1 MiB, with exact paths and LMD's hash"
else
  bad "the hook payloads are not valid JSON with the exact paths, hashes and no forged quarantine path"
fi

if [[ $fail -ne 0 ]]; then
  exit 1
fi
echo "PASS: maldet reports only, Jabali scans skip the shared temp folders, and the hook payload is exact"
