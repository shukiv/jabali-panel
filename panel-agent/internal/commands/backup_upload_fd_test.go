package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestUploadedTarRejectsLinks(t *testing.T) {
	oldRoot := restoreUploadsRoot
	t.Cleanup(func() { restoreUploadsRoot = oldRoot })
	base := t.TempDir()
	root, outside := filepath.Join(base, "uploads"), filepath.Join(base, "outside")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	realTar := filepath.Join(outside, "real.tar.zst")
	if err := os.WriteFile(realTar, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	restoreUploadsRoot = root
	link := filepath.Join(root, "link.tar.zst")
	if err := os.Symlink(realTar, link); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func() error{
		"inspect": func() error {
			_, err := backupInspectUploadedTarHandler(context.Background(), rawJSON(map[string]any{"tar_path": link}))
			return err
		},
		"restore": func() error {
			_, err := restoreAccountFromTar(context.Background(), "01ARZ3NDEKTSV4RRFFQ69G5FAV", link, "test", nil, nil, false, false, restoreEnforcement{})
			return err
		},
	} {
		if err := call(); err == nil {
			t.Errorf("%s accepted a linked tar", name)
		}
	}

	outsideSub := filepath.Join(outside, "sub")
	if err := os.Mkdir(outsideSub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideSub, "part.tar.zst"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideSub, filepath.Join(root, "sub")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openUploadedTar(filepath.Join(root, "sub", "part.tar.zst")); err == nil {
		t.Fatal("accepted symlinked path component")
	}
}

func rawJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
