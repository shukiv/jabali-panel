package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// install.sh converges Stalwart's built-in User role on every install and
// update (GH #1581). The mail server checks a mailbox's API keys itself, not
// against the panel, so they kept working after the panel changed the
// password, disabled the mailbox or suspended its owner; the panel offers no
// use for them, so the role may not create or use them. App passwords stay
// allowed: the webmail's sign-in from the panel ("Open webmail", admin
// impersonation) creates one for the mailbox through the master user, and
// the panel removes them itself when it changes a password.

// converge_stalwart_user_role_lockdown sends {base,passkeys,v13}; a Stalwart
// before 1.3 gets {base,passkeys}, one before 1.1 (no passkeys) {base} alone.
var (
	shRoleBaseRe     = regexp.MustCompile(`local base='([^']*)'`)
	shRolePasskeysRe = regexp.MustCompile(`local passkeys='([^']*)'`)
	shRoleV13Re      = regexp.MustCompile(`local v13='([^']*)'`)
)

func userRolePermSet(t *testing.T, re *regexp.Regexp) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRootT(t), "install.sh"))
	if err != nil {
		t.Fatalf("read install.sh: %v", err)
	}
	m := re.FindSubmatch(raw)
	if m == nil {
		t.Fatalf("install.sh: no match for %s", re)
	}
	var set map[string]bool
	if err := json.Unmarshal([]byte("{"+string(m[1])+"}"), &set); err != nil {
		t.Fatalf("%s is not a JSON object body: %v", re, err)
	}
	return set
}

// userRoleDisabledPermissions is the set a Stalwart 1.3 gets.
func userRoleDisabledPermissions(t *testing.T) map[string]bool {
	t.Helper()
	got := userRolePermSet(t, shRoleBaseRe)
	for _, re := range []*regexp.Regexp{shRolePasskeysRe, shRoleV13Re} {
		for p, v := range userRolePermSet(t, re) {
			got[p] = v
		}
	}
	return got
}

// A passkey signs in without the password or the second factor, and Stalwart
// checks it itself: like an API key, it outlives a password change, a disabled
// mailbox and a suspended owner.
func TestUserRole_DisablesPasskeys(t *testing.T) {
	got := userRoleDisabledPermissions(t)
	for _, p := range []string{"sysPasskeyCreate", "sysPasskeyUpdate", "sysPasskeyGet", "sysPasskeyQuery", "sysPasskeyDestroy"} {
		if !got[p] {
			t.Errorf("User role does not disable %s", p)
		}
	}
}

// The fallback for a Stalwart without passkeys must still carry everything
// else: only the passkey names may be missing from it.
func TestUserRole_FallbackSetDropsOnlyPasskeys(t *testing.T) {
	for p := range userRolePermSet(t, shRoleBaseRe) {
		if strings.HasPrefix(p, "sysPasskey") {
			t.Errorf("base set names %s: a Stalwart before 1.1 refuses the whole patch", p)
		}
	}
	for p := range userRolePermSet(t, shRolePasskeysRe) {
		if !strings.HasPrefix(p, "sysPasskey") {
			t.Errorf("passkeys set names %s: the fallback would drop it", p)
		}
	}
}

func TestUserRole_DisablesAPIKeys(t *testing.T) {
	got := userRoleDisabledPermissions(t)
	for _, p := range []string{"sysApiKeyCreate", "sysApiKeyUpdate", "sysApiKeyGet", "sysApiKeyQuery", "sysApiKeyDestroy"} {
		if !got[p] {
			t.Errorf("User role does not disable %s", p)
		}
	}
}

// The GH #1581 enumeration lockdown stays: the patch replaces the whole set.
func TestUserRole_KeepsThePrincipalEnumerationLockdown(t *testing.T) {
	got := userRoleDisabledPermissions(t)
	for _, p := range []string{"jmapPrincipalQuery", "jmapPrincipalQueryChanges", "jmapPrincipalChanges",
		"jmapPrincipalGetAvailability",
		"davPrincipalList", "davPrincipalMatch", "davPrincipalSearch", "davPrincipalSearchPropSet"} {
		if !got[p] {
			t.Errorf("User role does not disable %s", p)
		}
	}
}

func TestUserRole_PrincipalGetIsVersionGated(t *testing.T) {
	base := userRolePermSet(t, shRoleBaseRe)
	if !base["jmapPrincipalGetAvailability"] {
		t.Error("base set does not disable jmapPrincipalGetAvailability")
	}
	if base["jmapPrincipalGet"] {
		t.Error("base set disables jmapPrincipalGet, which is only needed on Stalwart 0.x")
	}
}

// Disabling app passwords would break every webmail sign-in from the panel.
func TestUserRole_LeavesAppPasswordsEnabled(t *testing.T) {
	for p, off := range userRoleDisabledPermissions(t) {
		if off && strings.HasPrefix(p, "sysAppPassword") {
			t.Errorf("User role disables %s: the panel's webmail sign-in creates an app password", p)
		}
	}
}

// Stalwart 1.3 adds booking pages, meeting polls and video providers. The
// panel and webmail offer none of them, so mailboxes do not get them.
func TestUserRole_DisablesBookingPollsAndVideo(t *testing.T) {
	got := userRolePermSet(t, shRoleV13Re)
	for _, p := range []string{
		"sysBookingPageCreate", "sysBookingPageUpdate", "sysBookingPageDestroy", "sysBookingPageGet", "sysBookingPageQuery",
		"sysBookingCreate", "sysBookingUpdate", "sysBookingDestroy", "sysBookingGet", "sysBookingQuery",
		"sysBookingProfileGet", "sysBookingProfileUpdate", "sysBookingSlotGet", "sysBookingSlotQuery",
		"calendarBookingPublish", "calendarBookingManageTemplates", "taskBookingMessage", "taskBookingTimeout",
		"sysPollCreate", "sysPollUpdate", "sysPollDestroy", "sysPollGet", "sysPollQuery",
		"sysPollResponseCreate", "sysPollResponseUpdate", "sysPollResponseDestroy", "sysPollResponseGet", "sysPollResponseQuery",
		"calendarPollInvite", "calendarPollPublicLink", "taskPollMessage",
		"sysVideoProviderCreate", "sysVideoProviderUpdate", "sysVideoProviderDestroy", "sysVideoProviderGet", "sysVideoProviderQuery",
	} {
		if !got[p] {
			t.Errorf("User role does not disable %s", p)
		}
	}
}

// A Stalwart before 1.3 refuses the whole patch over the 1.3 names, so the
// ladder's second step (base + passkeys) must not carry any of them.
func TestUserRole_V13SetIsOnlyV13Names(t *testing.T) {
	for _, re := range []*regexp.Regexp{shRoleBaseRe, shRolePasskeysRe} {
		for p := range userRolePermSet(t, re) {
			for _, pre := range []string{"sysBooking", "sysPoll", "sysVideoProvider", "calendarBooking", "calendarPoll", "taskBooking", "taskPoll"} {
				if strings.HasPrefix(p, pre) {
					t.Errorf("%s names %s: a Stalwart before 1.3 refuses the whole patch", re, p)
				}
			}
		}
	}
	for p := range userRolePermSet(t, shRoleV13Re) {
		if strings.HasPrefix(p, "sysPasskey") || strings.HasPrefix(p, "sysApiKey") || strings.HasPrefix(p, "jmap") || strings.HasPrefix(p, "dav") {
			t.Errorf("v13 set names %s: the fallback would drop it", p)
		}
	}
}
