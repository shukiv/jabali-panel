package commands

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"syscall"
	"time"
)

// scopedClientPath is the whole environment a scoped database client gets,
// next to its password variable. Nothing of the agent's own environment
// reaches a process that runs tenant text.
const scopedClientPath = "PATH=/usr/sbin:/usr/bin:/sbin:/bin"

// scopedGroupKill sends SIGKILL to a process group (a negative pgid). Tests
// replace it to see the call.
var scopedGroupKill = func(pgid int) error { return syscall.Kill(pgid, syscall.SIGKILL) }

// scopedClientCmd prepares a database client that reads tenant-supplied text:
//   - the environment is exactly PATH plus the one password variable;
//   - the client leads its own process group, and the kernel kills it if the
//     agent dies (Pdeathsig), so nothing it starts outlives the load;
//   - base carries the unprivileged Credential.
//
// Run the command, then call scopedClientDone on it.
func scopedClientCmd(ctx context.Context, base *syscall.SysProcAttr, pwVar, pwd, name string, args ...string) *exec.Cmd {
	cmd := execCommandContext(ctx, name, args...)
	attr := syscall.SysProcAttr{}
	if base != nil {
		attr = *base
	}
	attr.Setpgid = true
	attr.Pdeathsig = syscall.SIGKILL
	cmd.SysProcAttr = &attr
	cmd.Env = []string{scopedClientPath, pwVar + "=" + pwd}
	// A leftover child that keeps the output pipe open must not hold the
	// load's Wait forever.
	cmd.WaitDelay = 10 * time.Second
	return cmd
}

// scopedClientDone kills whatever the client left in its process group. Call
// it after the client returned, on success, failure and cancel alike.
func scopedClientDone(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if err := scopedGroupKill(-cmd.Process.Pid); err != nil && !errors.Is(err, syscall.ESRCH) {
		// Nothing more to do: the group is gone or not ours to signal.
		return
	}
}

// lockForkThread pins the calling goroutine to its OS thread until the
// returned func runs. Pdeathsig fires when the OS thread that forked the
// child exits, not when the agent exits, and the Go runtime ends a thread
// when a goroutine exits while locked to it, but also may retire idle threads
// at other times. Holding the lock from Start to Wait keeps the forking thread
// alive for the whole life of the client.
func lockForkThread() func() {
	runtime.LockOSThread()
	return runtime.UnlockOSThread
}
