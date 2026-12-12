package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/fsperm"
)

// rsyncReceiverAs is what makes the receiving side of rsyncIntoHome run as
// the account uid:gid. A var so tests, which can't switch users, can leave
// it out and run the rest as the test user.
var rsyncReceiverAs = func(uid, gid int) []string {
	return []string{fmt.Sprintf("--remote-option=--copy-as=%d:%d", uid, gid)}
}

// rsyncIntoHome returns the rsync that copies src into dst, a directory in an
// account's home, with flags. Only the sending side runs as root, so it can
// read the staged files. The receiving side, which creates, replaces,
// changes and deletes everything under dst, runs as the account (uid:gid),
// so it writes only what the account itself can write. dst must be the
// account's to write (readyForAccountCopy).
//
// rsync starts its receiving side through --rsh, here env as root, and the
// "host" before dst's colon is the program env runs: env again, which runs
// rsync --server. --copy-as reaches that side only (--remote-option) and
// switches it to the account before it opens dst, in the same process (no
// new exec). --protect-args passes dst over the connection, not through a
// shell.
//
// The copy is bounded (accountCopyBounds): --timeout ends it when no data
// moves either way for 10 minutes. Run it with CombinedOutput and explain a
// failure with copyStopped.
func rsyncIntoHome(ctx context.Context, uid, gid int, flags []string, src, dst string) *exec.Cmd {
	args := append(append([]string{}, flags...), accountCopyTimeout, "--protect-args", "--rsh=env")
	args = append(args, rsyncReceiverAs(uid, gid)...)
	args = append(args, src, "env:"+dst)
	return accountCopyBounds(execCommandContext(ctx, "rsync", args...))
}

// accountCopyTimeout ends an rsync that moves no data either way for 10
// minutes (rsync exit 30). The side that keeps running still sends
// keep-alives, so a copy whose receiving side alone stops is ended by the
// request's deadline instead.
const accountCopyTimeout = "--timeout=600"

// accountCopyBounds sets up an rsync whose receiving side runs as the
// account. That side can outlive a killed rsync and keep its output open, so
// Wait stops waiting for the output 10 seconds after rsync ends. LC_ALL=C
// keeps rsync's error text in English, which copyStopped reads.
func accountCopyBounds(cmd *exec.Cmd) *exec.Cmd {
	cmd.WaitDelay = 10 * time.Second
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	return cmd
}

// copyStopped says, in plain words for the admin, why a copy into an
// account's home stopped: the account's disk quota, or a copy that stopped
// responding (rsync's --timeout, or the request's deadline). "" for any other
// failure. what names the operation ("restore", "import"), done the files it
// leaves ("restored", "copied"). Running it again is safe: rsync skips the
// files already there and copies the rest.
func copyStopped(ctx context.Context, err error, out []byte, what, done string) string {
	if err == nil {
		return ""
	}
	var exit *exec.ExitError
	switch {
	case bytes.Contains(out, []byte("Disk quota exceeded")):
		return fmt.Sprintf("The %s stopped because the account reached its disk quota. "+
			"Raise the account's disk quota or free some space, then run the %s again; files already %s are kept.",
			what, what, done)
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.As(err, &exit) && exit.ExitCode() == 30:
		return fmt.Sprintf("The %s stopped because the copy stopped responding. "+
			"Run the %s again; files already %s are kept.", what, what, done)
	}
	return ""
}

// readyForAccountCopy makes dir, in the account's home anchor, the account's
// to write before rsyncIntoHome copies into it. A missing home is created
// (its parent is root's). dir and everything under it get owner uid, walked
// by file descriptor (fsperm.ChownTree); groups and modes stay. An SFTP-only
// home is root's, and the copy replaces whatever is in the tree; the chown
// pass after the copy makes all of it the account's anyway.
func readyForAccountCopy(anchor, dir string, uid, gid int) error {
	anchor, dir = filepath.Clean(anchor), filepath.Clean(dir)
	if dir == anchor {
		if _, err := os.Lstat(anchor); errors.Is(err, fs.ErrNotExist) {
			if err := os.Mkdir(anchor, 0o700); err != nil {
				return fmt.Errorf("mkdir %s: %w", anchor, err)
			}
			if err := os.Lchown(anchor, uid, gid); err != nil {
				return fmt.Errorf("chown %s: %w", anchor, err)
			}
		}
	}
	if err := fsperm.ChownTree(anchor, dir, uid, -1); err != nil {
		return fmt.Errorf("give %s to the account: %w", dir, err)
	}
	return nil
}
