package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestBkLoadCredsEnv_EmptyReturnsNil(t *testing.T) {
	env, err := bkLoadCredsEnv("")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if env != nil {
		t.Fatalf("expected nil, got %v", env)
	}
}

func TestBkLoadCredsEnv_ValidULIDFileReturnsLines(t *testing.T) {
	dir := t.TempDir()
	oldDir := credsDir
	credsDir = dir
	t.Cleanup(func() { credsDir = oldDir })

	ulid := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	fpath := filepath.Join(dir, ulid+".env")
	if err := os.WriteFile(fpath, []byte("AWS_ACCESS_KEY_ID=x\n"), 0600); err != nil {
		t.Fatal(err)
	}

	env, err := bkLoadCredsEnv(fpath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(env) != 1 || env[0] != "AWS_ACCESS_KEY_ID=x" {
		t.Fatalf("unexpected env: %v", env)
	}
}

func TestBkLoadCredsEnv_PathNotInCredsDir(t *testing.T) {
	dir := t.TempDir()
	oldDir := credsDir
	credsDir = dir
	t.Cleanup(func() { credsDir = oldDir })

	otherPath := filepath.Join(t.TempDir(), "01ARZ3NDEKTSV4RRFFQ69G5FAV.env")
	if err := os.WriteFile(otherPath, []byte("AWS_ACCESS_KEY_ID=x\n"), 0600); err != nil {
		t.Fatal(err)
	}

	_, err := bkLoadCredsEnv(otherPath)
	if err == nil {
		t.Fatal("expected error for path outside credsDir")
	}
}

func TestBkLoadCredsEnv_NonULIDName(t *testing.T) {
	dir := t.TempDir()
	oldDir := credsDir
	credsDir = dir
	t.Cleanup(func() { credsDir = oldDir })

	badPath := filepath.Join(dir, "not-a-ulid.env")
	if err := os.WriteFile(badPath, []byte("AWS_ACCESS_KEY_ID=x\n"), 0600); err != nil {
		t.Fatal(err)
	}

	_, err := bkLoadCredsEnv(badPath)
	if err == nil {
		t.Fatal("expected error for non-ULID name")
	}
}

func TestBkLoadCredsEnv_SymlinkAtRightName(t *testing.T) {
	dir := t.TempDir()
	oldDir := credsDir
	credsDir = dir
	t.Cleanup(func() { credsDir = oldDir })

	target := filepath.Join(t.TempDir(), "real.env")
	if err := os.WriteFile(target, []byte("AWS_ACCESS_KEY_ID=x\n"), 0600); err != nil {
		t.Fatal(err)
	}

	ulid := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	linkPath := filepath.Join(dir, ulid+".env")
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatal(err)
	}

	_, err := bkLoadCredsEnv(linkPath)
	if err == nil {
		t.Fatal("expected error for symlink")
	}
}

func TestBkLoadCredsEnv_Directory(t *testing.T) {
	dir := t.TempDir()
	oldDir := credsDir
	credsDir = dir
	t.Cleanup(func() { credsDir = oldDir })

	ulid := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	dirPath := filepath.Join(dir, ulid+".env")
	if err := os.MkdirAll(dirPath, 0700); err != nil {
		t.Fatal(err)
	}

	_, err := bkLoadCredsEnv(dirPath)
	if err == nil {
		t.Fatal("expected error for directory")
	}
}

