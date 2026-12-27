package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/fsperm"
	"golang.org/x/sys/unix"
)

// GH #1145 / JAB-252 + JAB-253 — TRUE (separate-uid) isolation for an FTP/SFTP
// subaccount.
//
// The legacy model (ftp_account.go) makes a subaccount a same-uid alias
// chrooted to the tenant home: an SFTP credential scoped to a sub-dir can `..`
// out to the whole account (JAB-252), and a mutable-home symlink escapes the
// vsftpd chroot (JAB-253). An ISOLATED subaccount instead gets:
//
//   - its OWN uid (allocated monotonically by the panel, never reused) and its
//     own primary group — kernel identity separation from the tenant AND from
//     sibling subaccounts;
//   - a ROOT-OWNED jail dir (/var/lib/jabali-ftp-jails/<tenant>/<label>,
//     root:<sub gid> 0750, under a 0711 root:root chain) whose ONLY writable content is the selected sub-tree,
//     bind-mounted in at a root-owned mountpoint. The jail satisfies sshd's
//     root-owned-chroot-chain rule AND vsftpd's secure-chroot rule, so it is
//     the chroot for BOTH protocols; `..` from the mountpoint hits the empty
//     root-owned jail root, never a sibling or ancestor;
//   - POSIX ACLs granting the sub-uid AND the tenant-uid rwX on the exposed
//     sub-tree (with default ACLs so new files inherit), so the tenant keeps
//     managing files the sub writes under its own uid;
//   - a per-uid disk quota (the split allocation) so a separate uid cannot
//     escape the tenant's package quota and fill the disk.
//
// The mount is a plain bind mount created by the agent. The agent runs as root
// in the HOST mount namespace (install.sh keeps PrivateTmp / ProtectKernel* /
// PrivateMounts OFF for it — proven on jabalitests), so the bind mount is
// host-global and visible to a fresh sshd/vsftpd login with no namespace-escape
// machinery. It does NOT survive reboot; the panel reconciler re-establishes it
// each tick (DB-is-truth, ftpaccount.ensure_jail). There is no boot-time unit,
// so after a reboot an isolated account cannot log in until the first tick.

// ftpJailRootDefault is the parent of every per-subaccount jail. Root-owned,
// outside any tenant-writable tree.
const ftpJailRootDefault = "/var/lib/jabali-ftp-jails"

// ftpJailChown is the chown seam for the jail chain (tests run unprivileged).
var ftpJailChown = os.Chown

// ftpACLSpec is the setfacl entry list for an isolated sub-tree: the sub-uid and
// tenant-uid get rwX, everyone else nothing (o::---, also in the default ACL, so
// new files are never other-readable whatever the writer's umask).
func ftpACLSpec(subUID uint32, tenantUID int) string {
	return fmt.Sprintf("u:%d:rwX,u:%d:rwX,o::---", subUID, tenantUID)
}

// ftpGrantACL applies the access and default ACLs recursively on the tenant-side
// folder. The walk runs as the account owner (never root): the tree is
// tenant-controlled, and setfacl follows a path, so a tree swapped mid-walk could
// otherwise make a root walk touch files outside it. As the owner it can only
// change what the owner could already change. Files the owner does not own make
// setfacl exit non-zero after doing the rest; that is logged, not fatal. A
// failure to start the command is an error.
func ftpGrantACL(ctx context.Context, path string, subUID uint32, tenantUID, tenantGID int) *agentwire.AgentError {
	spec := ftpACLSpec(subUID, tenantUID)
	for _, flag := range []string{"-R", "-dR"} {
		cmd := execCommandContext(ctx, "setpriv",
			"--reuid="+strconv.Itoa(tenantUID), "--regid="+strconv.Itoa(tenantGID), "--clear-groups",
			"--", "setfacl", flag, "-m", spec, "--", path)
		cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
		out, err := cmd.CombinedOutput()
		if err == nil {
			continue
		}
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("setfacl %s %q: %v", flag, path, err)}
		}
		lines := strings.SplitN(strings.TrimSpace(string(out)), "\n", 4)
		if len(lines) > 3 {
			lines = lines[:3]
		}
		slog.Warn("ftp: setfacl did not cover every entry", "flag", flag, "path", path, "error", err, "stderr", strings.Join(lines, "; "))
	}
	return nil
}

// ftpSubaccountGID returns the primary gid of an isolated subaccount.
func ftpSubaccountGID(username string) (int, error) {
	u, err := user.Lookup(username)
	if err != nil {
		return 0, fmt.Errorf("lookup %q: %w", username, err)
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return 0, fmt.Errorf("gid of %q: %w", username, err)
	}
	return gid, nil
}

