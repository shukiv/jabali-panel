package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

var (
	containResolverListPath    = "/etc/jabali-panel/contained-users"
	containResolverPolicyPath  = "/etc/dbus-1/system.d/jabali-contained.conf"
	containResolverScriptDir   = "/usr/local/libexec/jabali"
	containResolverScriptPath  = "/usr/local/libexec/jabali/jabali-contained-resolver-acl"
	containResolverDropinDir   = "/etc/systemd/system/systemd-resolved.service.d"
	containResolverDropinPath  = "/etc/systemd/system/systemd-resolved.service.d/jabali-contained.conf"
	containResolverResolveDir  = "/run/systemd/resolve"
	containResolverResolveSock = "/run/systemd/resolve/io.systemd.Resolve"
)

const containResolverMaxUsers = 5000

// Both start true: a write may have been made before a crash or restart without its reload.
var (
	containReloadMu            sync.Mutex
	containDaemonReloadPending = true
	containDBusReloadPending   = true
)

type containResolverSyncParams struct {
	Users []containResolverSyncUser `json:"users"`
}

type containResolverSyncUser struct {
	UID      uint32 `json:"uid"`
	Username string `json:"username"`
}

type containResolverSyncResponse struct {
	Users         int      `json:"users"`
	ACLAdded      int      `json:"acl_added"`
	ACLRemoved    int      `json:"acl_removed"`
	DBusChanged   bool     `json:"dbus_changed"`
	DropinChanged bool     `json:"dropin_changed"`
	Warnings      []string `json:"warnings"`
}

func containResolverSyncHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p containResolverSyncParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}

	if len(p.Users) > containResolverMaxUsers {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("too many users: %d (max %d)", len(p.Users), containResolverMaxUsers),
		}
	}

	uidSeen := map[uint32]bool{}
	nameSeen := map[string]bool{}
	var entries []containResolverSyncUser
	for i, u := range p.Users {
		if !userSliceUsernameRegex.MatchString(u.Username) {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: fmt.Sprintf("invalid username %q (entry %d): must match ^[a-z][a-z0-9_-]{0,31}$", u.Username, i),
			}
		}
		uid := u.UID
		if _, err := verifyOwnedUser(ctx, u.Username, &uid); err != nil {
			return nil, err
		}
		if u.UID >= 60000 {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: fmt.Sprintf("uid %d >= 60000 (entry %d)", u.UID, i),
			}
		}
		if uidSeen[u.UID] {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: fmt.Sprintf("duplicate uid %d (entry %d)", u.UID, i),
			}
		}
		if nameSeen[u.Username] {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: fmt.Sprintf("duplicate username %q (entry %d)", u.Username, i),
			}
		}
		uidSeen[u.UID] = true
		nameSeen[u.Username] = true
		entries = append(entries, u)
	}

	var resp containResolverSyncResponse
	resp.Users = len(p.Users)

	prevUIDs := readContainList()

	newUIDs := make([]uint32, 0, len(p.Users))
	for _, u := range p.Users {
		newUIDs = append(newUIDs, u.UID)
	}
	sort.Slice(newUIDs, func(i, j int) bool { return newUIDs[i] < newUIDs[j] })

	prevSet := map[uint32]bool{}
	for _, uid := range prevUIDs {
		prevSet[uid] = true
	}
	newSet := map[uint32]bool{}
	for _, uid := range newUIDs {
		newSet[uid] = true
	}

	var released []uint32
	for _, uid := range prevUIDs {
		if !newSet[uid] {
			released = append(released, uid)
		}
	}

	// Step 1: Write the list file.
	if err := writeContainList(newUIDs); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("write list file: %v", err)}
	}

	// Step 2: ACLs.
	dirExists := pathExists(containResolverResolveDir)
	sockExists := pathExists(containResolverResolveSock)
	if !dirExists {
		resp.Warnings = append(resp.Warnings, fmt.Sprintf("resolver directory %s does not exist; ACL not applied", containResolverResolveDir))
	}
	if !sockExists {
		resp.Warnings = append(resp.Warnings, fmt.Sprintf("resolver socket %s does not exist; ACL not applied", containResolverResolveSock))
	}
	resp.ACLAdded = len(newUIDs)
	resp.ACLRemoved = len(released)

	var aclErr error
	if dirExists && len(newUIDs) > 0 {
		if err := runSetfaclModify(ctx, containResolverResolveDir, newUIDs); err != nil {
			aclErr = err
		}
	}
	if sockExists && len(newUIDs) > 0 {
		if err := runSetfaclModify(ctx, containResolverResolveSock, newUIDs); err != nil {
			aclErr = err
		}
	}
	if dirExists && len(released) > 0 {
		if err := runSetfaclRemove(ctx, containResolverResolveDir, released); err != nil {
			aclErr = err
		}
	}
	if sockExists && len(released) > 0 {
		if err := runSetfaclRemove(ctx, containResolverResolveSock, released); err != nil {
			aclErr = err
		}
	}

	// Step 3: D-Bus policy.
	policyContent := renderDBusPolicy(p.Users)
	prevPolicy, _ := os.ReadFile(containResolverPolicyPath)
	dbusChanged := !bytes.Equal(prevPolicy, policyContent)
	resp.DBusChanged = dbusChanged
	if dbusChanged {
		if err := writeAtomic(containResolverPolicyPath, policyContent, 0644); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("write dbus policy: %v", err)}
		}
		markContainReloadPending(true, false)
	}

	// Step 4: Drop-in and script.
	dropinChanged := false
	dropinContent := []byte(renderDropin())
	if cur, err := os.ReadFile(containResolverDropinPath); err != nil || !bytes.Equal(cur, dropinContent) {
		if err := os.MkdirAll(containResolverDropinDir, 0755); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("create dropin dir: %v", err)}
		}
		if err := writeAtomic(containResolverDropinPath, dropinContent, 0644); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("write dropin: %v", err)}
		}
		markContainReloadPending(false, true)
		dropinChanged = true
	}

	scriptContent := renderACLScript(containResolverListPath, containResolverResolveDir, containResolverResolveSock)
	scriptChanged := false
	if cur, err := os.ReadFile(containResolverScriptPath); err != nil || !bytes.Equal(cur, []byte(scriptContent)) {
		if err := os.MkdirAll(containResolverScriptDir, 0755); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("create script dir: %v", err)}
		}
		if err := writeAtomic(containResolverScriptPath, []byte(scriptContent), 0755); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("write acl script: %v", err)}
		}
		markContainReloadPending(false, true)
		scriptChanged = true
	}

	if dropinChanged || scriptChanged {
		resp.DropinChanged = true
	}

	containReloadMu.Lock()
	doDaemon := dropinChanged || containDaemonReloadPending
	doDBus := dbusChanged || containDBusReloadPending
	containReloadMu.Unlock()

	if doDaemon {
		err := runDaemonReload(ctx)
		containReloadMu.Lock()
		containDaemonReloadPending = err != nil
		containReloadMu.Unlock()
		if err != nil {
			resp.Warnings = append(resp.Warnings, fmt.Sprintf("daemon-reload failed: %v", err))
		}
	}

	if doDBus {
		err := runDBusReload(ctx)
		containReloadMu.Lock()
		containDBusReloadPending = err != nil
		containReloadMu.Unlock()
		if err != nil {
			resp.Warnings = append(resp.Warnings, fmt.Sprintf("dbus reload failed: %v", err))
		}
	}

	if aclErr != nil {
		return &resp, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("setfacl failed: %v", aclErr)}
	}
	return &resp, nil
}

