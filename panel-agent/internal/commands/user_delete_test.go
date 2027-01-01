package commands

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func uint32Ptr(v uint32) *uint32 { return &v }

func TestUserDeleteHandler_InvalidUsername(t *testing.T) {
	requireHostMutationAllowed(t)
	t.Parallel()

	tests := []struct {
		name     string
		username string
	}{
		{"uppercase letter", "Alice"},
		{"starts with digit", "0user"},
		{"special char", "user@name"},
		{"too long", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, // > 32 chars
		{"space", "user name"},
		{"empty", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params := userDeleteParams{
				Username:    tt.username,
				RemoveHome:  false,
				ExpectedUID: uint32Ptr(1001),
			}
			paramsJSON, _ := json.Marshal(params)

			_, err := userDeleteHandler(context.Background(), paramsJSON)
			require.NotNil(t, err)

			var aerr *agentwire.AgentError
			require.ErrorAs(t, err, &aerr)
			assert.Equal(t, agentwire.CodeInvalidArgument, aerr.Code)
		})
	}
}

func TestVerifyOwnedUserRejectsUIDMismatchSystemUIDAndReservedName(t *testing.T) {
	oldLookup, oldPath := currentOwnedUID, loginDefsPath
	defs := filepath.Join(t.TempDir(), "login.defs")
	require.NoError(t, os.WriteFile(defs, []byte("UID_MIN 1000\n"), 0600))
	loginDefsPath = defs
	t.Cleanup(func() { currentOwnedUID, loginDefsPath = oldLookup, oldPath })

	currentOwnedUID = func(context.Context, string) (uint32, error) { return 1002, nil }
	expected := uint32(1001)
	_, err := verifyOwnedUser(context.Background(), "alice", &expected)
	var aerr *agentwire.AgentError
	require.ErrorAs(t, err, &aerr)
	assert.Equal(t, agentwire.CodePermissionDenied, aerr.Code)

	currentOwnedUID = func(context.Context, string) (uint32, error) { return 999, nil }
	expected = 999
	_, err = verifyOwnedUser(context.Background(), "alice", &expected)
	require.ErrorAs(t, err, &aerr)
	assert.Equal(t, agentwire.CodePermissionDenied, aerr.Code)
	assert.Contains(t, aerr.Message, "below UID_MIN")

	lookupCalled := false
	currentOwnedUID = func(context.Context, string) (uint32, error) { lookupCalled = true; return 1001, nil }
	expected = 1001
	_, err = verifyOwnedUser(context.Background(), "redis", &expected)
	require.ErrorAs(t, err, &aerr)
	assert.Equal(t, agentwire.CodePermissionDenied, aerr.Code)
	assert.False(t, lookupCalled, "reserved names are rejected before account lookup or teardown")
}

func TestUserDeleteHandler_ProtectedUsers(t *testing.T) {
	requireHostMutationAllowed(t)
	t.Parallel()

	tests := []string{
		"root",
		"jabali",
	}

	for _, username := range tests {
		t.Run(username, func(t *testing.T) {
			params := userDeleteParams{
				Username:    username,
				RemoveHome:  false,
				ExpectedUID: uint32Ptr(1001),
			}
			paramsJSON, _ := json.Marshal(params)

			_, err := userDeleteHandler(context.Background(), paramsJSON)
			require.NotNil(t, err)

			var aerr *agentwire.AgentError
			require.ErrorAs(t, err, &aerr)
			assert.Equal(t, agentwire.CodePermissionDenied, aerr.Code)
			assert.Contains(t, aerr.Message, "protected")
		})
	}
}

func TestUserDeleteHandler_InvalidParams(t *testing.T) {
	requireHostMutationAllowed(t)
	t.Parallel()

	_, err := userDeleteHandler(context.Background(), []byte("not json"))
	require.NotNil(t, err)

	var aerr *agentwire.AgentError
	require.ErrorAs(t, err, &aerr)
	assert.Equal(t, agentwire.CodeInvalidArgument, aerr.Code)
}

