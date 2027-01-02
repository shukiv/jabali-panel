package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// stalwartMarkers are what install_stalwart leaves on a box with the mail
// module: the extracted binary directory. Not the systemd unit: every
// `jabali update` installed it, mail module or not, so on a box without mail
// it kept a deleted domain's teardown failing forever. A var so tests can
// point it at a temp dir.
var stalwartMarkers = []string{"/opt/stalwart"}

// mailServerAbsent reports whether this box has no mail server at all: the
// admin token does not exist AND no Stalwart marker exists. Only then is there
// nothing to purge. A missing token on a box that has Stalwart is a broken
// install, not an absent one, so it stays an error and the caller retries.
// Any stat error other than "does not exist" counts as present (fail closed).
func mailServerAbsent() bool {
	if _, err := stalwartAdminTokenFunc(); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	for _, p := range stalwartMarkers {
		if _, err := os.Lstat(p); err == nil || !errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	return true
}

// mailDomainPurgeParams is the input for mail.domain.purge_accounts.
type mailDomainPurgeParams struct {
	Domain string `json:"domain"`
	// RemoveDomain, set when the domain itself is being deleted, also
	// destroys the domain's DKIM signatures and then the Stalwart domain.
	// Unset (a mail-only purge) keeps both so mail can be re-enabled.
	RemoveDomain bool `json:"remove_domain,omitempty"`
}

type mailDomainPurgeResult struct {
	Destroyed      int    `json:"destroyed"`
	DestroyedLists int    `json:"destroyed_lists,omitempty"`
	DestroyedDkim  int    `json:"destroyed_dkim,omitempty"`
	DomainRemoved  bool   `json:"domain_removed,omitempty"`
	DomainError    string `json:"domain_error,omitempty"`
	// DKIMKeysRemoved counts the domain's key files removed with it.
	DKIMKeysRemoved int `json:"dkim_keys_removed,omitempty"`
}

// mailDomainPurgeHandler destroys EVERY Stalwart registry Account under a
// domain, by querying x:Account/query on the domain's registry id rather
// than per-email. This is the reliable user-delete cleanup path: the
// per-mailbox mailbox.delete only fires for mailboxes that still have a
// panel row, so an account whose row was already removed (a failed prior
// delete, or a migration that pushed mail to Stalwart without a matching
// row) survived as an orphan and blocked re-creating/re-migrating that
// address with primaryKeyViolation on email. Querying by domain catches
// those orphans too.
//
// A domain belongs to exactly one panel user, so purging all accounts
// under it during that user's delete is correct — there are no other
// tenants' accounts in the domain. Idempotent: if the domain isn't in
// the registry (nobody ever authed) it's a no-op.
//
// Accounts are destroyed in passes: Stalwart refuses to destroy a Group
// account while a member still links to it (objectIsLinked), so a group that
// comes before its members is retried once they are gone.
//
// With remove_domain (the domain itself is being deleted), the domain's DKIM
// signatures and then the Stalwart domain are destroyed too. Left behind, the
// domain kept the old owner's settings — catch-all address, DKIM key — for
// whoever adds the same name next. An incomplete purge returns an error so
// the caller can retry.
func mailDomainPurgeHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p mailDomainPurgeParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse params: %v", err)}
	}
	if p.Domain == "" {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "domain required"}
	}
	// GH #357: a box installed without the mail module has no Stalwart, so
	// there are no accounts to purge. Say so with a distinct answer the
	// panel's teardown accepts as done; before, the token read failed as an
	// internal error and a deleted domain's teardown retried forever.
	if mailServerAbsent() {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: agentwire.MsgMailServerNotInstalled}
	}

	targetID, err := domainIDByName(ctx, p.Domain)
	if err != nil {
		return nil, err
	}
	var res mailDomainPurgeResult
	var accountsLeft, listsLeft, signaturesLeft int
	var keysKept bool
	var aliasAccountsLeft []string
	var aliasErr, domainErr error
	if targetID != "" {
		pending, unreadable := domainPurgeIDs(ctx, "x:Account", targetID)
		destroyed, survivors := destroyAccountsInPasses(ctx, pending)
		res.Destroyed = destroyed
		accountsLeft = unreadable + len(survivors)

		pending, unreadable = domainPurgeIDs(ctx, "x:MailingList", targetID)
		listsLeft = unreadable
		for _, id := range pending {
			if purgeEntryGone(ctx, "x:MailingList", id) {
				res.DestroyedLists++
			} else {
				listsLeft++
			}
		}

		if p.RemoveDomain {
			res.DestroyedDkim, signaturesLeft = purgeDomainSignatures(ctx, targetID)
			_, aliasAccountsLeft, aliasErr = removeForeignAliases(ctx, targetID)
			domainErr = destroyPurgeDomain(ctx, targetID)
			res.DomainRemoved = domainErr == nil
		}
	}

	if p.RemoveDomain {
		if signaturesLeft == 0 {
			res.DKIMKeysRemoved, keysKept = removeDomainKeyFiles(p.Domain)
		} else {
			// Leave the key files in place while a signature may still use them.
			keysKept = domainKeyFilesRemain(p.Domain)
		}
	}
	if accountsLeft != 0 || listsLeft != 0 || signaturesLeft != 0 || domainErr != nil || keysKept || aliasErr != nil {
		parts := []string{purgeCount(accountsLeft, "account"), purgeCount(listsLeft, "mailing list")}
		if p.RemoveDomain {
			parts = append(parts, purgeCount(signaturesLeft, "DKIM signature"))
			if len(aliasAccountsLeft) != 0 {
				parts = append(parts, fmt.Sprintf("%s with remaining foreign aliases (%s)",
					purgeCount(len(aliasAccountsLeft), "account"), strings.Join(aliasAccountsLeft, ", ")))
			}
			if domainErr != nil {
				parts = append(parts, fmt.Sprintf("registry domain kept (%v)", domainErr))
			} else if aliasErr != nil {
				parts = append(parts, "registry domain removed")
			}
			if keysKept {
				parts = append(parts, "key files kept")
			}
		}
		message := "purge incomplete: " + strings.Join(parts, ", ")
		if aliasErr != nil {
			message += ": " + aliasErr.Error()
		}
		return res, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: message}
	}
	return res, nil
}