// ftpApplyJailModes sets the jail chain: <root> and <root>/<tenant> root:root
// 0711 (traverse only), the <label> jail dir root:<subGID> 0750 (the sub-account
// enters through its own group; still root-owned and not group/other-writable,
// so sshd/vsftpd accept it as a chroot). The data mountpoint is left alone:
// once mounted it is the tenant's directory.
func ftpApplyJailModes(jail string, subGID int) error {
	tenantDir := filepath.Dir(jail)
	for _, d := range []string{filepath.Dir(tenantDir), tenantDir} {
		if err := ftpJailChown(d, 0, 0); err != nil {
			return fmt.Errorf("chown jail chain %q: %w", d, err)
		}
		if err := os.Chmod(d, 0o711); err != nil {
			return fmt.Errorf("chmod jail chain %q: %w", d, err)
		}
	}
	if err := ftpJailChown(jail, 0, subGID); err != nil {
		return fmt.Errorf("chown jail %q: %w", jail, err)
	}
	if err := os.Chmod(jail, 0o750); err != nil {
		return fmt.Errorf("chmod jail %q: %w", jail, err)
	}
	return nil
}

// ftpJailMountpoint is the fixed name of the bind-mount target inside each
// jail. The session start dir is always "/<ftpJailMountpoint>".
const ftpJailMountpoint = "data"

// isolatedPasswdHome is the /etc/passwd home written for an isolated subaccount.
// The "/./" marker (honoured by vsftpd's passwd_chroot_enable=YES, install.sh)
// splits the string into the chroot root — the root-owned jail — and the
// post-chroot start dir, the bind-mounted "/<ftpJailMountpoint>". This gives a
// plain-FTP login the same landing dir sshd gives via `internal-sftp -d /data`
// (GH #1720); vsftpd has no per-user start dir of its own and would otherwise
// dump the user at the empty jail root. It is built literally, NOT with
// filepath.Join, which would collapse the "/./" and destroy the marker.
func isolatedPasswdHome(jailPath string) string {
	return jailPath + "/./" + ftpJailMountpoint
}

// isolatedHomeNeedsRehome reports whether an isolated subaccount's current
// /etc/passwd home must be rewritten to the GH #1720 "/./" landing form. An
// account created before the fix carries the bare jail root and needs the
// re-home; one already carrying the marker does not. ensure_jail runs this
// every reconcile tick so pre-fix accounts self-heal fleet-wide.
func isolatedHomeNeedsRehome(currentHome, jailPath string) (want string, need bool) {
	want = isolatedPasswdHome(jailPath)
	return want, currentHome != want
}

// vsftpdConfPath is the rendered vsftpd config, overridable in tests.
func vsftpdConfPath() string {
	if p := os.Getenv("JABALI_VSFTPD_CONF"); p != "" {
		return p
	}
	return "/etc/vsftpd.conf"
}

// vsftpdHonoursPasswdChroot reports whether the host's vsftpd enables
// passwd_chroot_enable — i.e. whether a "/./" marker in a passwd home is honoured
// as a chroot split (jail root before the marker, start dir after). It gates the
// GH #1720 re-home: when the directive is absent (a host that has not run the
// install converge_vsftpd_passwd_chroot yet, or a hand-edited conf), re-homing an
// isolated account to the "/./" form would instead make vsftpd chroot into the
// tenant-writable /data — a downgrade of the isolation floor. Fail closed: any
// read error or a missing directive returns false, leaving the safe bare-jail home.
func vsftpdHonoursPasswdChroot() bool {
	b, err := os.ReadFile(vsftpdConfPath())
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "passwd_chroot_enable=YES" {
			return true
		}
	}
	return false
}

// ftpSubaccountUIDMin is the floor of the reserved, never-reused uid range for
// isolated subaccounts (must match migration 000267's allocator base). 1e9 is
// ABOVE the rootless-container subuid delegation ceiling (SUB_UID_MAX, 6.001e8
// on Debian/Ubuntu) — a uid inside the subuid span (100000..SUB_UID_MAX) would
// share host identity + quota with a tenant's user-namespace mapping. The agent
// re-checks this floor — it never trusts the panel's allocated uid blindly.
const ftpSubaccountUIDMin = 1000000000

