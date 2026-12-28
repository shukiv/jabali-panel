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
#   - The hook posts each row of a session file once: LMD hands it the
#     monitor's whole session file again on every escalation and digest, and
#     a digest empties that file and reuses its name. LMD rewrites
#     session.monitor.current right after that, and its time tells the hook
#     the file was emptied, even when the new rows equal the old ones.
#   - Each session file has its own lock: a scan never waits on the monitor,
#     and a run that waits too long posts, from its own copy, the rows past
#     the saved state and saves none.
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
if bash -n "$tmp/hook.sh"; then
  pass "the hook parses"
else
  bad "the hook does not parse"
fi
# The hook keeps its state in a root-only folder, which install_malware_stack
# also creates. The tests point it at a temp folder owned by this user.
if grep -qx 'STATE_DIR="/var/lib/jabali/maldet-hook"' "$tmp/hook.sh" && grep -qx 'STATE_UID=0' "$tmp/hook.sh"; then
  pass "the hook keeps its state in /var/lib/jabali/maldet-hook, owned by root"
else
  bad "the hook does not keep its state in /var/lib/jabali/maldet-hook, owned by root"
fi
fn_line="$(grep -n '^install_malware_stack() {' "$INSTALL_SH" | head -n1 | cut -d: -f1 || true)"
dir_line="$(grep -nx '  install -d -m 0700 -o root -g root /var/lib/jabali/maldet-hook' "$INSTALL_SH" | head -n1 | cut -d: -f1 || true)"
hook_line="$(grep -n "<<'POST_SCAN_HOOK'" "$INSTALL_SH" | head -n1 | cut -d: -f1 || true)"
if [[ -n "$fn_line" && -n "$dir_line" && -n "$hook_line" && "$dir_line" -gt "$fn_line" && "$dir_line" -lt "$hook_line" ]]; then
  pass "install_malware_stack creates the hook's state folder, root-only"
else
  bad "install_malware_stack does not create /var/lib/jabali/maldet-hook 0700 root"
fi
sed -i -e "s|^PANEL_SOCK=.*|PANEL_SOCK=\"$tmp/api.sock\"|" \
  -e "s|^STATE_DIR=.*|STATE_DIR=\"$tmp/state0\"|" -e "s|^STATE_UID=.*|STATE_UID=$(id -u)|" "$tmp/hook.sh"
if grep -q '/var/lib/jabali/maldet-hook' "$tmp/hook.sh"; then
  echo "FAIL: the test copy of the hook still uses /var/lib/jabali/maldet-hook"
  exit 1
fi
python3 -c 'import socket, sys; socket.socket(socket.AF_UNIX).bind(sys.argv[1])' "$tmp/api.sock"
mkdir -p "$tmp/bin" "$tmp/posts"
# The fake curl stores each request body; the hook must send it on stdin.
# CURL_FAIL_FROM=N fails every request after the first N in $POSTS;
# CURL_SLEEP=S waits S seconds first; CURL_STARTED=FILE is created before that.
cat >"$tmp/bin/curl" <<'FAKE_CURL'
#!/usr/bin/env bash
if [[ -n "${CURL_STARTED:-}" ]]; then
  : >"$CURL_STARTED"
fi
sleep "${CURL_SLEEP:-0}"
n=$(ls "$POSTS" | wc -l)
for a in "$@"; do
  if [[ "$a" == "@-" ]]; then
    if [[ -n "${CURL_FAIL_FROM:-}" && $n -ge $CURL_FAIL_FROM ]]; then
      cat >/dev/null
      echo "curl: (7) Failed to connect" >&2
      exit 7
    fi
    cat >"$POSTS/$(printf '%04d' "$n").json"
  fi
done
FAKE_CURL
chmod +x "$tmp/bin/curl"

# LMD 2.0.1 session TSV: sig, path, quarpath, hit_type, label, hash, size,
# owner, group, mode, mtime. Written as bytes: paths may hold quotes,
# backslashes, control characters, tabs and bytes that are not UTF-8.
python3 - "$tmp/session.tsv.261226-0000.100" "$tmp/expected.json" <<'MAKE_SESSION'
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

