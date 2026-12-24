package backup

import (
	"context"
	"strings"
	"testing"
)

func TestSnapshotByID(t *testing.T) {
	r := &fakeRunner{stdout: []byte(`[{"id":"abcdef0123456789","paths":["/home/u"],"tags":["stage=home"]}]`)}
	c := newClient(t, r)
	s, err := c.SnapshotByID(context.Background(), "abcdef01")
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != "abcdef0123456789" || len(s.Paths) != 1 || s.Paths[0] != "/home/u" {
		t.Fatalf("bad snapshot: %+v", s)
	}
	got := strings.Join(r.calls[0].args, " ")
	if !strings.HasSuffix(got, "snapshots --json abcdef01") {
		t.Fatalf("args: %s", got)
	}
}

func TestSnapshotByID_Refuses(t *testing.T) {
	for _, id := range []string{"", "abc", "ABCDEF01", "abcdef0g", "abcdef0", "abcdef0z1", "--help", strings.Repeat("a", 65)} {
		r := &fakeRunner{stdout: []byte(`[]`)}
		if _, err := newClient(t, r).SnapshotByID(context.Background(), id); err == nil {
			t.Errorf("id %q accepted", id)
		}
		if len(r.calls) != 0 {
			t.Errorf("id %q reached restic", id)
		}
	}
	for _, out := range []string{`[]`, `null`, `[{"id":"a"},{"id":"b"}]`, `junk`} {
		r := &fakeRunner{stdout: []byte(out)}
		if _, err := newClient(t, r).SnapshotByID(context.Background(), "abcdef01"); err == nil {
			t.Errorf("output %q accepted", out)
		}
	}
}