func ftpJailRoot() string {
	if p := os.Getenv("JABALI_FTP_JAIL_ROOT"); p != "" {
		return p
	}
	return ftpJailRootDefault
}

// ftpJailPathFor derives the canonical jail path for a subaccount. The panel
// stores and sends the same value (jail_path); the agent re-derives and
// requires an exact match so a caller can never point the chroot elsewhere.
func ftpJailPathFor(tenant *ftpTenant, username string) string {
	return filepath.Join(ftpJailRoot(), tenant.Username, username)
}

// validateIsolatedCreate re-validates every panel-supplied field for the
// isolated path. The agent never trusts the panel just because it is localhost.
func validateIsolatedCreate(p ftpAccountCreateParams, tenant *ftpTenant) *agentwire.AgentError {
	if p.UID < ftpSubaccountUIDMin {
		return &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("isolated uid %d is below the reserved floor %d", p.UID, ftpSubaccountUIDMin),
		}
	}
	if int(p.UID) == tenant.UID {
		return &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("isolated uid %d collides with the tenant uid", p.UID),
		}
	}
	if p.QuotaMB == 0 {
		// An unlimited separate uid escapes the tenant's package quota and can
		// fill the disk — the disk-fill hole the split allocation closes.
		return &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "isolated account requires a non-zero quota_mb (unlimited separate uid = disk-fill hole)",
		}
	}
	if p.QuotaMount == "" {
		return &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "isolated account requires quota_mount for per-uid setquota",
		}
	}
	// The panel-supplied jail_path must be EXACTLY the canonical path — no
	// caller-chosen chroot root.
	want := ftpJailPathFor(tenant, p.Username)
	if p.JailPath != want {
		return &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("jail_path %q is not the canonical jail %q", p.JailPath, want),
		}
	}
	return nil
}

