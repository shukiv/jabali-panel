package commands

import (
	"context"
	"testing"
)

// GH #184: agent-run tenant commands (wp-cli's `#!/usr/bin/env php` included)
// must resolve php through the user's pinned CLI PHP, like the SSH shell and cron.
func TestBuildSystemdRunCmd_PathLeadsWithUserCLIPHPDir(t *testing.T) {
	const want = "--setenv=PATH=/home/alice/.jabali/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	cmd := buildSystemdRunCmd(context.Background(), "alice", "wp", "--info")
	n := 0
	for _, a := range cmd.Args {
		if len(a) > 14 && a[:14] == "--setenv=PATH=" {
			n++
			if a != want {
				t.Errorf("PATH setenv = %q, want %q", a, want)
			}
		}
	}
	if n != 1 {
		t.Fatalf("got %d PATH setenv flags, want 1: %q", n, cmd.Args)
	}
}
