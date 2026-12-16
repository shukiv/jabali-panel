package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func missingOSUser(string) (*user.User, error) { return nil, errors.New("missing") }

func TestPHPApplyRefusesMissingUserWithoutWriting(t *testing.T) {
	fs := newPHPPoolApplyTestFS(t)
	fs.setTemplate(t, "[{{.PoolName}}]\nuser = {{.User}}\n")
	oldHome := userCLIPHPHomeRoot
	userCLIPHPHomeRoot = filepath.Join(fs.root, "home")
	t.Cleanup(func() { userCLIPHPHomeRoot = oldHome })
	oldLookup, oldExists := lookupOSUser, osUserExists
	lookupOSUser = missingOSUser
	osUserExists = func(string) bool { return false }
	t.Cleanup(func() { lookupOSUser, osUserExists = oldLookup, oldExists })

	_, err := fs.apply(t, "8.4", "alice", false)
	var ae *agentwire.AgentError
	require.ErrorAs(t, err, &ae)
	require.Equal(t, agentwire.CodeFailedPrecondition, ae.Code)
	for _, path := range []string{
		fs.poolPath("8.4", "alice"), filepath.Join(fs.root, "fpm", "alice.conf"),
		filepath.Join(userLogsHomeRoot, "alice", "logs"),
		filepath.Join(userCLIPHPHomeRoot, "alice", ".jabali", "bin"),
	} {
		_, statErr := os.Lstat(path)
		require.True(t, os.IsNotExist(statErr), "%s exists or could not be checked: %v", path, statErr)
	}
}

func TestPHPApplyWaitsForDeleteThenRefuses(t *testing.T) {
	fs := newPHPPoolApplyTestFS(t)
	fs.setTemplate(t, "[{{.PoolName}}]\nuser = {{.User}}\n")
	oldHome := userCLIPHPHomeRoot
	userCLIPHPHomeRoot = filepath.Join(fs.root, "home")
	t.Cleanup(func() { userCLIPHPHomeRoot = oldHome })
	oldLookup, oldExists := lookupOSUser, osUserExists
	lookupOSUser = func(string) (*user.User, error) { return &user.User{Username: "alice", Uid: "1001", Gid: "1001"}, nil }
	userExists := true
	var userExistsMu sync.Mutex
	osUserExists = func(string) bool { userExistsMu.Lock(); defer userExistsMu.Unlock(); return userExists }
	t.Cleanup(func() { lookupOSUser, osUserExists = oldLookup, oldExists })

	deleteLock, err := acquireUserLifecycleLock("alice", true)
	require.NoError(t, err)
	t.Setenv("JABALI_PHP_POOL_CONFIG_DIR", filepath.Join(fs.phpRoot, "8.4", "fpm", "pool.d"))
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(started)
		params, _ := json.Marshal(phpPoolApplyParams{Username: "alice", PHPVersion: "8.4", Slug: "alice", PmMode: "ondemand", PmMaxChildren: 5, ProcessIdleTimeoutSeconds: 60})
		_, applyErr := phpPoolApplyHandler(context.Background(), params)
		done <- applyErr
	}()
	<-started
	select {
	case err := <-done:
		t.Fatalf("apply completed while exclusive delete lock was held: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	userExistsMu.Lock()
	userExists = false
	userExistsMu.Unlock()
	require.NoError(t, deleteLock.Close())
	select {
	case err := <-done:
		var ae *agentwire.AgentError
		require.ErrorAs(t, err, &ae)
		require.Equal(t, agentwire.CodeFailedPrecondition, ae.Code)
	case <-time.After(2 * time.Second):
		t.Fatal("apply did not resume after delete lock release")
	}
	require.NoFileExists(t, fs.poolPath("8.4", "alice"))
}

func TestPHPApplySharedUserLocksKeepDifferentSlugsParallel(t *testing.T) {
	fs := newPHPPoolApplyTestFS(t)
	fs.setTemplate(t, "[{{.PoolName}}]\nuser = {{.User}}\n")
	oldHome := userCLIPHPHomeRoot
	userCLIPHPHomeRoot = filepath.Join(fs.root, "home")
	t.Cleanup(func() { userCLIPHPHomeRoot = oldHome })
	t.Setenv("JABALI_PHP_POOL_CONFIG_DIR", filepath.Join(fs.phpRoot, "8.4", "fpm", "pool.d"))
	oldLookup, oldExists := lookupOSUser, osUserExists
	lookupOSUser = func(string) (*user.User, error) { return &user.User{Username: "alice", Uid: "1001", Gid: "1001"}, nil }
	var entered atomic.Int32
	barrier := make(chan struct{})
	var lockChecks atomic.Int32
	osUserExists = func(username string) bool {
		lockPath := filepath.Join(poolApplyLockDir, "user-lifecycle-"+username+".lock")
		probe, err := os.OpenFile(lockPath, os.O_RDWR, 0)
		if err != nil {
			lockChecks.Add(1)
			return false
		}
		defer probe.Close()
		if err := unix.Flock(int(probe.Fd()), unix.LOCK_EX|unix.LOCK_NB); err == nil {
			_ = unix.Flock(int(probe.Fd()), unix.LOCK_UN)
			lockChecks.Add(1)
			return false
		}
		if entered.Add(1) == 2 {
			close(barrier)
		}
		select {
		case <-barrier:
			return true
		case <-time.After(2 * time.Second):
			return false
		}
	}
	t.Cleanup(func() { lookupOSUser, osUserExists = oldLookup, oldExists })

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, slug := range []string{"alice", "alice-php8.6"} {
		wg.Add(1)
		go func(slug string) {
			defer wg.Done()
			params, _ := json.Marshal(phpPoolApplyParams{Username: "alice", PHPVersion: "8.4", Slug: slug, Additive: true, PmMode: "ondemand", PmMaxChildren: 5, ProcessIdleTimeoutSeconds: 60})
			_, err := phpPoolApplyHandler(context.Background(), params)
			errs <- err
		}(slug)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.EqualValues(t, 2, entered.Load(), "both apply handlers must hold SHARED user locks at once")
	require.Zero(t, lockChecks.Load(), "an apply reached the account check without holding a SHARED user lock")
}

func TestUserDeleteMissingAccountReapsOnlyPoolArtifacts(t *testing.T) {
	root := t.TempDir()
	oldPHP, oldPins := phpEtcRoot, userPhpverDir
	phpEtcRoot, userPhpverDir = filepath.Join(root, "php"), filepath.Join(root, "pins")
	oldLocks := poolApplyLockDir
	poolApplyLockDir = filepath.Join(root, "run")
	t.Setenv("JABALI_FPM_CONFIG_ROOT", filepath.Join(root, "fpm"))
	t.Setenv("JABALI_PHP_RUN_ROOT", filepath.Join(root, "sockets"))
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "1")
	t.Cleanup(func() { phpEtcRoot, userPhpverDir, poolApplyLockDir = oldPHP, oldPins, oldLocks })
	for _, path := range []string{
		filepath.Join(phpEtcRoot, "8.4", "fpm", "pool.d", "jabali-alice.conf"),
		filepath.Join(root, "fpm", "alice.conf"), filepath.Join(userPhpverDir, "alice"),
		filepath.Join(root, "sockets", "jabali-alice", "sock"),
	} {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte("pool"), 0o644))
	}
	oldOwned, oldUID := currentOwnedUID, loginDefsPath
	currentOwnedUID = func(context.Context, string) (uint32, error) { return 0, errors.New("gone") }
	loginDefsPath = filepath.Join(root, "login.defs")
	require.NoError(t, os.WriteFile(loginDefsPath, []byte("UID_MIN 1000\n"), 0o600))
	t.Cleanup(func() { currentOwnedUID, loginDefsPath = oldOwned, oldUID })

	params, _ := json.Marshal(userDeleteParams{Username: "alice", RemoveHome: true, ExpectedUID: uint32Ptr(1001)})
	_, err := userDeleteHandler(context.Background(), params)
	var ae *agentwire.AgentError
	require.ErrorAs(t, err, &ae)
	require.Equal(t, agentwire.CodeNotFound, ae.Code)
	for _, path := range []string{
		filepath.Join(phpEtcRoot, "8.4", "fpm", "pool.d", "jabali-alice.conf"),
		filepath.Join(root, "fpm", "alice.conf"), filepath.Join(userPhpverDir, "alice"),
		filepath.Join(root, "sockets", "jabali-alice"),
	} {
		_, statErr := os.Lstat(path)
		require.True(t, os.IsNotExist(statErr), "%s remains: %v", path, statErr)
	}
}