// provisionIsolatedJail builds the full isolated account: jail skeleton, bind
// mount, own-uid user, ACL grant, and per-uid quota. It returns a rollback that
// undoes every step performed so far; the caller runs it on any later failure.
// The mountpoint-relative start dir is always "/<ftpJailMountpoint>".
func provisionIsolatedJail(ctx context.Context, tenant *ftpTenant, p ftpAccountCreateParams) (rollback func(), aerr *agentwire.AgentError) {
	if aerr := validateIsolatedCreate(p, tenant); aerr != nil {
		return nil, aerr
	}
	// Preflight the host precondition BEFORE any mutation: an isolated account
	// gets a per-uid setquota cap, which fails on a mount that has no filesystem
	// quota (the disk-quota module was never installed — GH #1053, altomarketing).
	// Discovering that at the setquota step (5) would leave a half-built jail to
	// tear down and surface as an opaque "internal"; failing fast here returns an
	// actionable code the panel maps to "enable disk quota, or create a shared
	// account".
	if !quotaEnabledOn(ctx, p.QuotaMount) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeFailedPrecondition,
			Message: fmt.Sprintf("filesystem disk quota is not enabled on %s — isolated FTP accounts need it for their per-account disk cap. Enable the disk-quota module, or create a shared account instead.", p.QuotaMount),
		}
	}

	jail := p.JailPath
	mountpoint := filepath.Join(jail, ftpJailMountpoint)

	var undo []func()
	rollback = func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}
	fail := func(e *agentwire.AgentError) (func(), *agentwire.AgentError) {
		rollback()
		return nil, e
	}

	// 1. Root-owned jail skeleton (root:root 0755). MkdirAll is safe here —
	// the jail root is outside any tenant-writable tree, so no symlink race.
	if err := os.MkdirAll(mountpoint, 0o755); err != nil {
		return fail(&agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("create jail %q: %v", mountpoint, err)})
	}
	// Single undo for the whole jail+mount: teardownIsolatedJail unmounts
	// safely (blind unmount-until-EINVAL) BEFORE removing the tree, so
	// rollback can never RemoveAll through a live bind mount into tenant data.
	undo = append(undo, func() { _ = teardownIsolatedJail(ctx, jail) })
	if err := os.Chown(jail, 0, 0); err != nil {
		return fail(&agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("chown jail %q root: %v", jail, err)})
	}
	// Mountpoint must be root-owned too: a failed/absent mount then exposes an
	// EMPTY root-owned dir, never tenant data by accident (fail-closed).
	if err := os.Chown(mountpoint, 0, 0); err != nil {
		return fail(&agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("chown mountpoint %q root: %v", mountpoint, err)})
	}

	// 2. Bind-mount the selected sub-tree into the jail (host namespace).
	// CRITICAL (JAB-251-class): the tenant home is tenant-writable, so the
	// selected pathname must NOT be re-resolved at mount time — a swapped
	// symlink component would bind an arbitrary directory (e.g. /etc) into the
	// jail. Open the dir escape-proof via openat2(RESOLVE_BENEATH) and pin it
	// by fd, then bind the fd's inode through /proc/self/fd. The kernel
	// resolves the magic symlink to the pinned inode with no pathname walk.
	scope, serr := filesafe.NewScope(tenant.Username, tenant.Username, []string{tenant.HomeDir})
	if serr != nil {
		return fail(&agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("home scope for %q: %v", tenant.HomeDir, serr)})
	}
	srcFd, oerr := scope.OpenDirInScope(p.HomePath)
	if oerr != nil {
		return fail(&agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("confined open of selected dir %q: %v", p.HomePath, oerr)})
	}
	defer srcFd.Close()
	srcMagic := fmt.Sprintf("/proc/self/fd/%d", srcFd.Fd())
	if err := syscall.Mount(srcMagic, mountpoint, "", syscall.MS_BIND, ""); err != nil {
		return fail(&agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("bind-mount selected dir -> %q: %v", mountpoint, err)})
	}

	// 3. Own-uid user (NO --non-unique), own primary group, nologin, GECOS
	// marker. --no-create-home: the jail already exists.
	//
	// GH #1720: the passwd home carries a "/./" marker (isolatedPasswdHome) so
	// vsftpd — with passwd_chroot_enable=YES (install.sh) — chroots to the
	// root-owned jail root and then lands the session in the bind-mounted /data,
	// matching the start dir sshd gives via `internal-sftp -d /data`. vsftpd has
	// no per-user start dir of its own; without the marker it dumps the user at
	// the empty, unwritable jail root, which reads as a locked directory. The
	// chroot is still the root-owned jail (the marker only sets where inside it
	// the session starts), so the "chroot for BOTH protocols is the jail" design
	// above holds. --no-create-home means useradd never touches the path.
	uidStr := strconv.FormatUint(uint64(p.UID), 10)
	useraddArgs := []string{
		"--uid", uidStr,
		"--user-group", // own primary group — member of NO tenant group
		"--home-dir", isolatedPasswdHome(jail),
		"--no-create-home",
		"--shell", "/usr/sbin/nologin",
		"--comment", ftpAliasGecosFor(tenant.Username),
		p.Username,
	}
	if out, err := execCommandContext(ctx, "useradd", useraddArgs...).CombinedOutput(); err != nil {
		return fail(&agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("useradd (isolated) %q: %v: %s", p.Username, err, strings.TrimSpace(string(out)))})
	}
	undo = append(undo, func() { _ = execCommandContext(ctx, "userdel", "-f", p.Username).Run() })
	// Jail chain modes: 0711 root:root above, root:<sub gid> 0750 on the jail.
	subGID, gerr := ftpSubaccountGID(p.Username)
	if gerr != nil {
		return fail(&agentwire.AgentError{Code: agentwire.CodeInternal, Message: gerr.Error()})
	}
	if err := ftpApplyJailModes(jail, subGID); err != nil {
		return fail(&agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()})
	}

	// 4. Apply ACLs by descriptor. The selected directory stays pinned by srcFd,
	// and PinTree passes pinned entries to setfacl through /proc/self/fd operands.
	spec := ftpACLSpec(p.UID, tenant.UID) // o::--- keeps other users out
	if err := setFTPJailACLs(ctx, srcFd, tenant, p, spec); err != nil {
		return fail(&agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("set jail ACLs %q: %v", mountpoint, err)})
	}

	// 5. Per-uid quota (the split cap). setquota block counts are 1KB units.
	blocks := strconv.FormatUint(uint64(p.QuotaMB)*1024, 10)
	if out, err := execCommandContext(ctx, "setquota", "-u", p.Username, blocks, blocks, "0", "0", p.QuotaMount).CombinedOutput(); err != nil {
		return fail(&agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("setquota (isolated) %q: %v: %s", p.Username, err, strings.TrimSpace(string(out)))})
	}

	return rollback, nil
}

var ftpACLBatchSize = 256

func ftpJailACLKeepUID(tenant *ftpTenant, p ftpAccountCreateParams) (func(uint32) bool, error) {
	passwd, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return nil, fmt.Errorf("read passwd: %w", err)
	}
	return ftpJailACLKeepUIDs(string(passwd), tenant, p), nil
}

