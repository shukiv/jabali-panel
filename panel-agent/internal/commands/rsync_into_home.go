package commands

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"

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
// changes and deletes everything under dst, runs as the account (uid:gid):
// a directory in the home that the account swaps for a link, at any time,
// then leads only where the account could write anyway. dst must be the
// account's to write (readyForAccountCopy).
//
// rsync starts its receiving side through --rsh, here env as root, and the
// "host" before dst's colon is the program env runs: env again, which runs
// rsync --server. --copy-as reaches that side only (--remote-option) and
// switches it to the account before it opens dst; it switches without a new
// exec, so the account can't attach to it. --protect-args passes dst over
// the connection, not through a shell.
func rsyncIntoHome(ctx context.Context, uid, gid int, flags []string, src, dst string) *exec.Cmd {
	args := append(append([]string{}, flags...), "--protect-args", "--rsh=env")
	args = append(args, rsyncReceiverAs(uid, gid)...)
	args = append(args, src, "env:"+dst)
	return execCommandContext(ctx, "rsync", args...)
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