func TestPerUserPHPWritersSkipMissingAccount(t *testing.T) {
	root := t.TempDir()
	oldLookup, oldLogsRoot, oldHome := lookupOSUser, userLogsHomeRoot, userCLIPHPHomeRoot
	lookupOSUser = missingOSUser
	userLogsHomeRoot, userCLIPHPHomeRoot = root, root
	t.Cleanup(func() { lookupOSUser, userLogsHomeRoot, userCLIPHPHomeRoot = oldLookup, oldLogsRoot, oldHome })
	if _, err := ensureUserLogsDir("alice"); err != nil {
		t.Fatalf("ensureUserLogsDir: %v", err)
	}
	if err := ensureUserCLIPHP("alice", ""); err != nil {
		t.Fatalf("ensureUserCLIPHP: %v", err)
	}
	require.NoDirExists(t, filepath.Join(root, "alice", "logs"))
	require.NoDirExists(t, filepath.Join(root, "alice", ".jabali", "bin"))
}

func TestUserSliceEnsureRefusesMissingAccount(t *testing.T) {
	old, oldRoot := osUserExists, systemdRoot
	oldLocks := poolApplyLockDir
	poolApplyLockDir = filepath.Join(t.TempDir(), "run")
	osUserExists = func(string) bool { return false }
	root := t.TempDir()
	systemdRoot = func() string { return root }
	t.Cleanup(func() { osUserExists, systemdRoot, poolApplyLockDir = old, oldRoot, oldLocks })
	params, _ := json.Marshal(userSliceEnsureParams{Username: "alice"})
	_, err := userSliceEnsureHandler(context.Background(), params)
	var ae *agentwire.AgentError
	require.ErrorAs(t, err, &ae)
	require.Equal(t, agentwire.CodeFailedPrecondition, ae.Code)
	entries, readErr := os.ReadDir(root)
	require.NoError(t, readErr)
	require.Empty(t, entries)
}

func TestUserLifecycleSharedLocksCanCoexist(t *testing.T) {
	lockDir := t.TempDir()
	old := poolApplyLockDir
	poolApplyLockDir = lockDir
	t.Cleanup(func() { poolApplyLockDir = old })
	a, err := acquireUserLifecycleLock("alice", false)
	require.NoError(t, err)
	b, err := acquireUserLifecycleLock("alice", false)
	require.NoError(t, err)
	require.NoError(t, a.Close())
	require.NoError(t, b.Close())
}