func ftpJailACLKeepUIDs(passwd string, tenant *ftpTenant, p ftpAccountCreateParams) func(uint32) bool {
	kept := map[uint32]struct{}{uint32(tenant.UID): {}, p.UID: {}}
	for _, line := range strings.Split(passwd, "\n") {
		parts := strings.Split(line, ":")
		if len(parts) < 6 {
			continue
		}
		uid, err := strconv.ParseUint(parts[2], 10, 32)
		if err != nil || uid < ftpSubaccountUIDMin {
			continue
		}
		if ftpAliasOwnedBy(parts[4], int(uid), tenant) {
			kept[uint32(uid)] = struct{}{}
		}
	}
	return func(uid uint32) bool {
		_, ok := kept[uid]
		return ok
	}
}

func setFTPJailACLs(ctx context.Context, root *os.File, tenant *ftpTenant, p ftpAccountCreateParams, spec string) error {
	keep, err := ftpJailACLKeepUID(tenant, p)
	if err != nil {
		return err
	}
	return fsperm.PinTree(ctx, root, keep, ftpACLBatchSize, func(entries []fsperm.PinnedEntry) error {
		files := make([]*os.File, len(entries))
		args := []string{"LC_ALL=C", "setfacl", "-m", spec}
		for i, entry := range entries {
			files[i] = entry.File
			args = append(args, fmt.Sprintf("/proc/self/fd/%d", 3+i))
		}
		if err := runFTPSetfacl(ctx, files, args); err != nil {
			return err
		}

		dirs := make([]*os.File, 0, len(entries))
		defaultArgs := []string{"LC_ALL=C", "setfacl", "-d", "-m", spec}
		for _, entry := range entries {
			if !entry.Dir {
				continue
			}
			defaultArgs = append(defaultArgs, fmt.Sprintf("/proc/self/fd/%d", 3+len(dirs)))
			dirs = append(dirs, entry.File)
		}
		if len(dirs) == 0 {
			return nil
		}
		return runFTPSetfacl(ctx, dirs, defaultArgs)
	})
}

