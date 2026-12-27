package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
)

func TestArchiveUsesDescriptorForSizeAndChown(t *testing.T) {
	base := t.TempDir()
	home, staging := filepath.Join(base, "home"), filepath.Join(base, "staging")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "file.txt"), []byte("archive body"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldRoot, oldScope, oldIDs, oldChown := archiveStagingRoot, archiveFileScopeFor, archivePanelUserIDs, archiveDescriptorChown
	archiveStagingRoot = staging
	archiveFileScopeFor = func(context.Context, string, string, bool) (*filesafe.Scope, error) {
		return filesafe.NewScopeForTest("test", "test", home), nil
	}
	archivePanelUserIDs = func() (int, int, error) { return os.Getuid(), os.Getgid(), nil }
	called := false
	archiveDescriptorChown = func(f *os.File, uid, gid int) error {
		called = true
		fi, err := f.Stat()
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() || fi.Size() == 0 {
			t.Errorf("chown descriptor stat = %#v", fi)
		}
		return nil
	}
	t.Cleanup(func() {
		archiveStagingRoot, archiveFileScopeFor, archivePanelUserIDs, archiveDescriptorChown = oldRoot, oldScope, oldIDs, oldChown
	})
	params, _ := json.Marshal(filesArchiveParams{Username: "test", Paths: []string{filepath.Join(home, "file.txt")}})
	result, err := filesArchiveHandler(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	resp := result.(*filesArchiveResponse)
	defer os.Remove(resp.ArchivePath)
	fi, err := os.Stat(resp.ArchivePath)
	if err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("descriptor chown hook was not called")
	}
	if resp.Size != fi.Size() {
		t.Fatalf("response size=%d, file size=%d", resp.Size, fi.Size())
	}
}
