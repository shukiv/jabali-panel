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

func TestBkLoadCredsEnv_DropsDisallowedKeys(t *testing.T) {
	dir := t.TempDir()
	oldDir := credsDir
	credsDir = dir
	t.Cleanup(func() { credsDir = oldDir })

	ulid := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	fpath := filepath.Join(dir, ulid+".env")
	body := "AWS_ACCESS_KEY_ID=x\nOPENSSL_CONF=/etc/ssl/openssl.cnf\nGOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES=1\n"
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

func TestBkLoadCredsEnv_RejectsEtcShadow(t *testing.T) {
	_, err := bkLoadCredsEnv("/etc/shadow")
	if err == nil {
		t.Fatal("expected /etc/shadow to be rejected")
	}
}

func TestCredsWrite_DeniesDisallowedKeys(t *testing.T) {
	dir := t.TempDir()
	oldDir := credsDir
	credsDir = dir
	t.Cleanup(func() { credsDir = oldDir })

	disallowed := []string{
		"PATH",
		"LD_PRELOAD",
		"GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES",
		"SSH_ASKPASS",
		"SSH_ASKPASS_REQUIRE",
		"OPENSSL_CONF",
		"RESTIC_FROM_PASSWORD_COMMAND",
		"AWS_SHARED_CREDENTIALS_FILE",
		"AZURE_FORCE_CLI_CREDENTIAL",
		"RESTIC_PASSWORD_COMMAND",
	}
	for _, k := range disallowed {
		params, _ := json.Marshal(credsWriteParams{
			DestID: "01ARZ3NDEKTSV4RRFFQ69G5FAV",
			Env:    map[string]string{k: "x"},
		})
		_, aerr := Default.Dispatch(context.Background(), "backup.dest.creds_write", params)
		if aerr == nil {
			t.Fatalf("expected %s to be denied", k)
		}
	}
}

func TestCredsWrite_AcceptsAllowedKeys(t *testing.T) {
	dir := t.TempDir()
	oldDir := credsDir
	credsDir = dir
	t.Cleanup(func() { credsDir = oldDir })

	allowed := []string{
		"AWS_ACCESS_KEY_ID",
		"AWS_SECRET_ACCESS_KEY",
		"AWS_SESSION_TOKEN",
		"AWS_DEFAULT_REGION",
		"AWS_REGION",
		"B2_ACCOUNT_ID",
		"B2_ACCOUNT_KEY",
		"AZURE_ACCOUNT_NAME",
		"AZURE_ACCOUNT_KEY",
		"AZURE_ACCOUNT_SAS",
		"AZURE_ENDPOINT_SUFFIX",
		"GOOGLE_PROJECT_ID",
		"GOOGLE_ACCESS_TOKEN",
		"RESTIC_REST_USERNAME",
		"RESTIC_REST_PASSWORD",
		"SSHPASS",
	}
	for _, k := range allowed {
		params, _ := json.Marshal(credsWriteParams{
			DestID: "01ARZ3NDEKTSV4RRFFQ69G5FAV",
			Env:    map[string]string{k: "x"},
		})
		_, aerr := Default.Dispatch(context.Background(), "backup.dest.creds_write", params)
		if aerr != nil {
			t.Fatalf("%s should be accepted, got: %v", k, aerr)
		}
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

func TestGcsCredsFileOK_AcceptsServiceAccount(t *testing.T) {
	oldUID := credsFileOwnerUID
	oldStop := credsFileWalkStop
	credsFileOwnerUID = os.Getuid()
	credsFileWalkStop = t.TempDir()
	t.Cleanup(func() {
		credsFileOwnerUID = oldUID
		credsFileWalkStop = oldStop
	})

	path := filepath.Join(credsFileWalkStop, "sa.json")
	if err := os.WriteFile(path, []byte(`{"type":"service_account","project_id":"test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := gcsCredsFileOK(path); err != nil {
		t.Fatalf("expected service_account to be accepted, got: %v", err)
	}
}

func TestGcsCredsFileOK_RejectsExternalAccount(t *testing.T) {
	oldUID := credsFileOwnerUID
	oldStop := credsFileWalkStop
	credsFileOwnerUID = os.Getuid()
	credsFileWalkStop = t.TempDir()
	t.Cleanup(func() {
		credsFileOwnerUID = oldUID
		credsFileWalkStop = oldStop
	})

	path := filepath.Join(credsFileWalkStop, "sa.json")
	if err := os.WriteFile(path, []byte(`{"type":"external_account"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := gcsCredsFileOK(path); err == nil {
		t.Fatal("expected external_account to be rejected")
	}
}

func TestGcsCredsFileOK_RejectsAuthorizedUser(t *testing.T) {
	oldUID := credsFileOwnerUID
	oldStop := credsFileWalkStop
	credsFileOwnerUID = os.Getuid()
	credsFileWalkStop = t.TempDir()
	t.Cleanup(func() {
		credsFileOwnerUID = oldUID
		credsFileWalkStop = oldStop
	})

	path := filepath.Join(credsFileWalkStop, "sa.json")
	if err := os.WriteFile(path, []byte(`{"type":"authorized_user"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := gcsCredsFileOK(path); err == nil {
		t.Fatal("expected authorized_user to be rejected")
	}
}

func TestGcsCredsFileOK_RejectsImpersonatedServiceAccount(t *testing.T) {
	oldUID := credsFileOwnerUID
	oldStop := credsFileWalkStop
	credsFileOwnerUID = os.Getuid()
	credsFileWalkStop = t.TempDir()
	t.Cleanup(func() {
		credsFileOwnerUID = oldUID
		credsFileWalkStop = oldStop
	})

	path := filepath.Join(credsFileWalkStop, "sa.json")
	if err := os.WriteFile(path, []byte(`{"type":"impersonated_service_account"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := gcsCredsFileOK(path); err == nil {
		t.Fatal("expected impersonated_service_account to be rejected")
	}
}

func TestGcsCredsFileOK_RejectsNoType(t *testing.T) {
	oldUID := credsFileOwnerUID
	oldStop := credsFileWalkStop
	credsFileOwnerUID = os.Getuid()
	credsFileWalkStop = t.TempDir()
	t.Cleanup(func() {
		credsFileOwnerUID = oldUID
		credsFileWalkStop = oldStop
	})

	path := filepath.Join(credsFileWalkStop, "sa.json")
	if err := os.WriteFile(path, []byte(`{"project_id":"test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := gcsCredsFileOK(path); err == nil {
		t.Fatal("expected missing type to be rejected")
	}
}

func TestGcsCredsFileOK_RejectsNotJSON(t *testing.T) {
	oldUID := credsFileOwnerUID
	oldStop := credsFileWalkStop
	credsFileOwnerUID = os.Getuid()
	credsFileWalkStop = t.TempDir()
	t.Cleanup(func() {
		credsFileOwnerUID = oldUID
		credsFileWalkStop = oldStop
	})

	path := filepath.Join(credsFileWalkStop, "sa.json")
	if err := os.WriteFile(path, []byte(`not json`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := gcsCredsFileOK(path); err == nil {
		t.Fatal("expected non-JSON to be rejected")
	}
}

func TestGcsCredsFileOK_RejectsOver64KiB(t *testing.T) {
	oldUID := credsFileOwnerUID
	oldStop := credsFileWalkStop
	credsFileOwnerUID = os.Getuid()
	credsFileWalkStop = t.TempDir()
	t.Cleanup(func() {
		credsFileOwnerUID = oldUID
		credsFileWalkStop = oldStop
	})

	path := filepath.Join(credsFileWalkStop, "sa.json")
	body := `{"type":"service_account","x":"` + string(make([]byte, 64*1024)) + `"}`
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if err := gcsCredsFileOK(path); err == nil {
		t.Fatal("expected >64KiB file to be rejected")
	}
}

func TestGcsCredsFileOK_RejectsSymlink(t *testing.T) {
	oldUID := credsFileOwnerUID
	oldStop := credsFileWalkStop
	credsFileOwnerUID = os.Getuid()
	credsFileWalkStop = t.TempDir()
	t.Cleanup(func() {
		credsFileOwnerUID = oldUID
		credsFileWalkStop = oldStop
	})

	target := filepath.Join(credsFileWalkStop, "real.json")
	if err := os.WriteFile(target, []byte(`{"type":"service_account"}`), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(credsFileWalkStop, "sa.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := gcsCredsFileOK(link); err == nil {
		t.Fatal("expected symlink to be rejected")
	}
}

func TestGcsCredsFileOK_Rejects0620(t *testing.T) {
	oldUID := credsFileOwnerUID
	oldStop := credsFileWalkStop
	credsFileOwnerUID = os.Getuid()
	credsFileWalkStop = t.TempDir()
	t.Cleanup(func() {
		credsFileOwnerUID = oldUID
		credsFileWalkStop = oldStop
	})

	path := filepath.Join(credsFileWalkStop, "sa.json")
	if err := os.WriteFile(path, []byte(`{"type":"service_account"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0620); err != nil {
		t.Fatal(err)
	}
	if err := gcsCredsFileOK(path); err == nil {
		t.Fatal("expected 0620 file to be rejected")
	}
}

func TestGcsCredsFileOK_RejectsFileIn0777Dir(t *testing.T) {
	oldUID := credsFileOwnerUID
	oldStop := credsFileWalkStop
	credsFileOwnerUID = os.Getuid()
	credsFileWalkStop = t.TempDir()
	t.Cleanup(func() {
		credsFileOwnerUID = oldUID
		credsFileWalkStop = oldStop
	})

	dir := filepath.Join(credsFileWalkStop, "sub")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sa.json")
	if err := os.WriteFile(path, []byte(`{"type":"service_account"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := gcsCredsFileOK(path); err == nil {
		t.Fatal("expected file in 0777 dir to be rejected")
	}
}

func TestGcsCredsFileOK_RejectsRelativePath(t *testing.T) {
	oldUID := credsFileOwnerUID
	oldStop := credsFileWalkStop
	credsFileOwnerUID = os.Getuid()
	credsFileWalkStop = t.TempDir()
	t.Cleanup(func() {
		credsFileOwnerUID = oldUID
		credsFileWalkStop = oldStop
	})

	if err := gcsCredsFileOK("relative/path.json"); err == nil {
		t.Fatal("expected relative path to be rejected")
	}
}

func TestGcsCredsFileOK_RejectsPathWithDotDot(t *testing.T) {
	oldUID := credsFileOwnerUID
	oldStop := credsFileWalkStop
	credsFileOwnerUID = os.Getuid()
	credsFileWalkStop = t.TempDir()
	t.Cleanup(func() {
		credsFileOwnerUID = oldUID
		credsFileWalkStop = oldStop
	})

	path := filepath.Join(credsFileWalkStop, "..", "sa.json")
	if err := gcsCredsFileOK(path); err == nil {
		t.Fatal("expected path with '..' to be rejected")
	}
}

func TestBkLoadCredsEnv_GCSExternalAccountReturnsError(t *testing.T) {
	oldUID := credsFileOwnerUID
	oldStop := credsFileWalkStop
	credsFileOwnerUID = os.Getuid()
	credsFileWalkStop = t.TempDir()
	t.Cleanup(func() {
		credsFileOwnerUID = oldUID
		credsFileWalkStop = oldStop
	})

	ulid := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	saPath := filepath.Join(credsFileWalkStop, "ext.json")
	if err := os.WriteFile(saPath, []byte(`{"type":"external_account"}`), 0600); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	oldCreds := credsDir
	credsDir = dir
	t.Cleanup(func() { credsDir = oldCreds })

	fpath := filepath.Join(dir, ulid+".env")
	if err := os.WriteFile(fpath, []byte("GOOGLE_APPLICATION_CREDENTIALS="+saPath+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	_, err := bkLoadCredsEnv(fpath)
	if err == nil {
		t.Fatal("expected error for external_account in bkLoadCredsEnv")
	}
}