func runFTPSetfacl(ctx context.Context, files []*os.File, args []string) error {
	cmd := execCommandContext(ctx, envBin, args...)
	cmd.ExtraFiles = files
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("setfacl %s: %w: %s", strings.Join(args[1:], " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// quotaEnabledOn reports whether user disk quota is active on mount. `quotaon
// -pu` prints the current state without changing anything; a line containing
// "is on" means user quota is active.
//
// The exit code is deliberately IGNORED. On the fleet OS (Debian 13, observed
// live), `quotaon -p` does NOT exit 0 on success — it returns a non-zero status
// even when quota is fully enabled ("... is on (enforced)", exit 1), so the old
// `if err != nil { return false }` was a false negative that made every isolated
// FTP create fail its precondition and the panel's Isolated toggle read
// unavailable, despite `setquota` working. Parse the printed state instead.
//
// This does NOT relax the disk-fill guard: the precheck is only a fast, friendly
// fail — the authoritative cap is provisionIsolatedJail step 5's setquota, whose
// failure rolls the whole account back, so an uncapped isolated account can never
// exist regardless of this check. And the parse still fails closed on every
// error mode: a missing binary or a run error leaves empty/error output (no "is
// on"), and "is off" does not contain "is on".
func quotaEnabledOn(ctx context.Context, mount string) bool {
	out, _ := execCommandContext(ctx, "quotaon", "-pu", mount).CombinedOutput()
	return strings.Contains(string(out), "is on")
}

// ftpIsolationStatusHandler reports whether isolated FTP accounts can be
// provisioned on this host — i.e. filesystem disk quota is enabled on the
// panel's quota mount (GH #1171). The panel caches this to default the UI's
// "Isolated" toggle OFF where quota can't enforce the per-account cap, instead
// of defaulting on and failing at create time.
func ftpIsolationStatusHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		QuotaMount string `json:"quota_mount"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("invalid params: %v", err),
		}
	}
	return map[string]any{
		"available":   p.QuotaMount != "" && quotaEnabledOn(ctx, p.QuotaMount),
		"quota_mount": p.QuotaMount,
	}, nil
}

// isPathMounted reports whether path is currently a mount target, by scanning
// /proc/self/mountinfo (field 5 = mount point). Reliable on same-filesystem
// bind mounts where st_dev does not change at the mountpoint — the stat-based
// probe that the teardown bug taught us not to trust.
func isPathMounted(path string) (bool, error) {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		// Field 5 (index 4) is the mount point; mountinfo octal-escapes
		// space/tab/newline/backslash. Jail paths are validated to contain
		// none, but unescape for correctness against other mounts.
		if unescapeMountinfo(f[4]) == path {
			return true, nil
		}
	}
	return false, nil
}

func unescapeMountinfo(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	r := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	return r.Replace(s)
}

// ftpEnsureJailHandler (ftpaccount.ensure_jail) idempotently re-establishes an
// isolated account's bind mount when the jail exists but is unmounted — the
// post-reboot state (bind mounts are not persistent) and after a manual umount.
// The panel reconciler calls it every tick for isolated rows, so a reboot
// self-heals within one tick without a boot-time DB reader. It NEVER creates
// the account or the uid; those must already exist (a genuinely missing alias
// is the reconciler's recreate path, not this one).
func ftpEnsureJailHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		TenantUsername string `json:"tenant_username"`
		Username       string `json:"username"`
		HomePath       string `json:"home_path"`
		JailPath       string `json:"jail_path"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("failed to parse params: %v", err)}
	}
	tenant, aerr := resolveFtpTenant(p.TenantUsername)
	if aerr != nil {
		return nil, aerr
	}
	// Must be an existing isolated subaccount of this tenant.
	u, aerr := requireFtpSubaccount(tenant, p.Username)
	if aerr != nil {
		return nil, aerr
	}
	if uid, _ := strconv.Atoi(u.Uid); uid < ftpSubaccountUIDMin {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("account %q is not isolated (uid below reserved range)", p.Username)}
	}
	if p.JailPath != ftpJailPathFor(tenant, p.Username) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("jail_path %q is not the canonical jail", p.JailPath)}
	}
	// GH #1720: isolated accounts created before the "/./" landing fix carry a
	// bare-jail passwd home. Once the host gains passwd_chroot_enable=YES, vsftpd
	// finds no "/./" marker in that home and chroots to the whole jail root,
	// dumping the session at the empty, unwritable dir (the "locked directory"
	// the reporter saw). Re-home to the marker form so the next login lands in
	// /data — matching what the create path now writes and what sshd already
	// gives via `internal-sftp -d /data`. usermod -d (no -m) rewrites only the
	// passwd home field: it never moves files, and the change takes effect on the
	// next login, so live sessions are undisturbed. The reconciler calls this
	// every tick, so the whole fleet self-heals. Best effort: a transient usermod
	// failure must not block the mount reconcile below (the reboot self-heal) —
	// the next tick retries the re-home.
	if want, need := isolatedHomeNeedsRehome(u.HomeDir, p.JailPath); need {
		// Fail-closed gate: only re-home to the "/./" form on a host whose vsftpd
		// actually honours passwd_chroot_enable. Without it, the marker home makes
		// vsftpd chroot into the tenant-writable /data instead of the root-owned
		// jail root — an isolation-floor downgrade. The bare-jail home is the safe
		// current state, so skipping (and retrying next tick, once `jabali update`
		// has rendered the directive) never downgrades the boundary.
		if !vsftpdHonoursPasswdChroot() {
			slog.Warn("ftp: isolated subaccount needs the GH #1720 /data re-home but this host's vsftpd lacks passwd_chroot_enable=YES — leaving the bare-jail home (fail-closed; run `jabali update` to render the directive, then it self-heals next tick)",
				"account", p.Username)
		} else if out, err := execCommandContext(ctx, "usermod", "-d", want, p.Username).CombinedOutput(); err != nil {
			slog.Warn("ftp: usermod -d re-home of isolated subaccount failed — session still lands at the jail root until this succeeds (GH #1720; retried next reconcile tick)",
				"account", p.Username, "want_home", want, "err", err, "output", strings.TrimSpace(string(out)))
		}
	}
	subGID, gerr := ftpSubaccountGID(p.Username)
	if gerr != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: gerr.Error()}
	}
	return ensureIsolatedJail(ctx, tenant, p.HomePath, p.JailPath, subGID)
}

// ftpIsPathMounted is the mount probe seam for ensureIsolatedJail.
var ftpIsPathMounted = isPathMounted

