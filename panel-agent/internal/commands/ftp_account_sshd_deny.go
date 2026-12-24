package commands

import (
	"context"
	"os"
	"sort"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// ftpSyncPasswdPath is the passwd file the sshd sync and the tenant lock read to find
// every panel-owned alias.
var ftpSyncPasswdPath = "/etc/passwd"

// ftpSyncDenyPlan splits every panel-owned alias on the host by whether the
// desired set renders a Match block for it: aliases without one belong in the
// deny group, aliases with one must not be in it.
func ftpSyncDenyPlan(_ context.Context, rendered map[string]struct{}) (toDeny, toAllow []string) {
	passwd, err := os.ReadFile(ftpSyncPasswdPath)
	if err != nil {
		return nil, nil
	}
	owned, _ := classifyFtpAliases(string(passwd))
	for _, a := range owned {
		if _, ok := rendered[a.Username]; ok {
			toAllow = append(toAllow, a.Username)
		} else {
			toDeny = append(toDeny, a.Username)
		}
	}
	sort.Strings(toDeny)
	sort.Strings(toAllow)
	return toDeny, toAllow
}

// addAliasesToDenyGroup adds each alias that is not yet a member and returns
// the ones it added, so a failed sync can put membership back as it was.
func addAliasesToDenyGroup(ctx context.Context, names []string) ([]string, *agentwire.AgentError) {
	var added []string
	for _, n := range names {
		if in, _ := isUserInGroup(ctx, n, denyGroupName); in {
			continue
		}
		if aerr := addToDenyGroup(ctx, n); aerr != nil {
			return added, aerr
		}
		added = append(added, n)
	}
	return added, nil
}

// removeAliasesFromDenyGroup removes each alias that is a member.
func removeAliasesFromDenyGroup(ctx context.Context, names []string) *agentwire.AgentError {
	var first *agentwire.AgentError
	for _, n := range names {
		if in, _ := isUserInGroup(ctx, n, denyGroupName); !in {
			continue
		}
		if aerr := removeFromDenyGroup(ctx, n); aerr != nil && first == nil {
			first = aerr
		}
	}
	return first
}