printf '{"path":"/home"}' | PATH="$tmp/bin:$PATH" LMD_SESSION_FILE="$tmp/session.tsv.261226-0000.100" LMD_HITS=1204 POSTS="$tmp/posts" \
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

# --- The hook posts each session row once. ---
# A copy of the hook with its state in DIR: hook_with_state DIR OUT.
hook_with_state() {
  sed "s|^STATE_DIR=.*|STATE_DIR=\"$1\"|" "$tmp/hook.sh" >"$2"
}
hs="$tmp/hook-state.sh"
hook_with_state "$tmp/state" "$hs"
sess="$tmp/sess"
mkdir -p "$sess" "$tmp/run"

# One LMD 2.0.1 session row for /home/alice/site/NAME.php.
row() {
  printf '{HEX}php.test.1\t/home/alice/site/%s.php\t-\tHEX\tHEX Pattern\t0123456789abcdef0123456789abcdef\t17\talice\talice\t644\t1700000000\n' "$1"
}
# session FILE NAME...: write FILE afresh with a header and these rows.
session() {
  local f=$1 r
  shift
  { printf '# scan session\n'; for r in "$@"; do row "$r"; done; } >"$f"
}
# append FILE NAME...: add rows to FILE.
append() {
  local f=$1 r
  shift
  for r in "$@"; do row "$r"; done >>"$f"
}

# posted DIR...: one "event_type[names]" per request, joined by "|".
# posted --names DIR...: every posted name, sorted.
cat >"$tmp/posted.py" <<'POSTED'
import json, os, sys
args = sys.argv[1:]
names_only = args[:1] == ["--names"]
out, names = [], []
for d in args[1:] if names_only else args:
    for n in sorted(os.listdir(d)):
        doc = json.loads(open(os.path.join(d, n), "rb").read().decode("utf-8", "surrogateescape"))
        got = [os.path.basename(h["original_path"])[:-len(".php")] for h in doc["hits"]]
        names.extend(got)
        out.append("%s[%s]" % (doc["event_type"], " ".join(got)))
print(" ".join(sorted(names)) if names_only else "|".join(out))
POSTED

# run_hook HOOK FILE SCAN_TYPE [VAR=value...]: run the hook once as LMD does;
# $got then holds what it posted ("" = no request at all).
runs=0
run_hook() {
  local h=$1 f=$2 type=$3 d
  shift 3
  runs=$((runs + 1))
  d="$tmp/run/$runs"
  mkdir -p "$d"
  printf '{"path":"/home"}' | env PATH="$tmp/bin:$PATH" LMD_SESSION_FILE="$f" LMD_SCAN_TYPE="$type" LMD_HITS=9 \
    POSTS="$d" "$@" bash "$h" 2>>"$tmp/hook.err" || true
  got="$(python3 "$tmp/posted.py" "$d")" || got="unreadable request"
}
# expect NAME WANT: $got must be WANT.
expect() {
  if [[ "$got" == "$2" ]]; then
    pass "$1"
  else
    local g="${got:-no request}" w="${2:-no request}"
    bad "$1 (posted: ${g:0:300}; want: ${w:0:300})"
  fi
}