// ensureIsolatedJail re-applies the jail modes, converges the exposed tree's
// permissions, then (re)establishes the bind mount when it is missing.
func ensureIsolatedJail(ctx context.Context, tenant *ftpTenant, homePath, jailPath string, subGID int) (any, error) {
	mountpoint := filepath.Join(jailPath, ftpJailMountpoint)
	// Jail chain modes first, on every tick: it fixes jails made with 0755.
	// Best effort — a failure is retried next tick and never blocks the mount.
	if err := ftpApplyJailModes(jailPath, subGID); err != nil {
		slog.Warn("ftp: jail chain modes not applied (retried next tick)", "jail", jailPath, "err", err)
	}
	mounted, err := ftpIsPathMounted(mountpoint)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("check mount %q: %v", mountpoint, err)}
	}
	if mounted {
		// Converge BEFORE the early return so the reconciler tick reaches
		// jails that are already mounted. Only the jail-side path is touched.
		ftpConvergeMountedTree(ctx, tenant, homePath, mountpoint)
		return map[string]any{"mounted": true, "changed": false}, nil
	}
	// Jail dir persists on disk across reboots; ensure the skeleton then rebind
	// the confined source (openat2 RESOLVE_BENEATH -> /proc/self/fd), same as
	// the create path.
	if err := os.MkdirAll(mountpoint, 0o755); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("ensure jail %q: %v", mountpoint, err)}
	}
	_ = ftpJailChown(mountpoint, 0, 0)
	scope, serr := filesafe.NewScope(tenant.Username, tenant.Username, []string{tenant.HomeDir})
	if serr != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("home scope: %v", serr)}
	}
	srcFd, oerr := scope.OpenDirInScope(homePath)
	if oerr != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("confined open of selected dir %q: %v", homePath, oerr)}
	}
	err = syscall.Mount(fmt.Sprintf("/proc/self/fd/%d", srcFd.Fd()), mountpoint, "", syscall.MS_BIND, "")
	srcFd.Close()
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("re-bind jail %q: %v", mountpoint, err)}
	}
	ftpConvergeMountedTree(ctx, tenant, homePath, mountpoint)
	return map[string]any{"mounted": true, "changed": true}, nil
}

// ftpWebGroup owns files under a docroot (see domain creation).
const ftpWebGroup = "www-data"

// ftpUnderDocroot reports whether the selected folder lives under a docroot
// (itself or its nearest existing parent in the tenant home is setgid with the
// web group) and returns the web group's gid. Read through the confined scope;
// nothing is changed through it.
func ftpUnderDocroot(tenant *ftpTenant, homePath string) (int, bool) {
	web, err := lookupGroup(ftpWebGroup)
	if err != nil {
		return 0, false
	}
	scope, serr := filesafe.NewScope(tenant.Username, tenant.Username, []string{tenant.HomeDir})
	if serr != nil {
		return 0, false
	}
	if gid, setgid, ok := ftpScopeDirGroup(scope, homePath); ok && setgid && gid == web {
		return web, true
	}
	gid, setgid, ok := ftpNearestDirGroup(scope, tenant.HomeDir, filepath.Dir(homePath))
	return web, ok && setgid && gid == web
}

// ftpConvergeMountedTree strips other-access from an already-built isolated
// folder (best effort, logged, retried next tick).
func ftpConvergeMountedTree(ctx context.Context, tenant *ftpTenant, homePath, mountpoint string) {
	webGID, underDocroot := ftpUnderDocroot(tenant, homePath)
	if err := ftpConvergeACL(ctx, mountpoint, webGID, underDocroot); err != nil {
		slog.Warn("ftp: isolated tree permissions not converged (retried next tick)", "mountpoint", mountpoint, "err", err)
	}
}

// ftpDefaultACLHasNoOther reports whether the mountpoint's default ACL already
// carries other::---.
func ftpDefaultACLHasNoOther(ctx context.Context, mountpoint string) bool {
	out, err := execCommandContext(ctx, "getfacl", "-d", "--omit-header", mountpoint).Output()
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) == "other::---" {
			return true
		}
	}
	return false
}

// ftpFchown is the fchown(2) seam for ftpConvergeACL (a test cannot chown to
// the web group without root).
var ftpFchown = unix.Fchown

