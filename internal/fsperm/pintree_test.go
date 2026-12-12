package fsperm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestPinTreeBatchesFiltersAndClosesDescriptors(t *testing.T) {
	root := pinTreeFixture(t)
	rootFile := openPinTreeRoot(t, root)
	defer rootFile.Close()

	want := []string{".", "nested", "nested/deep", "nested/deep/exec", "nested/plain", "nested/setgid", "acl"}
	// Directory iteration order is filesystem-defined, so check the root first
	// and compare the remaining set independently.
	got := collectPinnedPaths(t, rootFile, 32, func(uint32) bool { return true })
	if len(got) == 0 || got[0] != "." {
		t.Fatalf("root was not the first entry: %v", got)
	}
	if !reflect.DeepEqual(sorted(got[1:]), sorted(want[1:])) {
		t.Fatalf("pinned paths = %v, want %v", got, want)
	}
	if got := collectPinnedPaths(t, rootFile, 32, func(uint32) bool { return false }); len(got) != 0 {
		t.Fatalf("keep=false returned entries: %v", got)
	}
	batched := collectPinnedPaths(t, rootFile, 2, func(uint32) bool { return true })
	if !reflect.DeepEqual(sorted(batched), sorted(want)) {
		t.Fatalf("batched paths = %v, want %v", batched, want)
	}
	batches := 0
	if err := PinTree(context.Background(), rootFile, func(uint32) bool { return true }, 2, func([]PinnedEntry) error {
		batches++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if batches < 2 {
		t.Fatalf("batch size 2 produced %d batches", batches)
	}

	before := countOpenFDs(t)
	if err := PinTree(context.Background(), rootFile, func(uint32) bool { return true }, 2, func([]PinnedEntry) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if after := countOpenFDs(t); after != before {
		t.Fatalf("success leaked fds: before=%d after=%d", before, after)
	}
	wantErr := errors.New("visit failed")
	err := PinTree(context.Background(), rootFile, func(uint32) bool { return true }, 2, func([]PinnedEntry) error { return wantErr })
	if !errors.Is(err, wantErr) {
		t.Fatalf("visit error = %v, want %v", err, wantErr)
	}
	if after := countOpenFDs(t); after != before {
		t.Fatalf("visit error leaked fds: before=%d after=%d", before, after)
	}
}

func TestPinTreeDepthLimit(t *testing.T) {
	root := pinTreeFixture(t)
	rootFile := openPinTreeRoot(t, root)
	defer rootFile.Close()
	old := pinTreeMaxDepth
	pinTreeMaxDepth = 1
	t.Cleanup(func() { pinTreeMaxDepth = old })
	err := PinTree(context.Background(), rootFile, func(uint32) bool { return true }, 2, func([]PinnedEntry) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "depth") {
		t.Fatalf("PinTree error = %v, want depth error", err)
	}
}

func TestPinTreeACLParity(t *testing.T) {
	for _, bin := range []string{"setfacl", "getfacl"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s unavailable: %v", bin, err)
		}
	}
	treeA, treeB := pinTreeFixture(t), pinTreeFixture(t)
	spec := "u:65532:rwX,u:65533:rwX"
	for _, args := range [][]string{{"-R", "-m", spec, "."}, {"-dR", "-m", spec, "."}} {
		cmd := exec.Command("setfacl", args...)
		cmd.Dir = treeA
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("setfacl baseline %v: %v: %s", args, err, out)
		}
	}
	rootFile := openPinTreeRoot(t, treeB)
	err := PinTree(context.Background(), rootFile, func(uint32) bool { return true }, 256, func(entries []PinnedEntry) error {
		files := make([]*os.File, len(entries))
		operands := make([]string, len(entries))
		for i, entry := range entries {
			files[i] = entry.File
			operands[i] = "/proc/self/fd/" + strconv.Itoa(3+i)
		}
		cmd := exec.Command("setfacl", append([]string{"-m", spec}, operands...)...)
		cmd.ExtraFiles = files
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("setfacl pinned: %w: %s", err, out)
		}
		dirs, dirOperands := make([]*os.File, 0), make([]string, 0)
		for _, entry := range entries {
			if entry.Dir {
				dirs = append(dirs, entry.File)
				dirOperands = append(dirOperands, "/proc/self/fd/"+strconv.Itoa(3+len(dirs)-1))
			}
		}
		cmd = exec.Command("setfacl", append([]string{"-d", "-m", spec}, dirOperands...)...)
		cmd.ExtraFiles = dirs
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("setfacl defaults: %w: %s", err, out)
		}
		return nil
	})
	_ = rootFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	outA, outB := getfaclTree(t, treeA), getfaclTree(t, treeB)
	if outA != outB {
		t.Fatalf("ACL output differs\n--- recursive ---\n%s\n--- pinned ---\n%s", outA, outB)
	}
	outside := filepath.Join(filepath.Dir(treeA), "outside")
	if out, err := exec.Command("getfacl", "-cp", outside).CombinedOutput(); err != nil {
		t.Fatalf("getfacl outside target: %v: %s", err, out)
	} else if strings.Contains(string(out), "user:65532:") || strings.Contains(string(out), "user:65533:") {
		t.Fatalf("outside symlink target gained a named ACL: %s", out)
	}
}

func pinTreeFixture(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "tree")
	for _, dir := range []string{root, filepath.Join(root, "nested"), filepath.Join(root, "nested", "deep")} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := []struct {
		path string
		mode os.FileMode
	}{
		{filepath.Join(root, "nested", "plain"), 0o644},
		{filepath.Join(root, "nested", "deep", "exec"), 0o750},
		{filepath.Join(root, "acl"), 0o640},
		{filepath.Join(root, "nested", "setgid"), os.ModeDir | 0o2750},
	}
	for _, file := range files {
		path, mode := file.path, file.mode
		if mode.IsDir() {
			if err := os.Mkdir(path, mode.Perm()); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, mode.Perm()|os.ModeSetgid); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(path, []byte("fixture\n"), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(base, "outside")
	if err := os.WriteFile(outside, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("setfacl"); err == nil {
		cmd := exec.Command("setfacl", "-m", "u:65534:r-x,m::r-x", filepath.Join(root, "acl"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("setfacl fixture: %v: %s", err, out)
		}
	}
	return root
}

func openPinTreeRoot(t *testing.T, root string) *os.File {
	t.Helper()
	f, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func collectPinnedPaths(t *testing.T, root *os.File, batchSize int, keep func(uint32) bool) []string {
	t.Helper()
	var paths []string
	err := PinTree(context.Background(), root, keep, batchSize, func(entries []PinnedEntry) error {
		for _, entry := range entries {
			path, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(int(entry.File.Fd())))
			if err != nil {
				return err
			}
			rootPath, _ := os.Readlink("/proc/self/fd/" + strconv.Itoa(int(root.Fd())))
			rel, err := filepath.Rel(rootPath, path)
			if err != nil {
				return err
			}
			paths = append(paths, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func countOpenFDs(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func getfaclTree(t *testing.T, root string) string {
	t.Helper()
	cmd := exec.Command("getfacl", "-R", "-p", ".")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("getfacl tree: %v: %s", err, out)
	}
	var blocks []string
	for _, block := range strings.Split(string(out), "\n\n") {
		if strings.Contains(block, "# file: ./fifo") {
			continue
		}
		blocks = append(blocks, strings.TrimSpace(block))
	}
	return strings.Join(blocks, "\n\n")
}

func sorted(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
