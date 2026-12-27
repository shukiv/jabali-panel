// os_users stage apply (GH #331 two-node drill): materialize the SOURCE
// host's tenant Linux users onto this box, add-missing-only. A promoted DR
// standby (or a disaster-restore target) starts with none of the tenant
// users — account creation is imperative at signup, not reconciled — so the
// account-data restore rsyncs into nothing and the reconciler's domain
// create loops on "unknown user" without this.
//
// Safety posture:
//   - never modifies an existing user, group, or password;
//   - a name that exists locally with a DIFFERENT uid/gid is skipped with a
//     warning (the operator must resolve that collision by hand);
//   - a wanted uid/gid already taken by another name is likewise skip+warn;
//   - password hashes are fed to `chpasswd -e` via stdin, never argv.
package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

// osUserEntry is one parsed passwd line.
type osUserEntry struct {
	Name, Home, Shell, Gecos string
	UID, GID                 int
}

// parsePasswdLine parses `name:x:uid:gid:gecos:home:shell`.
func parsePasswdLine(line string) (*osUserEntry, error) {
	f := strings.Split(line, ":")
	if len(f) != 7 {
		return nil, fmt.Errorf("malformed passwd line (%d fields)", len(f))
	}
	uid, err := strconv.Atoi(f[2])
	if err != nil {
		return nil, fmt.Errorf("uid %q: %w", f[2], err)
	}
	gid, err := strconv.Atoi(f[3])
	if err != nil {
		return nil, fmt.Errorf("gid %q: %w", f[3], err)
	}
	return &osUserEntry{Name: f[0], UID: uid, GID: gid, Gecos: f[4], Home: f[5], Shell: f[6]}, nil
}

// parseGroupLine parses `name:x:gid:member,member`.
func parseGroupLine(line string) (name string, gid int, members []string, err error) {
	f := strings.Split(line, ":")
	if len(f) != 4 {
		return "", 0, nil, fmt.Errorf("malformed group line (%d fields)", len(f))
	}
	gid, err = strconv.Atoi(f[2])
	if err != nil {
		return "", 0, nil, fmt.Errorf("gid %q: %w", f[2], err)
	}
	for _, m := range strings.Split(f[3], ",") {
		if m = strings.TrimSpace(m); m != "" {
			members = append(members, m)
		}
	}
	return f[0], gid, members, nil
}

// shadowHashes maps user → password hash from the bundle's shadow lines.
func shadowHashes(shadow []string) map[string]string {
	out := map[string]string{}
	for _, line := range shadow {
		f := strings.Split(line, ":")
		if len(f) >= 2 && f[0] != "" {
			out[f[0]] = f[1]
		}
	}
	return out
}

