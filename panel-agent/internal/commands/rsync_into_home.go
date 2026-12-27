package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/fsperm"
)

// rsyncReceiverAs is what makes the receiving side of rsyncIntoHome run as
// the account uid:gid. A var so tests, which can't switch users, can leave
// it out and run the rest as the test user.
var rsyncReceiverAs = func(uid, gid int) []string {
	return []string{fmt.Sprintf("--remote-option=--copy-as=%d:%d", uid, gid)}
}

// rsyncIntoHome copies src into dst, a directory in an account's home, with
// flags, and returns rsync's combined output. Only the sending side runs as
// root, so it can read the staged files. The receiving side, which creates,
// replaces, changes and deletes everything under dst, runs as the account
// (uid:gid), so it writes only what the account itself can write. dst must
// be the account's to write (readyForAccountCopy).
//
// rsync starts its receiving side through --rsh, here env as root, and the
// "host" before dst's colon is the program env runs: env again, which runs
// rsync --server. --copy-as reaches that side only (--remote-option) and
// switches it to the account before it opens dst, in the same process (no
// new exec). --protect-args passes dst over the connection, not through a
// shell.
//
// The copy is bounded (runAccountCopy). Explain a failure with copyStopped.
func rsyncIntoHome(ctx context.Context, uid, gid int, flags []string, src, dst string) ([]byte, error) {
	return rsyncIntoHomeWithSource(ctx, uid, gid, flags, src, dst, nil)
}

// rsyncIntoHomeFromDir copies from a staged source directory held open from
// its staging scope. The local sending side reads through this held directory
// by descriptor, rather than resolving the staging path again.
func rsyncIntoHomeFromDir(ctx context.Context, uid, gid int, flags []string, srcDir *os.File, dst string) ([]byte, error) {
	if srcDir == nil {
		return nil, errors.New("staged source directory is nil")
	}
	return rsyncIntoHomeWithSource(ctx, uid, gid, flags, "/proc/self/fd/3/", dst, srcDir)
}

func rsyncIntoHomeWithSource(ctx context.Context, uid, gid int, flags []string, src, dst string, srcDir *os.File) ([]byte, error) {
	args := append(append([]string{}, flags...), accountCopyTimeout, "--protect-args", "--rsh=env")
	args = append(args, rsyncReceiverAs(uid, gid)...)
	args = append(args, src, "env:"+dst)
	return runAccountCopy(ctx, func(ctx context.Context) *exec.Cmd {
		cmd := execCommandContext(ctx, "rsync", args...)
		if srcDir != nil {
			cmd.ExtraFiles = []*os.File{srcDir}
		}
		return cmd
	})
}

// accountCopyTimeout ends an rsync that moves no data either way for 10
// minutes (rsync exit 30).
const accountCopyTimeout = "--timeout=600"

// errCopyStalled ends a copy whose processes have been stopped for
// stopWatchLimit in all.
var errCopyStalled = errors.New("the copy was stopped for too long")

// The stop watch: every stopWatchTick, root looks at the copy's processes in
// stopWatchProc. Vars so tests can use a fake process table and short times.
var (
	stopWatchProc  = "/proc"
	stopWatchTick  = 5 * time.Second
	stopWatchLimit = 10 * time.Minute
)

// runAccountCopy runs the rsync mk builds on the context it is given, an
// rsync with a side that runs as the account, and returns its combined
// output. Bounds, besides ctx:
//   - stop watch: every stopWatchTick, while the rsync it started or any
//     process under it is stopped (state T or t), the stopped time grows by
//     a tick. At stopWatchLimit the copy is cancelled and the error wraps
//     errCopyStalled. No process is ever signalled by pid: the copy's
//     context ends it.
//   - Wait stops waiting for the output 10 seconds after rsync ends: a side
//     that outlives it can keep the output open.
//   - LC_ALL=C keeps rsync's error text in English, which copyStopped reads.
func runAccountCopy(ctx context.Context, mk func(context.Context) *exec.Cmd) ([]byte, error) {
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := mk(cctx)
	cmd.WaitDelay = 10 * time.Second
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	w := &stopWatch{proc: stopWatchProc, pid: cmd.Process.Pid, tick: stopWatchTick, limit: stopWatchLimit}
	quit, fired := make(chan struct{}), make(chan bool, 1)
	go func() {
		t := time.NewTicker(w.tick)
		defer t.Stop()
		for {
			select {
			case <-quit:
				fired <- false
				return
			case <-t.C:
				if w.observe() {
					cancel()
					fired <- true
					return
				}
			}
		}
	}()
	err := cmd.Wait()
	close(quit)
	if <-fired && err != nil {
		err = fmt.Errorf("%w (%v)", errCopyStalled, err)
	}
	return out.Bytes(), err
}

