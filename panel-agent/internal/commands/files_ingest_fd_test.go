package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
)

func ingestFixture(t *testing.T, forceCopy bool) (context.Context, string, string) {
	t.Helper()
	base := t.TempDir()
	staging, home := filepath.Join(base, "staging"), filepath.Join(base, "home")
	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	oldPrefix, oldScope, oldRename, oldOwner := tmpUploadPrefix, ingestFileScopeFor, renameIngestIntoScope, ingestOwnerIDs
	tmpUploadPrefix = filepath.Join(staging, "jabali-upload-")
	ingestFileScopeFor = func(context.Context, string, string, bool) (*filesafe.Scope, error) {
		return filesafe.NewScopeForTest("test", "test", home), nil
	}
	ingestOwnerIDs = func(context.Context, string, bool) (int, int) { return os.Getuid(), os.Getgid() }
	if forceCopy {
		renameIngestIntoScope = func(*filesafe.Scope, string, string) error { return syscall.EXDEV }
	}
	t.Cleanup(func() {
		tmpUploadPrefix, ingestFileScopeFor, renameIngestIntoScope, ingestOwnerIDs = oldPrefix, oldScope, oldRename, oldOwner
	})
	ctx := WithPeerIdentity(context.Background(), uint32(os.Getuid()), true, true)
	return ctx, staging, home
}

func callIngest(ctx context.Context, src, dst string, overwrite bool) (any, error) {
	b, _ := json.Marshal(filesIngestParams{Username: "test", AdminRoot: true, TmpPath: src, DestPath: dst, Overwrite: overwrite})
	return filesIngestHandler(ctx, b)
}

func TestIngestRejectsLinkedSourcesAndPreservesOverwrite(t *testing.T) {
	for _, copyPath := range []bool{false, true} {
		t.Run(map[bool]string{false: "rename", true: "copy"}[copyPath], func(t *testing.T) {
			ctx, stage, home := ingestFixture(t, copyPath)
			outside := filepath.Join(t.TempDir(), "outside")
			if err := os.WriteFile(outside, []byte("SECRET"), 0o600); err != nil {
				t.Fatal(err)
			}
			src := tmpUploadPrefix + "source"
			if err := os.Symlink(outside, src); err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(home, "dest")
			if _, err := callIngest(ctx, src, dst, false); err == nil {
				t.Fatal("accepted symlink source")
			}
			if _, err := os.Stat(dst); !os.IsNotExist(err) {
				t.Fatalf("destination stat: %v", err)
			}
			if b, err := os.ReadFile(outside); err != nil || string(b) != "SECRET" {
				t.Fatalf("outside content = %q, %v", b, err)
			}
			if ents, _ := os.ReadDir(stage); len(ents) != 0 {
				t.Fatalf("staging entries remain: %v", ents)
			}

			// A rejected source is checked before an overwrite destination is touched.
			if err := os.WriteFile(dst, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, src); err != nil {
				t.Fatal(err)
			}
			if _, err := callIngest(ctx, src, dst, true); err == nil {
				t.Fatal("accepted bad overwrite source")
			}
			if b, err := os.ReadFile(dst); err != nil || string(b) != "keep" {
				t.Fatalf("overwritten destination = %q, %v", b, err)
			}
		})
	}
}

func TestIngestRejectsHardlinkFIFOAndWrongPeer(t *testing.T) {
	t.Run("hardlink", func(t *testing.T) {
		ctx, _, home := ingestFixture(t, false)
		original := filepath.Join(t.TempDir(), "original")
		_ = os.WriteFile(original, []byte("x"), 0o600)
		src := tmpUploadPrefix + "hard"
		if err := os.Link(original, src); err != nil {
			t.Fatal(err)
		}
		if _, err := callIngest(ctx, src, filepath.Join(home, "dest"), false); err == nil {
			t.Fatal("accepted hard link")
		}
	})
	t.Run("fifo", func(t *testing.T) {
		ctx, _, home := ingestFixture(t, false)
		src := tmpUploadPrefix + "fifo"
		if err := syscall.Mkfifo(src, 0o600); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := callIngest(ctx, src, filepath.Join(home, "dest"), false); done <- err }()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("accepted fifo")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("ingest blocked opening fifo")
		}
	})
	t.Run("wrong peer", func(t *testing.T) {
		_, _, home := ingestFixture(t, false)
		src := tmpUploadPrefix + "owner"
		if err := os.WriteFile(src, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		bad := WithPeerIdentity(context.Background(), uint32(os.Getuid())+1, true, true)
		if _, err := callIngest(bad, src, filepath.Join(home, "dest"), false); err == nil {
			t.Fatal("accepted source owned by a different peer")
		}
	})
	t.Run("missing peer", func(t *testing.T) {
		_, staging, home := ingestFixture(t, false)
		src := tmpUploadPrefix + "no-peer"
		if err := os.WriteFile(src, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := callIngest(context.Background(), src, filepath.Join(home, "dest"), false); err == nil {
			t.Fatal("accepted source without peer identity")
		}
		if _, err := os.Lstat(src); !os.IsNotExist(err) {
			t.Fatalf("staged source still exists: %v", err)
		}
		if entries, err := os.ReadDir(staging); err != nil || len(entries) != 0 {
			t.Fatalf("staging entries = %v, err %v", entries, err)
		}
	})
}

func TestIngestRenameAndCopyHappyPaths(t *testing.T) {
	for _, copyPath := range []bool{false, true} {
		t.Run(map[bool]string{false: "rename", true: "copy"}[copyPath], func(t *testing.T) {
			ctx, _, home := ingestFixture(t, copyPath)
			src, dst := tmpUploadPrefix+"ok", filepath.Join(home, "dest")
			if err := os.WriteFile(src, []byte("payload"), 0o600); err != nil {
				t.Fatal(err)
			}
			result, err := callIngest(ctx, src, dst, false)
			if err != nil {
				t.Fatal(err)
			}
			resp := result.(*filesIngestResponse)
			if resp.Bytes != 7 {
				t.Fatalf("response size=%d", resp.Bytes)
			}
			if b, err := os.ReadFile(dst); err != nil || string(b) != "payload" {
				t.Fatalf("destination = %q, %v", b, err)
			}
		})
	}
}
