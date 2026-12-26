package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// sysPoolRoots points every pool root at temp dirs and seeds a system pool's
// files in each, so a verb that touches them is caught.
type sysPoolRoots struct{ sysDir, pins, fpm, php string }

func newSysPoolRoots(t *testing.T, slug string) sysPoolRoots {
	t.Helper()
	r := sysPoolRoots{sysDir: t.TempDir(), pins: t.TempDir(), fpm: t.TempDir(), php: t.TempDir()}
	oldRoot, oldPins, oldPHP := systemdRoot, userPhpverDir, phpEtcRoot
	systemdRoot = func() string { return r.sysDir }
	userPhpverDir = r.pins
	phpEtcRoot = r.php
	t.Cleanup(func() { systemdRoot, userPhpverDir, phpEtcRoot = oldRoot, oldPins, oldPHP })
	t.Setenv("JABALI_FPM_CONFIG_ROOT", r.fpm)
	t.Setenv("JABALI_PHP_VER_PIN_ROOT", r.pins)
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "1")
	stubRunCmd(t)
	for _, f := range r.files(slug) {
		require.NoError(t, os.MkdirAll(filepath.Dir(f), 0o755))
		require.NoError(t, os.WriteFile(f, []byte("system"), 0o644))
	}
	return r
}

func (r sysPoolRoots) files(slug string) []string {
	return []string{
		filepath.Join(r.pins, slug),
		filepath.Join(r.fpm, slug+".conf"),
		filepath.Join(r.php, "8.4", "fpm", "pool.d", "jabali-"+slug+".conf"),
		filepath.Join(r.sysDir, "jabali-fpm@"+slug+".service.d", "slice.conf"),
	}
}

func (r sysPoolRoots) requireUntouched(t *testing.T, slug string) {
	t.Helper()
	for _, f := range r.files(slug) {
		b, err := os.ReadFile(f)
		require.NoError(t, err, "system pool file removed: %s", f)
		require.Equal(t, "system", string(b), f)
	}
	entries, _ := os.ReadDir(r.sysDir)
	for _, e := range entries {
		require.True(t, strings.Contains(e.Name(), slug), "unexpected file written: %s", e.Name())
	}
}

func requireServerPoolRefusal(t *testing.T, err error) {
	t.Helper()
	var ae *agentwire.AgentError
	require.ErrorAs(t, err, &ae)
	assert.Equal(t, agentwire.CodeInvalidArgument, ae.Code)
	assert.Contains(t, ae.Message, "server pool")
}

func TestSystemPoolVerbsRefuseSystemSlug(t *testing.T) {
	r := newSysPoolRoots(t, "pma")
	ctx := context.Background()

	apply, _ := json.Marshal(phpPoolApplyParams{Username: "pma", PHPVersion: "8.4"})
	_, err := phpPoolApplyHandler(ctx, apply)
	requireServerPoolRefusal(t, err)

	rm, _ := json.Marshal(phpPoolRemoveParams{Username: "pma"})
	_, err = phpPoolRemoveHandler(ctx, rm)
	requireServerPoolRefusal(t, err)

	cpu, _ := json.Marshal(phpPoolCPUParams{Username: "pma", Masters: []phpPoolCPUMaster{{Slug: "pma", CPUQuotaPercent: 50}}})
	_, err = phpPoolCPUHandler(ctx, cpu)
	requireServerPoolRefusal(t, err)

	ens, _ := json.Marshal(userSliceEnsureParams{Username: "pma"})
	_, err = userSliceEnsureHandler(ctx, ens)
	requireServerPoolRefusal(t, err)

	r.requireUntouched(t, "pma")
}

// user.delete of an account that shares a system pool's name removes the OS
// account as before but never a system-pool file.
func TestUserDeleteTeardownSkipsSystemSlugFiles(t *testing.T) {
	r := newSysPoolRoots(t, "pma")
	ctx := context.Background()

	reapUserFPMPools(ctx, "pma")
	slice, _ := json.Marshal(map[string]string{"username": "pma"})
	_, err := userSliceRemoveHandler(ctx, slice)
	require.NoError(t, err)

	r.requireUntouched(t, "pma")
}

func TestBackfillUserCLIPHPSkipsSystemPoolPin(t *testing.T) {
	newSysPoolRoots(t, "pma")
	var buf bytes.Buffer
	BackfillUserCLIPHP(slog.New(slog.NewTextHandler(&buf, nil)))
	assert.Contains(t, buf.String(), "skipping system pool pin")
	assert.Contains(t, buf.String(), "pma")
}

// fakeExec records every command; id fails (no such user) and getent reports
// the group, so user.create must refuse before it changes anything.
func fakeExecGroup(t *testing.T, group string) (calls *[]string) {
	t.Helper()
	var mu sync.Mutex
	var rec []string
	old := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		mu.Lock()
		rec = append(rec, name+" "+strings.Join(args, " "))
		mu.Unlock()
		switch name {
		case "id":
			return exec.Command("false")
		case "getent":
			if len(args) == 2 && args[0] == "group" && args[1] == group {
				return exec.Command("echo", group+":x:998:")
			}
			return exec.Command("false")
		}
		return exec.Command("true")
	}
	t.Cleanup(func() { execCommandContext = old })
	return &rec
}

func TestUserCreateRefusesNameOfExistingGroup(t *testing.T) {
	calls := fakeExecGroup(t, "sharedgrp")
	params, _ := json.Marshal(userCreateParams{Username: "sharedgrp", HomeDir: "/home/sharedgrp", Shell: sshTenantShell})
	_, err := userCreateHandler(context.Background(), params)

	var ae *agentwire.AgentError
	require.ErrorAs(t, err, &ae)
	assert.Equal(t, agentwire.CodeInvalidArgument, ae.Code)
	assert.Contains(t, ae.Message, "server group")
	for _, c := range *calls {
		assert.False(t, strings.HasPrefix(c, "useradd"), "useradd ran: %s", c)
		assert.False(t, strings.HasPrefix(c, "systemctl"), "worker unit removal ran: %s", c)
	}
}

func TestUserCreateRefusesNewReservedNames(t *testing.T) {
	fakeExecGroup(t, "none")
	for _, name := range []string{"pma", "docker", "staff", "ftp", "jabalix"} {
		params, _ := json.Marshal(userCreateParams{Username: name, HomeDir: "/home/" + name, Shell: sshTenantShell})
		_, err := userCreateHandler(context.Background(), params)
		var ae *agentwire.AgentError
		require.ErrorAs(t, err, &ae, name)
		assert.Equal(t, agentwire.CodePermissionDenied, ae.Code, name)
	}
}

// An existing account whose name is reserved only for NEW accounts keeps its
// SSH operations, containment and delete.
func TestExistingAccountWithNewlyReservedNameStaysManageable(t *testing.T) {
	oldLookup, oldPath := currentOwnedUID, loginDefsPath
	defs := filepath.Join(t.TempDir(), "login.defs")
	require.NoError(t, os.WriteFile(defs, []byte("UID_MIN 1000\n"), 0o600))
	loginDefsPath = defs
	currentOwnedUID = func(context.Context, string) (uint32, error) { return 1500, nil }
	t.Cleanup(func() { currentOwnedUID, loginDefsPath = oldLookup, oldPath })

	uid := uint32(1500)
	for _, name := range []string{"staff", "ftp", "jabalix"} {
		assert.Nil(t, requireTenantAccount(context.Background(), name, &uid), name)
		_, err := verifyOwnedUser(context.Background(), name, &uid)
		assert.NoError(t, err, name)
	}
}