// applyOSUsersMerge reads <stageDir>/os_users.json and creates every group +
// user that does not exist locally, preserving uid/gid, shell, home path,
// and password hash. Group memberships are re-asserted additively at the
// end. Returns (applied, warnings); it never fails the whole restore.
func applyOSUsersMerge(ctx context.Context, stageDir string) ([]string, []string) {
	var applied, warnings []string
	src := filepath.Join(stageDir, "os_users.json")
	if _, err := os.Stat(src); err != nil {
		src = filepath.Join(stageDir, "stdin")
	}
	raw, err := os.ReadFile(src) // #nosec G304 — server-controlled stage dir
	if err != nil {
		return nil, []string{fmt.Sprintf("os_users: read blob: %v", err)}
	}
	var bundle osUsersBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return nil, []string{fmt.Sprintf("os_users: parse blob: %v", err)}
	}
	hashes := shadowHashes(bundle.Shadow)

	// Groups first — users reference their primary gid.
	var groups []wantedGroup
	groupNameByGID := map[int]string{}
	for _, line := range bundle.Group {
		name, gid, members, perr := parseGroupLine(line)
		if perr != nil {
			warnings = append(warnings, fmt.Sprintf("os_users: %v", perr))
			continue
		}
		groups = append(groups, wantedGroup{name: name, members: members})
		groupNameByGID[gid] = name
		if g, lerr := user.LookupGroup(name); lerr == nil {
			if g.Gid != strconv.Itoa(gid) {
				warnings = append(warnings,
					fmt.Sprintf("os_users: group %q exists with gid %s (source %d) — leaving as-is", name, g.Gid, gid))
			}
			continue
		}
		if g, lerr := user.LookupGroupId(strconv.Itoa(gid)); lerr == nil {
			warnings = append(warnings,
				fmt.Sprintf("os_users: gid %d already belongs to group %q — cannot create %q, skipped", gid, g.Name, name))
			continue
		}
		if out, cerr := execCommandContext(ctx, "groupadd", "-g", strconv.Itoa(gid), name).CombinedOutput(); cerr != nil {
			warnings = append(warnings, fmt.Sprintf("os_users: groupadd %s: %v (%s)", name, cerr, strings.TrimSpace(string(out))))
			continue
		}
		applied = append(applied, fmt.Sprintf("os_users: group %s (gid %d)", name, gid))
	}

	for _, line := range bundle.Passwd {
		e, perr := parsePasswdLine(line)
		if perr != nil {
			warnings = append(warnings, fmt.Sprintf("os_users: %v", perr))
			continue
		}
		if u, lerr := user.Lookup(e.Name); lerr == nil {
			if u.Uid != strconv.Itoa(e.UID) {
				warnings = append(warnings,
					fmt.Sprintf("os_users: user %q exists with uid %s (source %d) — restored files will carry the SOURCE uid; resolve by hand", e.Name, u.Uid, e.UID))
			}
			continue
		}
		if u, lerr := user.LookupId(strconv.Itoa(e.UID)); lerr == nil {
			warnings = append(warnings,
				fmt.Sprintf("os_users: uid %d already belongs to %q — cannot create %q, skipped", e.UID, u.Username, e.Name))
			continue
		}
		if why := refuseTenantOSUser(ctx, e, groupNameByGID); why != "" {
			warnings = append(warnings, fmt.Sprintf("os_users: user %q not created: %s", e.Name, why))
			continue
		}
		args := []string{
			"--no-create-home", // home layout is the sftp-chroot reconciler's job
			"--uid", strconv.Itoa(e.UID),
			"--home-dir", e.Home,
			"--shell", e.Shell,
			"--comment", e.Gecos,
		}
		if keep, warn := restorePrimaryGID(e.Name, e.GID, localGroupNameByID); keep {
			args = append(args, "--gid", strconv.Itoa(e.GID))
		} else {
			warnings = append(warnings, warn)
		}
		args = append(args, e.Name)
		if out, cerr := execCommandContext(ctx, "useradd", args...).CombinedOutput(); cerr != nil {
			warnings = append(warnings, fmt.Sprintf("os_users: useradd %s: %v (%s)", e.Name, cerr, strings.TrimSpace(string(out))))
			continue
		}
		// M12 sftp-chroot home shape: root-owned 0751 shell; the ssh-keys
		// reconciler + the account-restore rsync fill and finalize it.
		if merr := os.MkdirAll(e.Home, 0o751); merr != nil {
			warnings = append(warnings, fmt.Sprintf("os_users: mkdir %s: %v", e.Home, merr))
		}
		if h := hashes[e.Name]; h != "" && h != "*" && h != "!" {
			if aerr := runChpasswd(ctx, e.Name, h, true); aerr != nil {
				warnings = append(warnings, fmt.Sprintf("os_users: chpasswd %s: %s", e.Name, aerr.Message))
			}
		}
		applied = append(applied, fmt.Sprintf("os_users: user %s (uid %d)", e.Name, e.UID))
	}

	// Memberships last, additive only, both sides must exist by now.
	adds, mwarn := planMembershipRestores(groups, localUserExists, localGroupExists)
	warnings = append(warnings, mwarn...)
	for _, a := range adds {
		if out, cerr := execCommandContext(ctx, "usermod", "-aG", a.group, a.member).CombinedOutput(); cerr != nil {
			warnings = append(warnings, fmt.Sprintf("os_users: usermod -aG %s %s: %v (%s)", a.group, a.member, cerr, strings.TrimSpace(string(out))))
		}
	}
	return applied, warnings
}

// refuseTenantOSUser applies the hosting-account name rules to a restored
// user and returns why it must not be created, or "". The bundle also carries
// the panel's own service accounts (a system uid whose primary group is one of
// systemUsersGroupAllowlist: jabali, jabali-mail, pdns, ...), and those are
// restored on purpose under their reserved names, so they are not checked.
// A tenant's own group was created from the same bundle just before, so a
// group of the name with the user's own tenant-range gid is not a clash.
func refuseTenantOSUser(ctx context.Context, e *osUserEntry, groupNameByGID map[int]string) string {
	uidMin := int(readUIDMin())
	if _, svc := systemUsersGroupAllowlist[groupNameByGID[e.GID]]; svc && e.UID < uidMin {
		return ""
	}
	if aerr := checkNotReservedAccountName(e.Name); aerr != nil {
		return aerr.Message
	}
	if gid, exists := existingGroupGID(ctx, e.Name); exists && (gid != strconv.Itoa(e.GID) || e.GID < uidMin) {
		return "the name is used by a server group"
	}
	return ""
}