func TestUserDeleteHandler_ValidUsername(t *testing.T) {
	requireHostMutationAllowed(t)
	t.Parallel()

	tests := []string{
		"alice",
		"_user",
		"user_name",
		"user-name",
		"user123",
		"a",
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", // exactly 32 chars
	}

	for _, username := range tests {
		t.Run(username, func(t *testing.T) {
			// Just validate that username passes regex check.
			assert.True(t, usernameRegex.MatchString(username))
		})
	}
}

// jhtRun runs a command and fails the test with its output when it fails.
func jhtRun(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	require.NoError(t, err, "%s %v: %s", name, args, out)
	return strings.TrimSpace(string(out))
}

// jhtFreeUID returns the first UID at or above 60000 that no account holds.
func jhtFreeUID(t *testing.T) uint32 {
	t.Helper()
	for uid := uint32(60000); uid < 65000; uid++ {
		if _, err := user.LookupId(strconv.FormatUint(uint64(uid), 10)); err != nil {
			return uid
		}
	}
	t.Fatal("no free uid at or above 60000")
	return 0
}

// jhtRandomULID returns a random 26-character ULID-shaped job id.
func jhtRandomULID(t *testing.T) string {
	t.Helper()
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	b := make([]byte, 26)
	_, err := rand.Read(b)
	require.NoError(t, err)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

// TestUserDeleteHandler_Integration creates a real throwaway account with
// files and units, deletes it through the handler, then creates an account
// with the same name and checks nothing of the old one came back. It changes
// the host (useradd, userdel, unit files), so it only runs where
// JABALI_ALLOW_HOST_MUTATION=1 is set on a throwaway host as root.
func TestUserDeleteHandler_Integration(t *testing.T) {
	requireHostMutationAllowed(t)
	if os.Geteuid() != 0 {
		t.Skip("needs root to create and delete an account")
	}

	suffix := make([]byte, 4)
	_, err := rand.Read(suffix)
	require.NoError(t, err)
	name := "jhtdel" + hex.EncodeToString(suffix)
	home := filepath.Join(userDeleteHomeRoot, name)
	cronID := jhtRandomULID(t)
	workerID := jhtRandomULID(t)
	cronUnit := filepath.Join(rootCronUnitDir, "jabali-cron-"+cronID+".service")
	workerUnit := workerUnitPath(workerID)
	malDir := filepath.Join(malRestoreRoot, name)

	// created is set only once useradd succeeded, so cleanup never touches
	// an account this test did not make.
	created := false
	t.Cleanup(func() {
		if created {
			_ = exec.Command("userdel", "--remove", name).Run()
		}
		_ = os.RemoveAll(home)
		_ = os.Remove(cronUnit)
		_ = os.Remove(workerUnit)
		_ = os.Remove(workerSpecPath(workerID))
		_ = os.RemoveAll(malDir)
	})

	createAccount := func() uint32 {
		uid := jhtFreeUID(t)
		jhtRun(t, "useradd", "-m", "-d", home, "-u", strconv.FormatUint(uint64(uid), 10), "-s", "/usr/sbin/nologin", name)
		created = true
		return uid
	}
	exists := func() bool { return exec.Command("id", "-u", name).Run() == nil }

	uid := createAccount()
	require.NoError(t, os.WriteFile(filepath.Join(home, "marker.txt"), []byte("old"), 0o600))
	require.NoError(t, os.WriteFile(cronUnit, []byte("[Service]\nUser="+name+"\nExecStart=/bin/true\n"), 0o644))
	require.NoError(t, os.WriteFile(workerUnit, []byte("[Service]\nUser="+name+"\nExecStart=/bin/true\n"), 0o644))
	require.NoError(t, os.MkdirAll(malDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(malDir, "plan.json"), []byte("{}"), 0o600))
	jailRoot := t.TempDir()
	t.Setenv("JABALI_FTP_JAIL_ROOT", jailRoot)
	jailDir := filepath.Join(jailRoot, name)
	require.NoError(t, os.Mkdir(jailDir, 0o711))

	params, err := json.Marshal(userDeleteParams{Username: name, RemoveHome: true, ExpectedUID: &uid})
	require.NoError(t, err)
	_, err = userDeleteHandler(context.Background(), params)
	require.NoError(t, err)
	created = false

	assert.False(t, exists(), "the account must be gone")
	assert.NoDirExists(t, home)
	assert.NoFileExists(t, cronUnit)
	assert.NoFileExists(t, workerUnit)
	assert.NoDirExists(t, malDir)
	assert.NoDirExists(t, jailDir)

	// The same name again starts clean.
	createAccount()
	require.True(t, exists())
	assert.NoFileExists(t, filepath.Join(home, "marker.txt"))
	assert.NoFileExists(t, cronUnit)
	assert.NoFileExists(t, workerUnit)
	assert.NoDirExists(t, malDir)
}

// TODO: TestUserDeleteHandler_SliceRemoveInvoked
// This test would verify that user.slice.remove is invoked BEFORE userdel.
// It requires mocking exec.CommandContext and userSliceRemoveHandler to avoid
// actual system modifications and to verify call ordering. The test would:
// 1. Mock the id command to return success (user exists)
// 2. Mock userSliceRemoveHandler to verify it's called with the correct username
// 3. Mock userdel to verify it's called AFTER slice-remove
// 4. Test the failure path: mock slice-remove to fail and verify userdel is NOT called
// This is left as a TODO because it requires deeper integration with the exec
// mock pattern and call-ordering verification (see user_slice_remove_test.go).
// For now, integration tests at the system level (requires root) are the primary
// verification mechanism.

func TestMalRestoreRemoveUserDir_RemovesFolder(t *testing.T) {
	root := t.TempDir()
	prev := malRestoreRoot
	malRestoreRoot = root
	t.Cleanup(func() { malRestoreRoot = prev })
	userDir := filepath.Join(root, "alice")
	if err := os.MkdirAll(userDir, 0o700); err != nil {
		t.Fatal(err)
	}
	malRestoreRemoveUserDir(context.Background(), "alice")
	if _, err := os.Stat(userDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("folder must be removed: %v", err)
	}
}

func TestMalRestoreRemoveUserDir_LeavesSymlink(t *testing.T) {
	root := t.TempDir()
	prev := malRestoreRoot
	malRestoreRoot = root
	t.Cleanup(func() { malRestoreRoot = prev })
	outside := t.TempDir()
	userLink := filepath.Join(root, "alice")
	if err := os.Symlink(outside, userLink); err != nil {
		t.Fatal(err)
	}
	malRestoreRemoveUserDir(context.Background(), "alice")
	if _, err := os.Lstat(userLink); err != nil {
		t.Errorf("symlink must stay: %v", err)
	}
}

func TestMalRestoreRemoveUserDir_RefusesDotsInName(t *testing.T) {
	root := t.TempDir()
	prev := malRestoreRoot
	malRestoreRoot = root
	t.Cleanup(func() { malRestoreRoot = prev })
	sentinel := filepath.Join(t.TempDir(), "sentinel-survives")
	if err := os.MkdirAll(sentinel, 0o700); err != nil {
		t.Fatal(err)
	}
	malRestoreRemoveUserDir(context.Background(), "../sentinel-survives")
	if _, err := os.Stat(sentinel); err != nil {
		t.Errorf("a widened path must not be removed: %v", err)
	}
}

func TestMalRestoreRemoveUserDir_RefusesSlashInName(t *testing.T) {
	root := t.TempDir()
	prev := malRestoreRoot
	malRestoreRoot = root
	t.Cleanup(func() { malRestoreRoot = prev })
	sentinel := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sentinel, 0o700); err != nil {
		t.Fatal(err)
	}
	malRestoreRemoveUserDir(context.Background(), "a/b")
	if _, err := os.Stat(sentinel); err != nil {
		t.Errorf("a widened path must not be removed: %v", err)
	}
}

