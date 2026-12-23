package agentwire

import (
	"encoding/json"
	"reflect"
	"sort"
	"testing"
)

// The agent decodes worker.apply with this struct; a renamed or dropped key
// would make it silently ignore a field, so the key list is pinned.
func TestWorkerApplyParamsKeys(t *testing.T) {
	b, err := json.Marshal(WorkerApplyParams{})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(m))
	for k := range m {
		got = append(got, k)
	}
	sort.Strings(got)
	want := []string{"allow_shell_scripts", "argv", "cpu_quota_pct", "enabled", "env", "job_id",
		"memory_max_mb", "restart", "restart_sec", "username", "workdir"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("worker.apply keys = %v, want %v", got, want)
	}
}