func TestBkLoadCredsEnv_MissingFileReturnsNil(t *testing.T) {
	dir := t.TempDir()
	oldDir := credsDir
	credsDir = dir
	t.Cleanup(func() { credsDir = oldDir })

	ulid := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	fpath := filepath.Join(dir, ulid+".env")

	env, err := bkLoadCredsEnv(fpath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if env != nil {
		t.Fatalf("expected nil for missing file, got %v", env)
	}
}

func TestBkLoadCredsEnv_DropsDeniedKeys(t *testing.T) {
	dir := t.TempDir()
	oldDir := credsDir
	credsDir = dir
	t.Cleanup(func() { credsDir = oldDir })

	ulid := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	fpath := filepath.Join(dir, ulid+".env")
	body := "AWS_ACCESS_KEY_ID=x\nLD_PRELOAD=/x.so\nPATH=/tmp\n"
	if err := os.WriteFile(fpath, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}

	env, err := bkLoadCredsEnv(fpath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(env) != 1 || env[0] != "AWS_ACCESS_KEY_ID=x" {
		t.Fatalf("expected only AWS line, got %v", env)
	}
}

func TestCredsWrite_DeniesLDPreload(t *testing.T) {
	dir := t.TempDir()
	oldDir := credsDir
	credsDir = dir
	t.Cleanup(func() { credsDir = oldDir })

	params, _ := json.Marshal(credsWriteParams{
		DestID: "01ARZ3NDEKTSV4RRFFQ69G5FAV",
		Env: map[string]string{
			"LD_PRELOAD": "/x.so",
		},
	})

	_, aerr := Default.Dispatch(context.Background(), "backup.dest.creds_write", params)
	if aerr == nil {
		t.Fatal("expected LD_PRELOAD to be denied")
	}
}

func TestCredsWrite_DeniesPATH(t *testing.T) {
	dir := t.TempDir()
	oldDir := credsDir
	credsDir = dir
	t.Cleanup(func() { credsDir = oldDir })

	params, _ := json.Marshal(credsWriteParams{
		DestID: "01ARZ3NDEKTSV4RRFFQ69G5FAV",
		Env: map[string]string{
			"PATH": "/bad",
		},
	})

	_, aerr := Default.Dispatch(context.Background(), "backup.dest.creds_write", params)
	if aerr == nil {
		t.Fatal("expected PATH to be denied")
	}
}

func TestCredsWrite_DeniesHOME(t *testing.T) {
	dir := t.TempDir()
	oldDir := credsDir
	credsDir = dir
	t.Cleanup(func() { credsDir = oldDir })

	params, _ := json.Marshal(credsWriteParams{
		DestID: "01ARZ3NDEKTSV4RRFFQ69G5FAV",
		Env: map[string]string{
			"HOME": "/root",
		},
	})

	_, aerr := Default.Dispatch(context.Background(), "backup.dest.creds_write", params)
	if aerr == nil {
		t.Fatal("expected HOME to be denied")
	}
}

func TestCredsWrite_DeniesResticPasswordCommand(t *testing.T) {
	dir := t.TempDir()
	oldDir := credsDir
	credsDir = dir
	t.Cleanup(func() { credsDir = oldDir })

	params, _ := json.Marshal(credsWriteParams{
		DestID: "01ARZ3NDEKTSV4RRFFQ69G5FAV",
		Env: map[string]string{
			"RESTIC_PASSWORD_COMMAND": "cat /etc/shadow",
		},
	})

	_, aerr := Default.Dispatch(context.Background(), "backup.dest.creds_write", params)
	if aerr == nil {
		t.Fatal("expected RESTIC_PASSWORD_COMMAND to be denied")
	}
}

func TestBkLoadCredsEnv_RejectsEtcShadow(t *testing.T) {
	_, err := bkLoadCredsEnv("/etc/shadow")
	if err == nil {
		t.Fatal("expected /etc/shadow to be rejected")
	}
}

func TestCredsWrite_AcceptsAWSSecretAccessKey(t *testing.T) {
	dir := t.TempDir()
	oldDir := credsDir
	credsDir = dir
	t.Cleanup(func() { credsDir = oldDir })

	params, _ := json.Marshal(credsWriteParams{
		DestID: "01ARZ3NDEKTSV4RRFFQ69G5FAV",
		Env: map[string]string{
			"AWS_SECRET_ACCESS_KEY": "secret",
		},
	})

	_, aerr := Default.Dispatch(context.Background(), "backup.dest.creds_write", params)
	if aerr != nil {
		t.Fatalf("AWS_SECRET_ACCESS_KEY should be accepted, got: %v", aerr)
	}
}