// ftpConvergeACL drops other-access on the jail-side mountpoint ITSELF and
// nothing below it. The tenant and the sub-account write the tree, so root must
// not walk it by path (a swapped-in symlink would redirect chmod/chown/setfacl).
// The mountpoint is root-owned and a live mount point, so it cannot be swapped:
// it is opened O_NOFOLLOW|O_DIRECTORY and changed through that descriptor.
// Other tenants stop at this folder (no other bits); nginx traverses it through
// the web group and reads inner files through their own bits; new files get
// o::--- from the folder's default ACL. Under a docroot the group becomes the
// web group with setgid. chmod runs before setfacl: setfacl recomputes the ACL
// mask, so the sub-account and tenant entries keep rwx (a chmod after it would
// shrink the mask).
func ftpConvergeACL(ctx context.Context, mountpoint string, webGID int, underDocroot bool) error {
	fd, err := unix.Open(mountpoint, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open %q: %w", mountpoint, err)
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("stat %q: %w", mountpoint, err)
	}
	mode := uint32(0o750)
	if underDocroot {
		mode |= unix.S_ISGID
	}
	groupOK := !underDocroot || (int(st.Gid) == webGID && st.Mode&unix.S_ISGID != 0)
	if st.Mode&0o007 == 0 && groupOK && ftpDefaultACLHasNoOther(ctx, mountpoint) {
		return nil
	}
	if underDocroot {
		if err := ftpFchown(fd, -1, webGID); err != nil {
			return fmt.Errorf("chgrp %q: %w", mountpoint, err)
		}
	}
	if err := unix.Fchmod(fd, mode); err != nil {
		return fmt.Errorf("chmod %q: %w", mountpoint, err)
	}
	for _, args := range [][]string{{"-m", "o::---", mountpoint}, {"-d", "-m", "o::---", mountpoint}} {
		if out, err := execCommandContext(ctx, "setfacl", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("setfacl: %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// teardownIsolatedJail unmounts and removes a subaccount jail. Used by the
// create rollback, the delete verb, and the reconciler's fail-closed path.
// Idempotent. It NEVER touches the bind-mount SOURCE (tenant data) — only the
// jail overlay.
//
// CRITICAL data-safety invariant: on the fleet, /home is not a separate mount,
// so a bind mount is SAME-DEVICE — st_dev does not change at the mountpoint and
// there is no reliable stat-based "is it mounted" probe. We therefore unmount
// BLIND, looping until the kernel returns EINVAL ("not mounted"), and only
// RemoveAll once the mount is provably gone. If unmount fails for any other
// reason we abort WITHOUT removing — a stranded empty jail is recoverable by
// the reconciler; a RemoveAll that recurses through a live bind mount would
// delete the tenant's real files.
// ftpJailUnmount is the umount2(2) seam for teardownIsolatedJail — a package var
// so a test can drive the unprivileged-container errno (EPERM) without root.
var ftpJailUnmount = syscall.Unmount

func teardownIsolatedJail(ctx context.Context, jailPath string) *agentwire.AgentError {
	if jailPath == "" {
		return nil
	}
	mountpoint := filepath.Join(jailPath, ftpJailMountpoint)
	// Existence guard (GH #1226 / Nightly CI). A bind mount can only exist on a
	// mountpoint that EXISTS, so an absent mountpoint means there is nothing to
	// unmount — and we must not issue umount2() on it: an unprivileged caller
	// (a CI container without CAP_SYS_ADMIN) gets EPERM, not ENOENT, because the
	// kernel checks the capability before the path, turning this idempotent
	// teardown into a hard failure. This is a pure EXISTENCE check on a fixed
	// path — NOT the unreliable "is it mounted" stat-probe the blind loop below
	// deliberately avoids: a mountpoint that EXISTS is still unmounted blind, so
	// the same-device data-safety invariant is untouched.
	switch _, statErr := os.Lstat(mountpoint); {
	case statErr == nil:
		// MNT_DETACH: lazy unmount removes the mount from the tree immediately
		// (new lookups see the underlying empty dir) even if a session holds
		// it, so the subsequent RemoveAll cannot descend into the source.
		for {
			err := ftpJailUnmount(mountpoint, syscall.MNT_DETACH)
			if err == nil {
				continue // detached one layer; loop for any stacked binds
			}
			// EINVAL = not a mountpoint (anymore); ENOENT = it vanished mid-
			// teardown. Both mean "nothing mounted here" — safe to remove.
			if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOENT) {
				break
			}
			return &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("unmount jail %q: %v", mountpoint, err)}
		}
	case errors.Is(statErr, os.ErrNotExist):
		// Mountpoint absent — nothing mounted. Fall through to RemoveAll, which
		// is itself a no-op when jailPath is also absent (the common idempotent
		// "delete an account that was never provisioned" path).
	default:
		return &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("stat jail mountpoint %q: %v", mountpoint, statErr)}
	}
	if err := os.RemoveAll(jailPath); err != nil {
		return &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("remove jail %q: %v", jailPath, err)}
	}
	return nil
}
