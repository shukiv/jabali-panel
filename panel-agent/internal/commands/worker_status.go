package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

type workerStatus struct {
	JobID                string `json:"job_id"`
	ActiveState          string `json:"active_state"`
	SubState             string `json:"sub_state"`
	Result               string `json:"result"`
	NRestarts            int    `json:"n_restarts"`
	ExecMainStatus       int    `json:"exec_main_status"`
	MemoryCurrent        uint64 `json:"memory_current"`
	ActiveEnterTimestamp string `json:"active_enter_timestamp"`
}

type workerStatusResponse struct {
	Workers []workerStatus `json:"workers"`
}

var workerStatusProps = []string{"Id", "ActiveState", "SubState", "Result", "NRestarts", "ExecMainStatus", "MemoryCurrent", "ActiveEnterTimestamp"}

// workerStatusHandler reports every worker of an account from one
// `systemctl show` of all its units.
func workerStatusHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p agentwire.WorkerUserParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, workerInvalid(fmt.Sprintf("failed to parse params: %v", err))
	}
	if _, err := workerAccount(p.Username); err != nil {
		return nil, err
	}
	ids, err := listWorkerJobIDs(p.Username)
	if err != nil {
		return nil, workerInternal("list units: %v", err)
	}
	out := workerStatusResponse{Workers: []workerStatus{}}
	// A bare `systemctl show` would describe the manager itself.
	if len(ids) == 0 {
		return &out, nil
	}
	args := []string{"show"}
	for _, id := range ids {
		args = append(args, workerUnitName(id))
	}
	args = append(args, "--no-pager")
	for _, prop := range workerStatusProps {
		args = append(args, "-p", prop)
	}
	cmd := execCommandContext(ctx, "systemctl", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, workerInternal("systemctl show: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	byUnit := parseWorkerShow(stdout.String())
	for _, id := range ids {
		props := byUnit[workerUnitName(id)]
		out.Workers = append(out.Workers, workerStatus{
			JobID:                id,
			ActiveState:          props["ActiveState"],
			SubState:             props["SubState"],
			Result:               props["Result"],
			NRestarts:            atoiOr0(props["NRestarts"]),
			ExecMainStatus:       atoiOr0(props["ExecMainStatus"]),
			MemoryCurrent:        workerMemory(props["MemoryCurrent"]),
			ActiveEnterTimestamp: workerTimestamp(props["ActiveEnterTimestamp"]),
		})
	}
	return &out, nil
}

// parseWorkerShow splits `systemctl show` output for several units (blocks
// separated by a blank line) into each unit's properties, keyed by its Id.
func parseWorkerShow(s string) map[string]map[string]string {
	out := map[string]map[string]string{}
	block := map[string]string{}
	flush := func() {
		if id := block["Id"]; id != "" {
			out[id] = block
		}
		block = map[string]string{}
	}
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		if eq := strings.IndexByte(line, '='); eq > 0 {
			block[line[:eq]] = strings.TrimSpace(line[eq+1:])
		}
	}
	flush()
	return out
}

func atoiOr0(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// workerMemory is MemoryCurrent in bytes; 0 when systemd has none ("[not
// set]", or the all-ones "infinity").
func workerMemory(s string) uint64 {
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil || n == math.MaxUint64 {
		return 0
	}
	return n
}

// workerTimestamp turns systemd's "Mon 2006-01-02 15:04:05 MST" into RFC3339
// UTC; "" when there is none.
func workerTimestamp(s string) string {
	t, err := time.Parse("Mon 2006-01-02 15:04:05 MST", s)
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func init() {
	Default.Register("worker.status", workerStatusHandler)
}