func TestMalRestoreRemoveUserDir_RefusesEmptyName(t *testing.T) {
	root := t.TempDir()
	prev := malRestoreRoot
	malRestoreRoot = root
	t.Cleanup(func() { malRestoreRoot = prev })
	malRestoreRemoveUserDir(context.Background(), "")
	if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
		t.Error("the root itself must not be removed for an empty name")
	}
}

func setupFtpJailRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "jails")
	t.Setenv("JABALI_FTP_JAIL_ROOT", root)
	require.NoError(t, os.MkdirAll(root, 0o711))
	return root
}

func TestFtpJailRemoveTenantDir_RemovesEmptyFolder(t *testing.T) {
	dir := filepath.Join(setupFtpJailRoot(t), "alice")
	require.NoError(t, os.Mkdir(dir, 0o711))

	ftpJailRemoveTenantDir(context.Background(), "alice")

	_, err := os.Lstat(dir)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestFtpJailRemoveTenantDir_KeepsFolderWithJailInside(t *testing.T) {
	dir := filepath.Join(setupFtpJailRoot(t), "alice")
	file := filepath.Join(dir, "sub1", "data", "file.txt")
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o711))
	require.NoError(t, os.WriteFile(file, []byte("keep me"), 0o600))

	ftpJailRemoveTenantDir(context.Background(), "alice")

	require.DirExists(t, dir)
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, "keep me", string(data))
}