// stopWatch adds up how long the process pid, or any process under it, has
// been seen stopped, a tick per look.
type stopWatch struct {
	proc        string
	pid         int
	tick, limit time.Duration
	stopped     time.Duration
}

// observe looks once and reports whether the stopped time reached the limit.
func (w *stopWatch) observe() bool {
	if stoppedUnder(w.proc, w.pid) {
		w.stopped += w.tick
	}
	return w.stopped >= w.limit
}

// stoppedUnder reports whether pid, or a process descended from it, is
// stopped: state T (by a signal) or t (by a tracer) in proc/<pid>/stat.
// Descent is by the ppid field of every stat file, so it needs nothing but
// the stat files. D (waiting on disk I/O) is normal and doesn't count.
func stoppedUnder(proc string, pid int) bool {
	entries, err := os.ReadDir(proc)
	if err != nil {
		return false
	}
	type procStat struct {
		ppid  int
		state byte
	}
	all := make(map[int]procStat, len(entries))
	for _, e := range entries {
		n, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(proc, e.Name(), "stat"))
		if err != nil {
			continue // gone
		}
		// "pid (comm) state ppid ...": comm may hold spaces and parentheses.
		i := bytes.LastIndexByte(b, ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(string(b[i+1:]))
		if len(f) < 2 || len(f[0]) != 1 {
			continue
		}
		ppid, err := strconv.Atoi(f[1])
		if err != nil {
			continue
		}
		all[n] = procStat{ppid: ppid, state: f[0][0]}
	}
	children := make(map[int][]int, len(all))
	for n, p := range all {
		children[p.ppid] = append(children[p.ppid], n)
	}
	seen := map[int]bool{pid: true}
	for queue := []int{pid}; len(queue) > 0; queue = queue[1:] {
		n := queue[0]
		if p, ok := all[n]; ok && (p.state == 'T' || p.state == 't') {
			return true
		}
		for _, c := range children[n] {
			if !seen[c] {
				seen[c] = true
				queue = append(queue, c)
			}
		}
	}
	return false
}

// copyStopped says, in plain words for the admin, why a copy into an
// account's home stopped: the account's disk quota, or a copy that stopped
// responding (rsync's --timeout, the stop watch, or the request's deadline).
// "" for any other failure. what names the operation ("restore", "import"),
// done the files it leaves ("restored", "copied"). Running it again is safe:
// rsync skips the files already there and copies the rest.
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
	case errors.Is(err, errCopyStalled), errors.Is(ctx.Err(), context.DeadlineExceeded),
		errors.As(err, &exit) && exit.ExitCode() == 30:
		return fmt.Sprintf("The %s stopped because the copy stopped responding. "+
			"Run the %s again; files already %s are kept.", what, what, done)
	}
	return ""
}

// readyForAccountCopy makes dir, in the account's home anchor, the account's
// to write before rsyncIntoHome copies into it. A missing home is created
// by file descriptor in its parent, root's. dir and everything under it get
// owner uid, walked by file descriptor (fsperm.ChownTree); groups and modes
// stay. An SFTP-only
// home is root's, and the copy replaces whatever is in the tree; the chown
// pass after the copy makes all of it the account's anyway.
func readyForAccountCopy(anchor, dir string, uid, gid int) error {
	anchor, dir = filepath.Clean(anchor), filepath.Clean(dir)
	if dir == anchor {
		// Opened, or made the account's when missing, by file descriptor
		// in the home's parent (root's), never by path.
		parent, err := filepath.EvalSymlinks(filepath.Dir(anchor))
		if err != nil {
			return fmt.Errorf("folder of %s: %w", anchor, err)
		}
		f, err := fsperm.OpenDirUnder(parent, filepath.Join(parent, filepath.Base(anchor)), 0o700, uid, gid)
		if err != nil {
			return fmt.Errorf("home %s: %w", anchor, err)
		}
		f.Close()
	}
	if err := fsperm.ChownTree(anchor, dir, uid, -1); err != nil {
		return fmt.Errorf("give %s to the account: %w", dir, err)
	}
	return nil
}