// markContainReloadPending marks a reload as owed right after its file was written, so an
// early return before the reload step cannot lose it. daemon/dbus select which flag to set.
func markContainReloadPending(dbus, daemon bool) {
	containReloadMu.Lock()
	if dbus {
		containDBusReloadPending = true
	}
	if daemon {
		containDaemonReloadPending = true
	}
	containReloadMu.Unlock()
}

func readContainList() []uint32 {
	data, err := os.ReadFile(containResolverListPath)
	if err != nil {
		return nil
	}
	var uids []uint32
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if uid, err := strconv.ParseUint(line, 10, 32); err == nil {
			uids = append(uids, uint32(uid))
		}
	}
	sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })
	return uids
}

func writeContainList(uids []uint32) error {
	var buf bytes.Buffer
	for _, uid := range uids {
		fmt.Fprintf(&buf, "%d\n", uid)
	}
	return writeAtomicSync(containResolverListPath, buf.Bytes(), 0600)
}

func writeAtomicSync(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".jabali-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

func runSetfaclModify(ctx context.Context, path string, uids []uint32) error {
	if len(uids) == 0 {
		return nil
	}
	parts := make([]string, 0, len(uids))
	for _, uid := range uids {
		parts = append(parts, fmt.Sprintf("u:%d:---", uid))
	}
	entryStr := strings.Join(parts, ",")
	return execCommandContext(ctx, "setfacl", "-m", entryStr, path).Run()
}

func runSetfaclRemove(ctx context.Context, path string, uids []uint32) error {
	if len(uids) == 0 {
		return nil
	}
	args := make([]string, 0, 2+len(uids))
	args = append(args, "-x")
	for _, uid := range uids {
		args = append(args, fmt.Sprintf("u:%d", uid))
	}
	args = append(args, path)
	return execCommandContext(ctx, "setfacl", args...).Run()
}

func runDaemonReload(ctx context.Context) error {
	return execCommandContext(ctx, "systemctl", "daemon-reload").Run()
}

func runDBusReload(ctx context.Context) error {
	return execCommandContext(ctx, "busctl", "call", "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "ReloadConfig").Run()
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func renderDBusPolicy(users []containResolverSyncUser) []byte {
	var buf bytes.Buffer
	buf.WriteString(`<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-BUS Bus Configuration 1.0//EN" "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
`)
	for _, u := range users {
		fmt.Fprintf(&buf, `  <policy user="%d"><deny send_destination="org.freedesktop.resolve1"/></policy>
`, u.UID)
	}
	buf.WriteString("</busconfig>\n")
	return buf.Bytes()
}

func renderDropin() string {
	return "[Service]\nExecStartPre=-/usr/local/libexec/jabali/jabali-contained-resolver-acl\nExecStartPost=-/usr/local/libexec/jabali/jabali-contained-resolver-acl\n"
}

func renderACLScript(listPath, resolveDir, resolveSock string) string {
	return fmt.Sprintf(`#!/bin/sh
set -u
if [ ! -f %s ]; then
    exit 0
fi
entries=""
while IFS= read -r l || [ -n "$l" ]; do
    case $l in
        ''|*[!0-9]*) continue;;
    esac
    if [ "$l" -lt 1000 ]; then
        continue
    fi
    entries="${entries}u:$l:---,"
done < %s
entries="${entries%%,}"
if [ -z "$entries" ]; then
    exit 0
fi
for p in %s %s; do
    if [ -e "$p" ]; then
        setfacl -m "$entries" "$p" || true
    fi
done
`, listPath, listPath, resolveDir, resolveSock)
}

func init() {
	Default.Register("contain.resolver.sync", containResolverSyncHandler)
}
