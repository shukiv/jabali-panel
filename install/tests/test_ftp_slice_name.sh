#!/bin/bash
# The FTP session hook runs under /bin/sh: its slice-name lines must work in a
# POSIX shell and escape "-" the way agentwire.UserSliceName does.
set -u
helper="install/ftp/jabali-ftp-session-cgroup"
lines=$(grep -E '^(esc|slice)=' "$helper")
fail=0
check() {
	got=$(sh -c "tenant='$1'; $lines; printf '%s' \"\$slice\"")
	if [ "$got" != "$2" ]; then echo "FAIL: $1 -> $got (want $2)"; fail=1; fi
}
check bob 'jabali-user-bob.slice'
check a-b 'jabali-user-a\x2db.slice'
check a--b- 'jabali-user-a\x2d\x2db\x2d.slice'
[ "$fail" = 0 ] && echo "PASS: ftp slice names"
exit "$fail"
