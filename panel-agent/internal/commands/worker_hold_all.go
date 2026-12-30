package commands

// Suspending an account stops all its background workers at once: one
// disable, one non-blocking stop and, for what is still running after a grace
// period, one SIGKILL, each a single systemctl call for the whole list, so the
// time does not grow with the number of workers.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// holdAllGrace is how long a worker gets to exit after its stop job is
// queued; holdAllKillWait is how long systemd gets to reap the killed ones;
// holdAllPoll is the gap between two state checks. Vars for tests.
var (
	holdAllGrace    = 10 * time.Second
	holdAllKillWait = 2 * time.Second
	holdAllPoll     = 250 * time.Millisecond
)

// holdAllErrMax bounds the error text: counts and a short reason, never a
// unit name, an id or systemctl's output.
const holdAllErrMax = 512

type workerHoldAllResponse struct {
	Units  int `json:"units"`
	Killed int `json:"killed"`
}

// countWorkerUnitFiles counts the regular jabali-worker-<ULID>.service files
// of every account, readable or not.
func countWorkerUnitFiles() int {
	entries, err := os.ReadDir(systemdRoot())
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		id, ok := strings.CutPrefix(e.Name(), workerUnitPrefix)
		if !ok {
			continue
		}
		if id, ok = strings.CutSuffix(id, ".service"); ok && ulidRE.MatchString(id) && e.Type().IsRegular() {
			n++
		}
	}
	return n
}

// workerRunning runs one `systemctl is-active` on units and returns those not
// stopped. is-active exits non-zero whenever a unit is not active, so only
// stdout counts: one line per unit, in argv order. Only "inactive" and
// "failed" are stopped; every other state, a missing line or output that does
// not match the unit count makes the unit (all of them, for a count
// mismatch) count as running.
func workerRunning(ctx context.Context, units []string) []string {
	out, _ := execCommandContext(ctx, "systemctl", append([]string{"is-active"}, units...)...).Output()
	var lines []string
	if s := strings.TrimRight(string(out), "\n"); s != "" {
		lines = strings.Split(s, "\n")
	}
	if len(lines) != len(units) {
		return units
	}
	var running []string
	for i, l := range lines {
		if s := strings.TrimSpace(l); s != "inactive" && s != "failed" {
			running = append(running, units[i])
		}
	}
	return running
}

// waitStopped checks the units until all are stopped or d has passed, and
// returns the ones still running.
func waitStopped(ctx context.Context, units []string, d time.Duration) []string {
	deadline := time.Now().Add(d)
	running := workerRunning(ctx, units)
	for len(running) > 0 && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return running
		case <-time.After(holdAllPoll):
			running = workerRunning(ctx, units)
		}
	}
	return running
}

func workerHoldAllHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p agentwire.WorkerUserParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, workerInvalid(fmt.Sprintf("failed to parse params: %v", err))
	}
	if _, err := workerAccount(p.Username); err != nil {
		return nil, err
	}

	// A unit file that cannot be read is never put in argv: its User= is
	// unknown, so it may belong to another account.
	unreadable := 0
	ids, err := listWorkerJobIDsStrict(p.Username, true)
	if err != nil {
		if ids, err = listWorkerJobIDsStrict(p.Username, false); err != nil {
			return nil, workerInternal("list units failed")
		}
		all, _ := scanWorkerUnits(false)
		if unreadable = countWorkerUnitFiles() - len(all); unreadable < 1 {
			unreadable = 1
		}
	}
	// Patterns are legal in systemctl's argv, so only names built here from a
	// ULID reach it.
	units := make([]string, 0, len(ids))
	skipped := 0
	for _, id := range ids {
		if !ulidRE.MatchString(id) {
			skipped++
			continue
		}
		units = append(units, workerUnitName(id))
	}
	var problems []string
	if unreadable > 0 {
		problems = append(problems, fmt.Sprintf("%d unit files unreadable", unreadable))
	}
	if skipped > 0 {
		problems = append(problems, fmt.Sprintf("%d unit names skipped", skipped))
	}
	fail := func() error {
		msg := strings.Join(problems, "; ")
		if len(msg) > holdAllErrMax {
			msg = msg[:holdAllErrMax]
		}
		return workerInternal("%s", msg)
	}
	if len(units) == 0 {
		if len(problems) > 0 {
			return nil, fail()
		}
		return &workerHoldAllResponse{}, nil
	}

	if err := execCommandContext(ctx, "systemctl", append([]string{"disable"}, units...)...).Run(); err != nil {
		problems = append(problems, "disable failed")
	}
	// The stop job is queued before any kill: systemd does not restart a unit
	// that a stop job is stopping, but it would restart one that is only killed.
	if err := execCommandContext(ctx, "systemctl", append([]string{"stop", "--no-block"}, units...)...).Run(); err != nil {
		problems = append(problems, "stop failed")
	}

	running := waitStopped(ctx, units, holdAllGrace)
	killed := len(running)
	if killed > 0 {
		// The result is not read: the check below says what is still running.
		_ = execCommandContext(ctx, "systemctl", append([]string{"kill", "--kill-whom=all", "--signal=SIGKILL"}, running...)...).Run()
	}
	// A killed unit shows as deactivating until systemd has reaped it.
	if left := waitStopped(ctx, units, holdAllKillWait); len(left) > 0 {
		problems = append(problems, fmt.Sprintf("%d of %d units still running", len(left), len(units)))
	}
	if len(problems) > 0 {
		return nil, fail()
	}
	return &workerHoldAllResponse{Units: len(units), Killed: killed}, nil
}

func init() {
	Default.Register("worker.hold_all", workerHoldAllHandler)
}
