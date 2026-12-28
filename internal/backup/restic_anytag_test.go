package backup

import (
	"context"
	"strings"
	"testing"
)

// With no tag, `restic snapshots` lists every snapshot, and the delete path
// forgets and prunes what SnapshotsAnyTag returns, so an empty list must never
// reach restic (GH #2998).
func TestSnapshotsAnyTag_NoTagsIsAnErrorAndRunsNoRestic(t *testing.T) {
	for _, tags := range [][]Tag{nil, {}} {
		r := &fakeRunner{stdout: []byte(`[{"id":"aaaa"}]`)}
		c := newClient(t, r)
		snaps, err := c.SnapshotsAnyTag(context.Background(), tags)
		if err == nil || snaps != nil {
			t.Fatalf("tags %v: want an error and no snapshots, got %v, %v", tags, snaps, err)
		}
		if len(r.calls) != 0 {
			t.Fatalf("tags %v: restic must not run, got %v", tags, r.calls)
		}
	}
}

func TestSnapshotsAnyTag_OneTagFlagPerTag(t *testing.T) {
	r := &fakeRunner{stdout: []byte(`[]`)}
	c := newClient(t, r)
	if _, err := c.SnapshotsAnyTag(context.Background(), []Tag{"job-id:A", "job-id:B"}); err != nil {
		t.Fatalf("SnapshotsAnyTag: %v", err)
	}
	if len(r.calls) != 1 {
		t.Fatalf("want one restic call, got %d", len(r.calls))
	}
	if got := strings.Join(r.calls[0].args, " "); !strings.Contains(got, "snapshots --json --tag job-id:A --tag job-id:B") {
		t.Fatalf("args: %s", got)
	}
}
