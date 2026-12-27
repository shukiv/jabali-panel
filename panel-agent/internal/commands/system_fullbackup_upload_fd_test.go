package commands

import (
	"archive/tar"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func fullContainerTar(t *testing.T) []byte {
	t.Helper()
	return buildTar(t, []tentry{
		{typ: tar.TypeReg, name: "manifest.json", body: `{"run_id":"run-1","entries":[{"label":"user","username":"alice"}]}`},
		{typ: tar.TypeReg, name: "users/alice.tar.zst", body: "inner"},
	}).Bytes()
}

func fullContainerHandlerParams(path string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"tar_path": path})
	return b
}

func fullContainerFixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	oldRoot := restoreUploadsRoot
	oldUID := fullRestoreExpectedUID
	restoreUploadsRoot = root
	fullRestoreExpectedUID = os.Getuid()
	t.Cleanup(func() {
		restoreUploadsRoot = oldRoot
		fullRestoreExpectedUID = oldUID
	})
	outside := t.TempDir()
	container := filepath.Join(root, "container.tar")
	if err := os.WriteFile(container, fullContainerTar(t), 0o600); err != nil {
		t.Fatal(err)
	}
	return container, outside
}

func TestFullbackupUploadedHandlersRefuseContainerSymlinks(t *testing.T) {
	_, outside := fullContainerFixture(t)
	outsideContainer := filepath.Join(outside, "container.tar")
	containerBytes := fullContainerTar(t)
	if err := os.WriteFile(outsideContainer, containerBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(restoreUploadsRoot, "link.tar")
	if err := os.Symlink(outsideContainer, link); err != nil {
		t.Fatal(err)
	}
	for name, handler := range map[string]func(context.Context, json.RawMessage) (any, error){
		"extract": systemFullbackupExtractUploadedHandler,
		"inspect": systemFullbackupInspectUploadedHandler,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := handler(context.Background(), fullContainerHandlerParams(link)); err == nil {
				t.Fatal("accepted symlink container path")
			}
			if got, err := os.ReadFile(outsideContainer); err != nil || string(got) != string(containerBytes) {
				t.Fatalf("outside container = %q, err %v", got, err)
			}
		})
	}
}

func TestFullbackupExtractUsesHeldStageDirectory(t *testing.T) {
	container, outside := fullContainerFixture(t)
	var moved string
	oldHook := fullRestoreBeforeExtract
	fullRestoreBeforeExtract = func(stage string) {
		moved = stage + ".moved"
		if err := os.Rename(stage, moved); err != nil {
			t.Fatalf("rename stage: %v", err)
		}
		if err := os.Symlink(outside, stage); err != nil {
			t.Fatalf("replace stage with symlink: %v", err)
		}
	}
	t.Cleanup(func() { fullRestoreBeforeExtract = oldHook })

	if _, err := systemFullbackupExtractUploadedHandler(context.Background(), fullContainerHandlerParams(container)); err != nil {
		t.Fatalf("extract uploaded: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(outside, "manifest.json")); !os.IsNotExist(err) {
		t.Fatalf("manifest was written through stage symlink: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(moved, "manifest.json")); err != nil || len(got) == 0 {
		t.Fatalf("manifest in renamed stage = %q, err %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(moved, "users", "alice.tar.zst")); err != nil || string(got) != "inner" {
		t.Fatalf("inner archive in renamed stage = %q, err %v", got, err)
	}
}