func TestFtpJailRemoveTenantDir_LeavesSymlink(t *testing.T) {
	root := setupFtpJailRoot(t)
	outside := filepath.Join(filepath.Dir(root), "outside")
	link := filepath.Join(root, "alice")
	require.NoError(t, os.Mkdir(outside, 0o700))
	require.NoError(t, os.Symlink(outside, link))

	ftpJailRemoveTenantDir(context.Background(), "alice")

	st, err := os.Lstat(link)
	require.NoError(t, err)
	assert.True(t, st.Mode()&os.ModeSymlink != 0)
	assert.DirExists(t, outside)
}

func TestFtpJailRemoveTenantDir_LeavesRegularFile(t *testing.T) {
	file := filepath.Join(setupFtpJailRoot(t), "alice")
	require.NoError(t, os.WriteFile(file, []byte("keep me"), 0o600))

	ftpJailRemoveTenantDir(context.Background(), "alice")

	st, err := os.Lstat(file)
	require.NoError(t, err)
	assert.True(t, st.Mode().IsRegular())
}

func TestFtpJailRemoveTenantDir_RefusesBadNames(t *testing.T) {
	root := setupFtpJailRoot(t)
	dirs := []string{
		filepath.Join(filepath.Dir(root), "sentinel"),
		filepath.Join(root, "ok"),
		filepath.Join(root, "a", "b"),
		filepath.Join(root, "ALICE"),
	}
	for _, dir := range dirs {
		require.NoError(t, os.MkdirAll(dir, 0o711))
	}

	for _, name := range []string{"", ".", "..", "../sentinel", "a/b", "ALICE"} {
		ftpJailRemoveTenantDir(context.Background(), name)
	}

	assert.DirExists(t, root)
	for _, dir := range dirs {
		assert.DirExists(t, dir)
	}
}

func TestFtpJailRemoveTenantDir_AbsentIsNoop(t *testing.T) {
	root := setupFtpJailRoot(t)

	ftpJailRemoveTenantDir(context.Background(), "alice")

	assert.DirExists(t, root)
	_, err := os.Lstat(filepath.Join(root, "alice"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}