// wantedGroup is one group line from the bundle: its name and source members.
type wantedGroup struct {
	name    string
	members []string
}

// membershipAdd is one `usermod -aG group member` the restore runs.
type membershipAdd struct {
	group, member string
}

// installerManagedGroups are the privileged service groups whose members
// install.sh sets and its convergers keep (JAB-357). Each one is a grant:
//
//	jabali          the root Agent socket (/run/jabali/agent.sock) and the
//	                panel secrets under /etc/jabali-panel
//	jabali-sockets  the panel-api internal sockets and the Redis socket
//	jabali-mail     the Stalwart admin token and database password
//	pdns            the PowerDNS config carrying its database password
//	www-data        the shared web server group: docroots and homes are
//	                group www-data, so a hosting account in it could read
//	                every account's files (#430). install.sh adds only the
//	                panel service user (installerGroupMembers).
//
// The system backup captures these groups' /etc/group lines, member lists
// included. A restore must not re-add those members: a backup taken on a host
// that predates the JAB-351/357 fixes still lists jabali-webmail in jabali,
// and a tampered backup could list any local account. The target's own
// install.sh already set the right members.
var installerManagedGroups = map[string]struct{}{
	"jabali":         {},
	"jabali-sockets": {},
	"jabali-mail":    {},
	"pdns":           {},
	"www-data":       {},
}

// installerGroupMembers are the members install.sh itself puts in an
// installer-managed group; a restore may still add them.
var installerGroupMembers = map[string]map[string]struct{}{
	"www-data": {"jabali": {}},
}

// planMembershipRestores decides which source memberships the restore
// re-asserts. A membership is re-asserted only when both the member and the
// group exist locally by now, and never into an installer-managed group.
func planMembershipRestores(groups []wantedGroup, userExists, groupExists func(string) bool) (adds []membershipAdd, warnings []string) {
	for _, g := range groups {
		for _, m := range g.members {
			if !userExists(m) || !groupExists(g.name) {
				continue
			}
			if _, managed := installerManagedGroups[g.name]; managed {
				if _, installer := installerGroupMembers[g.name][m]; installer {
					adds = append(adds, membershipAdd{group: g.name, member: m})
					continue
				}
				warnings = append(warnings, fmt.Sprintf(
					"os_users: membership of %q in group %q not restored — install.sh manages that group's members (JAB-357)", m, g.name))
				continue
			}
			adds = append(adds, membershipAdd{group: g.name, member: m})
		}
	}
	return adds, warnings
}

// restorePrimaryGID reports whether useradd may create name with its source
// primary gid. When it may not, the warning says why and useradd creates a
// fresh usergroup instead.
func restorePrimaryGID(name string, gid int, groupNameByID func(gid string) (string, bool)) (keep bool, warning string) {
	group, ok := groupNameByID(strconv.Itoa(gid))
	if !ok {
		// Primary group missing (filtered out of the bundle or a collision
		// above) — let useradd create the usergroup.
		return false, fmt.Sprintf("os_users: user %q source gid %d absent — using a fresh usergroup", name, gid)
	}
	if _, managed := installerManagedGroups[group]; managed && group != name {
		// A primary group is a membership too: a restored user whose source
		// gid is jabali's here would reach the root Agent socket's directory.
		// The group's own service account (user jabali-mail in group
		// jabali-mail) is not a grant and keeps it.
		return false, fmt.Sprintf(
			"os_users: user %q source gid %d is group %q here — not used as a primary group (JAB-357); using a fresh usergroup", name, gid, group)
	}
	return true, ""
}

func localUserExists(name string) bool {
	_, err := user.Lookup(name)
	return err == nil
}

func localGroupExists(name string) bool {
	_, err := user.LookupGroup(name)
	return err == nil
}

func localGroupNameByID(gid string) (string, bool) {
	g, err := user.LookupGroupId(gid)
	if err != nil {
		return "", false
	}
	return g.Name, true
}
