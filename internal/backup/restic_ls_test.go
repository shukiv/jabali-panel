package backup

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
)

const lsHeader = `{"time":"2026-12-01T03:00:00Z","tree":"abc","paths":["/home/u1"],"hostname":"h","id":"1111aaaa","short_id":"1111aaaa","message_type":"snapshot","struct_type":"snapshot"}`

func lsOutput(lines ...string) []byte {
	return []byte(lsHeader + "\n" + strings.Join(lines, "\n") + "\n")
}

func TestLsPaths_ExactMatchAndHeaderSkipped(t *testing.T) {
	r := &fakeRunner{stdout: lsOutput(
		`{"name":"a.php","type":"file","path":"/home/u1/domains/d.test/a.php","size":12,"mode":420,"mtime":"2026-11-30T10:00:00Z","message_type":"node","struct_type":"node"}`,
		`{"name":"a.php","type":"file","path":"/home/u1/domains/d.test/deeper/home/u1/domains/d.test/a.php","size":99,"mode":420,"mtime":"2026-11-30T10:00:00Z","message_type":"node","struct_type":"node"}`,
		`{"name":"l.php","type":"symlink","path":"/home/u1/domains/d.test/l.php","size":0,"mode":134218239,"mtime":"2026-11-30T10:00:00Z","message_type":"node","struct_type":"node"}`,
		`{"name":"dir","type":"dir","path":"/home/u1/domains/d.test/dir","size":0,"mode":2147484141,"mtime":"2026-11-30T10:00:00Z","message_type":"node","struct_type":"node"}`,
		`{"name":"child.php","type":"file","path":"/home/u1/domains/d.test/dir/child.php","size":5,"mode":420,"mtime":"2026-11-30T10:00:00Z","message_type":"node","struct_type":"node"}`,
	)}
	c := newClient(t, r)
	asked := []string{
		"/home/u1/domains/d.test/a.php",
		"/home/u1/domains/d.test/l.php",
		"/home/u1/domains/d.test/dir",
		"/home/u1/domains/d.test/missing.php",
	}
	nodes, err := c.LsPaths(context.Background(), "1111aaaa", asked)
	if err != nil {
		t.Fatalf("LsPaths: %v", err)
	}
	if len(nodes) != 3 {
		t.Fatalf("want 3 nodes (the header, the deeper path, the dir's child and the missing path left out), got %d: %+v", len(nodes), nodes)
	}
	byPath := map[string]LsNode{}
	for _, n := range nodes {
		byPath[n.Path] = n
	}
	a := byPath[asked[0]]
	if a.Name != "a.php" || a.Type != "file" || a.Size != 12 || a.Mode != 420 || a.MTime.IsZero() {
		t.Errorf("file node: %+v", a)
	}
	if byPath[asked[1]].Type != "symlink" {
		t.Errorf("a symlink must be reported as one: %+v", byPath[asked[1]])
	}
	if byPath[asked[2]].Type != "dir" {
		t.Errorf("a dir must be reported as one: %+v", byPath[asked[2]])
	}
	if _, ok := byPath[asked[3]]; ok {
		t.Error("a path that is not in the snapshot must not be returned")
	}
	if len(r.calls) != 1 {
		t.Fatalf("want one restic call, got %d", len(r.calls))
	}
	want := append([]string{"ls", "--json", "1111aaaa"}, asked...)
	got := r.calls[0].args
	if !reflect.DeepEqual(got[len(got)-len(want):], want) {
		t.Errorf("argv tail = %v, want %v", got[len(got)-len(want):], want)
	}
}

func TestLsPaths_RefusesBadInput(t *testing.T) {
	c := newClient(t, &fakeRunner{})
	if _, err := c.LsPaths(context.Background(), "", []string{"/a"}); err == nil {
		t.Error("an empty snapshot id must be refused")
	}
	if _, err := c.LsPaths(context.Background(), "--help", []string{"/a"}); err == nil {
		t.Error("a snapshot id that reads as a flag must be refused")
	}
	if _, err := c.LsPaths(context.Background(), "1111aaaa", nil); err == nil {
		t.Error("no paths must be refused")
	}
	if _, err := c.LsPaths(context.Background(), "1111aaaa", []string{"relative"}); err == nil {
		t.Error("a relative path must be refused")
	}
}

func TestLsPaths_Bounded(t *testing.T) {
	// One line longer than the line bound: an error, never a silent cut.
	long := `{"name":"` + strings.Repeat("x", lsMaxLineBytes) + `"}`
	c := newClient(t, &fakeRunner{stdout: lsOutput(long)})
	if _, err := c.LsPaths(context.Background(), "1111aaaa", []string{"/a"}); err == nil {
		t.Error("an over-long line must be an error")
	}
	prev := lsMaxOutputBytes
	lsMaxOutputBytes = 64
	t.Cleanup(func() { lsMaxOutputBytes = prev })
	c = newClient(t, &fakeRunner{stdout: lsOutput(`{"name":"b","type":"file","path":"/b","size":1}`)})
	if _, err := c.LsPaths(context.Background(), "1111aaaa", []string{"/a"}); err == nil {
		t.Error("output over the total bound must be an error")
	}
}

// The real runner hands stdout to the parser as it arrives.
func TestLsPaths_RealRunnerStreams(t *testing.T) {
	dir := t.TempDir()
	bin := dir + "/restic"
	script := "#!/bin/sh\ncat <<'EOT'\n" + string(lsOutput(
		`{"name":"a.php","type":"file","path":"/home/u1/a.php","size":3,"mode":420,"mtime":"2026-11-30T10:00:00Z","struct_type":"node"}`,
	)) + "EOT\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	c := New(ResticConfig{Repo: "/r", PasswordFile: "/p", Bin: bin})
	nodes, err := c.LsPaths(context.Background(), "1111aaaa", []string{"/home/u1/a.php"})
	if err != nil || len(nodes) != 1 || nodes[0].Size != 3 {
		t.Fatalf("nodes=%+v err=%v", nodes, err)
	}
}