f1="$sess/session.tsv.261226-0101.111"
session "$f1" r1 r2
run_hook "$hs" "$f1" escalation
expect "t1 a new session file: both rows are posted" 'file_hit[r1 r2]'
if [[ "$(stat -c '%a' "$tmp/state" 2>/dev/null)" == 700 && "$(stat -c '%a' "$tmp/state/${f1##*/}.sent" 2>/dev/null)" == 600 ]]; then
  pass "t1 the hook creates its state folder 0700 and a 0600 state file"
else
  bad "t1 no 0700 state folder with a 0600 state file"
fi
append "$f1" r3
run_hook "$hs" "$f1" escalation
expect "t1 one row added: only that row is posted" 'file_hit[r3]'

run_hook "$hs" "$f1" escalation
expect "t2 no new row: no request at all" ''
run_hook "$hs" "$f1" digest
expect "t2 no new row, digest: one empty scan_completed request" 'scan_completed[]'

f3="$sess/session.tsv.261226-0101.333"
session "$f3" r1 r2
run_hook "$hs" "$f3" escalation
expect "t3 another session file: all its rows are posted" 'file_hit[r1 r2]'

session "$f1" n1
run_hook "$hs" "$f1" escalation
expect "t4 file emptied, 1 new row (fewer than posted): that row is posted" 'file_hit[n1]'

f4b="$sess/session.tsv.261226-0101.442"
session "$f4b" r1 r2
run_hook "$hs" "$f4b" escalation
session "$f4b" n1 n2
run_hook "$hs" "$f4b" escalation
expect "t4b file emptied, as many new rows as were posted: all of them are posted" 'file_hit[n1 n2]'

f4c="$sess/session.tsv.261226-0101.443"
session "$f4c" r1 r2
run_hook "$hs" "$f4c" escalation
session "$f4c" n1 n2 n3
run_hook "$hs" "$f4c" escalation
expect "t4c file emptied, one more new row than were posted: all of them are posted" 'file_hit[n1 n2 n3]'

f5="$sess/session.tsv.261226-0101.555"
session "$f5" r1
row r2 | head -c -1 >>"$f5"
run_hook "$hs" "$f5" escalation
expect "t5 a last line still being written is not posted" 'file_hit[r1]'
printf '\n' >>"$f5"
run_hook "$hs" "$f5" escalation
expect "t5 that line, once complete, is posted once" 'file_hit[r2]'

f6="$sess/session.tsv.261226-0101.666"
session "$f6" r1 r2
run_hook "$hs" "$f6" escalation
saved="$(cat "$tmp/state/${f6##*/}.sent" 2>/dev/null || true)"
append "$f6" r3
run_hook "$hs" "$f6" escalation CURL_FAIL_FROM=0
if [[ -n "$saved" && "$(cat "$tmp/state/${f6##*/}.sent" 2>/dev/null || true)" == "$saved" ]]; then
  pass "t6 a failed request leaves the state as it was"
else
  bad "t6 a failed request changed the state, or there is none"
fi
run_hook "$hs" "$f6" escalation
expect "t6 the next run posts the rows that failed" 'file_hit[r3]'

f6b="$sess/session.tsv.261226-0101.667"
mapfile -t many < <(seq -f 'c%04g' 0 500)
session "$f6b" "${many[@]}"
run_hook "$hs" "$f6b" escalation CURL_FAIL_FROM=1
expect "t6 501 rows, the second request fails: the first 500 are posted" "file_hit[${many[*]:0:500}]"
run_hook "$hs" "$f6b" escalation
expect "t6 the next run posts only the row whose request failed" 'file_hit[c0500]'

mkdir -m 0755 "$tmp/state7"
hook_with_state "$tmp/state7" "$tmp/hook-state7.sh"
f7="$sess/session.tsv.261226-0101.777"
session "$f7" r1 r2
run_hook "$tmp/hook-state7.sh" "$f7" escalation
run_hook "$tmp/hook-state7.sh" "$f7" escalation
if [[ "$got" == 'file_hit[r1 r2]' && -z "$(ls -A "$tmp/state7")" ]]; then
  pass "t7 a state folder others can read: every row is posted, no state is written"
else
  bad "t7 a state folder others can read (posted: ${got:-no request}; folder: $(ls -A "$tmp/state7" | tr '\n' ' '))"
fi
mkdir -m 0700 "$tmp/state7real"
ln -s "$tmp/state7real" "$tmp/state7link"
hook_with_state "$tmp/state7link" "$tmp/hook-state7l.sh"
run_hook "$tmp/hook-state7l.sh" "$f7" escalation
run_hook "$tmp/hook-state7l.sh" "$f7" escalation
if [[ "$got" == 'file_hit[r1 r2]' && -z "$(ls -A "$tmp/state7real")" ]]; then
  pass "t7 a state folder that is a symlink: every row is posted, no state is written"
else
  bad "t7 a state folder that is a symlink (posted: ${got:-no request}; folder: $(ls -A "$tmp/state7real" | tr '\n' ' '))"
fi

before8="$(ls -A "$tmp/state" 2>/dev/null || true)"
for f8 in "$sess/scan-rows.tsv" "$sess/session.tsv.bad name"; do
  session "$f8" r1 r2
  run_hook "$hs" "$f8" escalation
  run_hook "$hs" "$f8" escalation
  if [[ "$got" == 'file_hit[r1 r2]' && "$(ls -A "$tmp/state" 2>/dev/null || true)" == "$before8" ]]; then
    pass "t8 session file name '${f8##*/}': every row is posted, no state is written"
  else
    bad "t8 session file name '${f8##*/}' (posted: ${got:-no request})"
  fi
done

f9="$sess/session.tsv.261226-0101.999"
session "$f9" r1 r2 r3
mkdir -p "$tmp/run/t9a" "$tmp/run/t9b"
for d in t9a t9b; do
  printf '{"path":"/home"}' | env PATH="$tmp/bin:$PATH" LMD_SESSION_FILE="$f9" LMD_SCAN_TYPE=escalation LMD_HITS=3 \
    POSTS="$tmp/run/$d" CURL_SLEEP=1 bash "$hs" 2>>"$tmp/hook.err" &
done
wait
got="$(python3 "$tmp/posted.py" --names "$tmp/run/t9a" "$tmp/run/t9b")" || got="unreadable request"
expect "t9 two runs at once on one file: every row is posted once in all" 'r1 r2 r3'

f10="$sess/session.tsv.261226-0101.1010"
session "$f10" r1
run_hook "$hs" "$f10" escalation LMD_HITS=0
expect "t10 a run that sends a row is file_hit, whatever LMD's count" 'file_hit[r1]'
run_hook "$hs" "$f10" digest LMD_HITS=5
expect "t10 a run that sends no row is scan_completed, whatever LMD's count" 'scan_completed[]'

# State older than 30 days goes, except the current file's; nothing else does.
mkdir -p "$tmp/state"
touch -d '40 days ago' "$tmp/state/session.tsv.old.1.sent" "$tmp/state/${f10##*/}.sent" "$tmp/state/notes" \
  "$tmp/state/session.tsv.old.1.lock" "$tmp/state/${f10##*/}.lock"
touch "$tmp/state/session.tsv.new.1.sent" "$tmp/state/session.tsv.new.1.lock"
run_hook "$hs" "$f10" escalation
if [[ ! -e "$tmp/state/session.tsv.old.1.sent" && -e "$tmp/state/session.tsv.new.1.sent" && -e "$tmp/state/notes" &&
  -e "$tmp/state/${f10##*/}.sent" ]]; then
  pass "t11 old state is pruned, the current file's state and other files stay"
else
  bad "t11 old state is not pruned, or too much is: $(ls -A "$tmp/state" | tr '\n' ' ')"
fi
if [[ ! -e "$tmp/state/session.tsv.old.1.lock" && -e "$tmp/state/session.tsv.new.1.lock" && -e "$tmp/state/${f10##*/}.lock" ]]; then
  pass "t11 an old lock is pruned too, the current file's lock and newer ones stay"
else
  bad "t11 an old lock is not pruned, or too much is: $(ls -A "$tmp/state" | tr '\n' ' ')"
fi

# --- LMD's roll stamp, and one lock per session file. ---
# The roll stamp is the time of session.monitor.current next to the session
# file, as the hook stores it.
stamp_of() {
  stat -c %y "$1/session.monitor.current" | tr ' ' _
}
# wait_for FILE: wait up to 10 s for FILE to appear.
wait_for() {
  local i
  for i in $(seq 100); do
    if [[ -e "$1" ]]; then
      return 0
    fi
    sleep 0.1
  done
  return 1
}
# hold HOOK FILE NAME [VAR=value...]: start a run of HOOK on FILE in the
# background that stays in its POST for CURL_SLEEP seconds; $held is its pid,
# its requests go to $tmp/run/NAME. Returns once that run is in its POST.
hold() {
  local h=$1 f=$2 n=$3
  shift 3
  mkdir -p "$tmp/run/$n"
  printf '{"path":"/home"}' | env PATH="$tmp/bin:$PATH" LMD_SESSION_FILE="$f" LMD_SCAN_TYPE=escalation LMD_HITS=9 \
    POSTS="$tmp/run/$n" CURL_STARTED="$tmp/run/$n.started" "$@" bash "$h" 2>>"$tmp/hook.err" &
  held=$!
  wait_for "$tmp/run/$n.started"
}
# A copy of the hook that waits 1 s for the lock, not 10.
hw="$tmp/hook-wait1.sh"
sed 's/flock -w 10 9/flock -w 1 9/' "$hs" >"$hw"
if ! grep -q 'flock -w 1 9' "$hw"; then
  echo "FAIL: the hook has no 'flock -w 10 9' for the test to shorten"
  exit 1
fi
t1a='2026-12-26 01:00:00.111111111'
t2a='2026-12-26 02:00:00.222222222'

# A digest empties the file, then LMD rewrites session.monitor.current. The
# digest run may see the emptied file with the old stamp or with the new one.
for v in old new; do
  d="$tmp/roll-$v"
  mkdir -p "$d"
  touch -d "$t1a" "$d/session.monitor.current"
  f="$d/session.tsv.261226-0101.12$v"
  session "$f" r1
  run_hook "$hs" "$f" escalation
  session "$f"
  if [[ $v == new ]]; then
    touch -d "$t2a" "$d/session.monitor.current"
  fi
  run_hook "$hs" "$f" digest
  if [[ $v == old ]]; then
    touch -d "$t2a" "$d/session.monitor.current"
  fi
  append "$f" r1
  run_hook "$hs" "$f" escalation
  expect "t12 after a roll (the digest run saw the $v stamp), a row equal to one posted before is posted" 'file_hit[r1]'
done
run_hook "$hs" "$f" escalation
expect "t12 the same stamp and no new row: no request at all" ''

# The roll comes while a run is in its POST: that run saves the stamp it read
# before its copy of the file, so the next run posts the new row.
d="$tmp/roll-post"
mkdir -p "$d"
touch -d "$t1a" "$d/session.monitor.current"
s1="$(stamp_of "$d")"
f="$d/session.tsv.261226-0101.1313"
session "$f" r1
if ! hold "$hs" "$f" t13 CURL_SLEEP=2; then
  bad "t13 the run never reached its POST"
fi
session "$f"
touch -d "$t2a" "$d/session.monitor.current"
wait "$held" || true
c="" h="" s=""
read -r c h s <"$tmp/state/${f##*/}.sent" || true
if [[ "$c" == 1 && -n "$s1" && "$s" == "$s1" ]]; then
  pass "t13 the state carries the stamp read before the copy, not the one after the roll"
else
  bad "t13 the state does not carry the stamp read before the copy (state: ${c:-none} ${s:-no stamp}; want: 1 $s1)"
fi
append "$f" r1
run_hook "$hs" "$f" escalation
expect "t13 the row after that roll is posted, not skipped" 'file_hit[r1]'

# A run that waits too long for the lock: another run of the same file holds
# it, in a POST that fails, so it saves no state either.
d="$tmp/locked"
mkdir -p "$d"
touch -d "$t1a" "$d/session.monitor.current"
f="$d/session.tsv.261226-0101.1414"
session "$f" r1 r2
run_hook "$hs" "$f" escalation
saved="$(cat "$tmp/state/${f##*/}.sent" 2>/dev/null || true)"
append "$f" r3
before14="$(ls -A "$tmp/state")"
if ! hold "$hs" "$f" t14 CURL_SLEEP=5 CURL_FAIL_FROM=0; then
  bad "t14 the run holding the lock never reached its POST"
fi
# The holder copied r1-r3; this run must post from its own copy.
append "$f" r4
run_hook "$hw" "$f" escalation
expect "t14 a run that waits too long posts the rows past the state, from its own copy" 'file_hit[r3 r4]'
touch -d "$t2a" "$d/session.monitor.current"
run_hook "$hw" "$f" escalation
expect "t14 a run that waits too long after a roll posts every row" 'file_hit[r1 r2 r3 r4]'
wait "$held" || true
if [[ -n "$saved" && "$(cat "$tmp/state/${f##*/}.sent" 2>/dev/null || true)" == "$saved" && "$(ls -A "$tmp/state")" == "$before14" ]]; then
  pass "t14 the runs that wait too long leave the state as it was, and no copy behind"
else
  bad "t14 the state changed, or a copy was left (state dir: $(ls -A "$tmp/state" | tr '\n' ' '))"
fi

# A CLI scan has its own session file, and so its own lock.
d="$tmp/cli"
mkdir -p "$d"
fm="$d/session.tsv.261226-0101.1515"
fc="$d/session.tsv.261226-1200.1516"
session "$fm" m1
session "$fc" c1 c2
if ! hold "$hs" "$fm" t15 CURL_SLEEP=4; then
  bad "t15 the monitor run never reached its POST"
fi
run_hook "$hw" "$fc" cli
# Only a run that holds its own lock saves state: one that waited too long
# would post the same rows but save none.
c=""
read -r c _ <"$tmp/state/${fc##*/}.sent" 2>/dev/null || true
if [[ "$got" == 'file_hit[c1 c2]' && "$c" == 2 && -z "$(ls -A "$tmp/run/t15")" ]]; then
  pass "t15 a CLI scan posts at once while a monitor run holds its own lock"
else
  bad "t15 a CLI scan waited on the monitor's run (posted: ${got:-no request})"
fi
wait "$held" || true

# A state line from before the roll stamp has 2 fields: it is no state.
f="$sess/session.tsv.261226-0101.1616"
session "$f" r1 r2 r3
h="$({ row r1; row r2; } | sha256sum | cut -d' ' -f1)"
printf '2 %s\n' "$h" >"$tmp/state/${f##*/}.sent"
run_hook "$hs" "$f" escalation
expect "t16 a 2-field state line: every row is posted" 'file_hit[r1 r2 r3]'

# A killed run leaves its copy, temp state file or private copy behind. Those
# of other session files go after a day; the current file's files, every
# state and lock, newer leftovers and files of other names stay.
f="$sess/session.tsv.261226-0101.1717"
k="${f##*/}"
s="$tmp/state"
session "$f" r1
touch -d '2 days ago' "$s/session.tsv.old.2.snapshot" "$s/session.tsv.old.2.sent.tmp" "$s/session.tsv.old.2.Ab12Cd" \
  "$s/session.tsv.old.2.sent" "$s/session.tsv.old.2.lock" "$s/$k.Ij56Kl" "$s/notes"
touch "$s/session.tsv.new.2.snapshot" "$s/session.tsv.new.2.sent.tmp" "$s/session.tsv.new.2.Ef34Gh" "$s/$k.Mn78Op"
run_hook "$hs" "$f" escalation
left=""
lost=""
for n in session.tsv.old.2.snapshot session.tsv.old.2.sent.tmp session.tsv.old.2.Ab12Cd; do
  if [[ -e "$s/$n" ]]; then
    left="$left $n"
  fi
done
for n in session.tsv.old.2.sent session.tsv.old.2.lock session.tsv.new.2.snapshot session.tsv.new.2.sent.tmp \
  session.tsv.new.2.Ef34Gh "$k.Ij56Kl" "$k.Mn78Op" "$k.sent" "$k.lock" notes; do
  if [[ ! -e "$s/$n" ]]; then
    lost="$lost $n"
  fi
done
if [[ "$got" == 'file_hit[r1]' && -z "$left" && -z "$lost" ]]; then
  pass "t17 leftovers of other session files older than a day are pruned; states, locks, newer ones and this file's stay"
else
  bad "t17 leftovers are not pruned, or too much is (posted: ${got:-no request}; left:${left:- none}; lost:${lost:- none})"
fi

if [[ $fail -ne 0 ]]; then
  echo "--- hook stderr:"
  cat "$tmp/hook.err" 2>/dev/null || true
  exit 1
fi
echo "PASS: maldet reports only, Jabali scans skip the shared temp folders, and the hook posts each exact row once"
