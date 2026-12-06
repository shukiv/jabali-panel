package nodeversions

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// listJSON is what the agent's node.runtime.list answers (its
// nodeRuntimeListResponse; TestNodeRuntimeList_WireShape pins the same keys
// on the agent's side).
const listJSON = `{"arch":"x64","majors":[{"major":"22","system":true,"installed":true,"version":"22.21.0"},{"major":"24","installed":true,"version":"24.23.0","versions":["24.22.0","24.23.0"]},{"major":"26","installed":false,"last_error":"boom","last_error_at":"2026-12-06T00:00:00Z"}],"op_state":"inactive","op_result":"success"}`

type fakeAgent struct {
	raw   string
	err   error
	calls int
}

func (f *fakeAgent) Call(context.Context, string, any) (json.RawMessage, error) {
	f.calls++
	return json.RawMessage(f.raw), f.err
}

func TestCheck(t *testing.T) {
	ag := &fakeAgent{raw: listJSON}
	if err := Check(context.Background(), ag, "22"); err != nil || ag.calls != 0 {
		t.Fatalf("22: %v (calls %d); it needs no agent", err, ag.calls)
	}
	if err := Check(context.Background(), ag, "20"); !errors.Is(err, ErrNotAllowed) || ag.calls != 0 {
		t.Fatalf("20: %v", err)
	}
	if err := Check(context.Background(), ag, "24"); err != nil {
		t.Fatalf("24 is installed: %v", err)
	}
	if err := Check(context.Background(), ag, "26"); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("26 is not installed: %v", err)
	}
	// Fail closed: an agent that can't answer lets only 22 through.
	down := &fakeAgent{err: errors.New("agent down")}
	if err := Check(context.Background(), down, "24"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("agent down: %v", err)
	}
	if err := Check(context.Background(), nil, "24"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no agent: %v", err)
	}
}

func TestInstalledAndFetch(t *testing.T) {
	got, err := Installed(context.Background(), &fakeAgent{raw: listJSON})
	if err != nil || len(got) != 2 || got[0] != "22" || got[1] != "24" {
		t.Fatalf("installed = %v, %v", got, err)
	}
	l, err := Fetch(context.Background(), &fakeAgent{raw: listJSON})
	if err != nil || l.Majors[2].LastError != "boom" || l.OpState != "inactive" || len(l.Majors[1].Versions) != 2 {
		t.Fatalf("fetch = %+v, %v", l, err)
	}
	if got, err := Installed(context.Background(), &fakeAgent{err: errors.New("x")}); err == nil || len(got) != 1 || got[0] != "22" {
		t.Fatalf("on an error: %v, %v", got, err)
	}
}