func purgeCount(count int, singular string) string {
	switch count {
	case -1:
		return singular + " count unknown"
	case 1:
		return "1 " + singular
	default:
		return fmt.Sprintf("%d %ss", count, singular)
	}
}

// removeDomainKeyFiles reports whether any file could not be removed.
func removeDomainKeyFiles(domain string) (int, bool) {
	if !domainRegex.MatchString(domain) {
		slog.Warn("mail purge: not removing DKIM key files for an invalid domain name", "domain", domain)
		return 0, false
	}
	n, errs := removeDKIMKeyFiles(domain)
	for _, e := range errs {
		slog.Warn("mail purge: could not remove a DKIM key file", "domain", domain, "err", e)
	}
	return n, len(errs) != 0
}

func domainKeyFilesRemain(domain string) bool {
	if !domainRegex.MatchString(domain) {
		return false
	}
	dir := dkimKeyDirFunc()
	for _, suffix := range dkimKeyFileSuffixes {
		if _, err := os.Lstat(filepath.Join(dir, domain+suffix)); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

// domainPurgeIDs queries without a domainId filter because some Stalwart
// builds silently return no matches for that filter. Entries that cannot be
// classified may belong to the target domain. A negative count means the
// query failed before we knew how many entries to read.
func domainPurgeIDs(ctx context.Context, object, domainID string) ([]string, int) {
	q, err := queryPurgeEntries(ctx, object)
	if err != nil {
		return nil, -1
	}
	// The query may return fewer IDs than the total number of objects.
	total := max(int(q.Total), len(q.IDs))
	if len(q.IDs) == 0 {
		return nil, total
	}
	got, err := getPurgeEntries(ctx, object, q.IDs, "id", "domainId")
	if err != nil {
		return nil, total
	}

	unread := make(map[string]struct{}, len(q.IDs))
	for _, id := range q.IDs {
		unread[id] = struct{}{}
	}
	var pending []string
	malformed := 0
	for _, raw := range got.List {
		id, domain, ok := purgeEntry(raw)
		if !ok {
			malformed++
			continue
		}
		if _, expected := unread[id]; !expected {
			continue
		}
		delete(unread, id)
		if domain == domainID {
			pending = append(pending, id)
		}
	}
	// A malformed row also counts as an unread query ID. Missing rows,
	// including those reported under notFound, remain in unread.
	return pending, total - len(q.IDs) + max(len(unread), malformed)
}

func queryPurgeEntries(ctx context.Context, object string) (jmapQueryResult, error) {
	var q jmapQueryResult
	err := jmapCall(ctx, object+"/query", map[string]any{"limit": 100000, "calculateTotal": true}, &q)
	return q, err
}

func getPurgeEntries(ctx context.Context, object string, ids []string, properties ...string) (jmapGetResult, error) {
	var got jmapGetResult
	err := jmapCall(ctx, object+"/get", map[string]any{"ids": ids, "properties": properties}, &got)
	return got, err
}

func purgeEntry(raw json.RawMessage) (id, domainID string, ok bool) {
	var entry struct {
		ID       string `json:"id"`
		DomainID string `json:"domainId"`
	}
	err := json.Unmarshal(raw, &entry)
	return entry.ID, entry.DomainID, err == nil && entry.ID != "" && entry.DomainID != ""
}

// destroyAccountsInPasses retries refused accounts for as long as a pass
// makes progress. Stalwart lets a group go once its members are gone.
func destroyAccountsInPasses(ctx context.Context, ids []string) (int, []string) {
	destroyed := 0
	for len(ids) > 0 {
		var refused []string
		for _, id := range ids {
			if !purgeEntryGone(ctx, "x:Account", id) {
				refused = append(refused, id)
			}
		}
		progress := len(ids) - len(refused)
		destroyed += progress
		ids = refused
		if progress == 0 {
			break
		}
	}
	return destroyed, ids
}

func purgeEntryGone(ctx context.Context, object, id string) bool {
	_, survivors := destroyPurgeEntries(ctx, object, []string{id})
	return len(survivors) == 0
}

// destroyPurgeEntries requires an explicit result for every ID. A missing
// acknowledgment leaves the object unconfirmed for this purge.
func destroyPurgeEntries(ctx context.Context, object string, ids []string) (int, []string) {
	if len(ids) == 0 {
		return 0, nil
	}
	var res jmapSetResult
	if err := jmapCall(ctx, object+"/set", map[string]any{"destroy": ids}, &res); err != nil {
		return 0, ids
	}
	destroyed := make(map[string]bool, len(res.Destroyed))
	for _, id := range res.Destroyed {
		destroyed[id] = true
	}
	var survivors []string
	count := 0
	for _, id := range ids {
		if destroyed[id] {
			count++
			continue
		}
		var reason struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(res.NotDestroyed[id], &reason) != nil || reason.Type != "notFound" {
			survivors = append(survivors, id)
		}
	}
	return count, survivors
}

func purgeDomainSignatures(ctx context.Context, domainID string) (int, int) {
	var got jmapGetResult
	if err := jmapCall(ctx, "x:DkimSignature/get", map[string]any{}, &got); err != nil {
		return 0, -1
	}
	var sigs []string
	unreadable := len(got.NotFound)
	for _, raw := range got.List {
		id, domain, ok := purgeEntry(raw)
		if !ok {
			unreadable++
		} else if domain == domainID {
			sigs = append(sigs, id)
		}
	}
	destroyed, survivors := destroyPurgeEntries(ctx, "x:DkimSignature", sigs)
	return destroyed, unreadable + len(survivors)
}

type purgeAlias struct {
	Name     string `json:"name"`
	DomainID string `json:"domainId"`
}

type purgeAliasAccount struct {
	ID      string                `json:"id"`
	Aliases map[string]purgeAlias `json:"aliases"`
}

func parsePurgeAliasAccount(raw json.RawMessage) (purgeAliasAccount, bool) {
	var account purgeAliasAccount
	if err := json.Unmarshal(raw, &account); err != nil || account.ID == "" || account.Aliases == nil {
		return account, false
	}
	for _, alias := range account.Aliases {
		if alias.Name == "" || alias.DomainID == "" {
			return account, false
		}
	}
	return account, true
}

// Alias positions belong to the latest account read. This lock spans the
// read, patch and verification, including when several purges share an account.
var purgeAliasMu sync.Mutex
var purgeAliasKey = regexp.MustCompile(`^[A-Za-z0-9]{1,32}$`)

func removeForeignAliases(ctx context.Context, domainID string) (removed int, left []string, err error) {
	q, err := queryPurgeEntries(ctx, "x:Account")
	if err != nil {
		return 0, nil, fmt.Errorf("query accounts for foreign aliases: %w", err)
	}
	var got jmapGetResult
	if len(q.IDs) != 0 {
		got, err = getPurgeEntries(ctx, "x:Account", q.IDs, "id", "aliases")
		if err != nil {
			return 0, nil, fmt.Errorf("read accounts for foreign aliases: %w", err)
		}
	}
	unread := make(map[string]struct{}, len(q.IDs))
	for _, id := range q.IDs {
		unread[id] = struct{}{}
	}
	var failures []error
	malformed := 0
	for _, raw := range got.List {
		account, ok := parsePurgeAliasAccount(raw)
		if !ok {
			malformed++
			continue
		}
		if _, expected := unread[account.ID]; !expected {
			continue
		}
		delete(unread, account.ID)
		if _, found := account.aliasKey(domainID); !found {
			continue
		}
		count, remaining, err := removeAccountPurgeAliases(ctx, account.ID, domainID)
		removed += count
		if remaining {
			left = append(left, account.ID)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("account %s: %w", account.ID, err))
		}
	}
	if n := max(int(q.Total)-len(q.IDs), 0) + max(len(unread), malformed); n != 0 {
		failures = append(failures, fmt.Errorf("could not check %s for foreign aliases", purgeCount(n, "account")))
	}
	return removed, left, errors.Join(failures...)
}

func (a purgeAliasAccount) aliasKey(domainID string) (string, bool) {
	var key string
	found := false
	for k, alias := range a.Aliases {
		if alias.DomainID == domainID && (!found || k < key) {
			key, found = k, true
		}
	}
	return key, found
}

func readAccountPurgeAliases(ctx context.Context, id string) (purgeAliasAccount, error) {
	got, err := getPurgeEntries(ctx, "x:Account", []string{id}, "id", "aliases")
	if err != nil {
		return purgeAliasAccount{}, fmt.Errorf("read aliases: %w", err)
	}
	if len(got.List) == 1 && len(got.NotFound) == 0 {
		if account, ok := parsePurgeAliasAccount(got.List[0]); ok && account.ID == id {
			return account, nil
		}
	}
	return purgeAliasAccount{}, errors.New("could not read aliases")
}

func removeAccountPurgeAliases(ctx context.Context, id, domainID string) (removed int, left bool, err error) {
	purgeAliasMu.Lock()
	defer purgeAliasMu.Unlock()

	before, err := readAccountPurgeAliases(ctx, id)
	if err != nil {
		return 0, true, err
	}
	// Readbacks also supply the fresh positions for the next patch. A fixed
	// budget bounds the operation if another process keeps adding aliases.
	for range len(before.Aliases) {
		key, found := before.aliasKey(domainID)
		if !found {
			return removed, false, nil
		}
		if !purgeAliasKey.MatchString(key) {
			return removed, true, errors.New("invalid foreign alias key")
		}
		var result jmapSetResult
		patchErr := jmapCall(ctx, "x:Account/set", map[string]any{
			"update": map[string]any{id: map[string]any{"aliases/" + key: nil}},
		}, &result)

		// The registry set path in Stalwart 1.4.0 ignores ifInState.
		// A change from another process can shift the key even while our lock
		// is held. Compare alias identities, not their positions.
		after, err := readAccountPurgeAliases(ctx, id)
		if err != nil {
			return removed, true, fmt.Errorf("verify alias patch: %w", err)
		}
		_, left = after.aliasKey(domainID)
		intendedGone, lost := verifyPurgeAliasPatch(before, after, before.Aliases[key])
		if len(lost) != 0 {
			var addresses []string
			for _, alias := range lost {
				addresses = append(addresses, purgeAliasAddress(ctx, alias))
			}
			slices.Sort(addresses)
			message := fmt.Sprintf("unexpected aliases missing after patch: %s", strings.Join(addresses, ", "))
			slog.Error(message, "account", id)
			return removed, left, errors.New(message)
		}
		if patchErr != nil {
			return removed, left, fmt.Errorf("patch alias: %w", patchErr)
		}
		if _, refused := result.NotUpdated[id]; refused {
			return removed, left, errors.New("foreign alias patch refused")
		}
		if _, updated := result.Updated[id]; !updated || !intendedGone {
			return removed, left, errors.New("foreign alias patch did not confirm removal")
		}
		removed++
		before = after
	}
	if _, found := before.aliasKey(domainID); found {
		return removed, true, errors.New("foreign aliases still present after cleanup")
	}
	return removed, false, nil
}

// Compare by identity as Stalwart renumbers positions after removal. Count
// occurrences so a second removal of the intended identity is detected too.
func verifyPurgeAliasPatch(before, after purgeAliasAccount, intended purgeAlias) (bool, []purgeAlias) {
	remaining := make(map[purgeAlias]int, len(after.Aliases))
	for _, alias := range after.Aliases {
		remaining[alias]++
	}
	var lost []purgeAlias
	for _, alias := range before.Aliases {
		remaining[alias]--
		if remaining[alias] < 0 && (alias != intended || remaining[alias] < -1) {
			lost = append(lost, alias)
		}
	}
	return remaining[intended] == -1, lost
}

func purgeAliasAddress(ctx context.Context, alias purgeAlias) string {
	got, err := getPurgeEntries(ctx, "x:Domain", []string{alias.DomainID}, "id", "name")
	if err == nil && len(got.List) == 1 {
		var domain struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if json.Unmarshal(got.List[0], &domain) == nil && domain.ID == alias.DomainID && domain.Name != "" {
			return alias.Name + "@" + domain.Name
		}
	}
	return alias.Name + "@" + alias.DomainID + " (domain ID)"
}

func destroyPurgeDomain(ctx context.Context, domainID string) error {
	var result jmapSetResult
	if err := jmapCall(ctx, "x:Domain/set", map[string]any{"destroy": []string{domainID}}, &result); err != nil {
		return fmt.Errorf("destroy request failed: %w", err)
	}
	if slices.Contains(result.Destroyed, domainID) {
		return nil
	}
	var reason struct {
		Type          string `json:"type"`
		LinkedObjects []struct {
			Object string `json:"object"`
			ID     string `json:"id"`
		} `json:"linkedObjects"`
	}
	if json.Unmarshal(result.NotDestroyed[domainID], &reason) != nil || reason.Type == "" {
		return errors.New("destroy not confirmed")
	}
	if reason.Type == "notFound" {
		return nil
	}
	var links []string
	for _, obj := range reason.LinkedObjects {
		links = append(links, obj.Object+" "+obj.ID)
	}
	if len(links) != 0 {
		return fmt.Errorf("%s: %s", reason.Type, strings.Join(links, ", "))
	}
	return errors.New(reason.Type)
}

func init() {
	Default.Register("mail.domain.purge_accounts", func(ctx context.Context, params json.RawMessage) (any, error) {
		result, err := mailDomainPurgeHandler(ctx, params)
		// A partial purge may have removed live mailboxes and addresses.
		if result != nil {
			flushMailAuthCache(ctx)
		}
		return result, err
	})
}
