package agentwire

// Background worker verbs (GH #2878). panel-api builds these params and the
// agent decodes into the same types, so the two sides cannot drift.

// WorkerApplyParams is worker.apply's input. Env values are secrets: never
// log these params or echo a value in an error.
type WorkerApplyParams struct {
	JobID             string            `json:"job_id"`
	Username          string            `json:"username"`
	Argv              []string          `json:"argv"`
	Env               map[string]string `json:"env"`
	Workdir           string            `json:"workdir"`
	Restart           string            `json:"restart"`
	RestartSec        int               `json:"restart_sec"`
	MemoryMaxMB       *int              `json:"memory_max_mb"`
	CPUQuotaPct       *int              `json:"cpu_quota_pct"`
	Enabled           bool              `json:"enabled"`
	AllowShellScripts bool              `json:"allow_shell_scripts"`
}

// WorkerJobParams is the input of worker.remove and worker.restart.
type WorkerJobParams struct {
	JobID    string `json:"job_id"`
	Username string `json:"username"`
}

// WorkerUserParams is the input of worker.status.
type WorkerUserParams struct {
	Username string `json:"username"`
}

// WorkerListParams is worker.list's input: one account's units, or with All
// every worker unit on the host (Username is then ignored).
type WorkerListParams struct {
	Username string `json:"username"`
	All      bool   `json:"all,omitempty"`
}

// WorkerUnit is one entry of worker.list's all-units answer: a worker unit
// and the account its unit file names in User=.
type WorkerUnit struct {
	JobID    string `json:"job_id"`
	Username string `json:"username"`
}

// WorkerLogsParams is worker.logs's input.
type WorkerLogsParams struct {
	JobID    string `json:"job_id"`
	Username string `json:"username"`
	Lines    int    `json:"lines"`
}
