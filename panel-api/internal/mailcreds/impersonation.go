package mailcreds

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// AppPasswordLimit is Stalwart's default Authentication.maxAppPasswords.
// Read it from the registry if the panel ever starts configuring it.
const AppPasswordLimit = 5

// ImpersonationPrefix starts the description of every app password Bulwark creates for a panel handoff.
const ImpersonationPrefix = "Support session "

// FreeImpersonationSlot makes room for one app password on the matching
// mailbox. It removes the earliest-expiring support sessions until the
// mailbox has a free slot or there are no more eligible sessions.
func FreeImpersonationSlot(ctx context.Context, reg Registry, address string, now time.Time) ([]Removal, error) {
	address = strings.ToLower(address)
	if address == "" {
		return nil, nil
	}
	raws, err := reg.Query(ctx, "Account", nil, []string{"emailAddress", "credentials"})
	if err != nil {
		return nil, fmt.Errorf("mailcreds: list accounts: %w", err)
	}
	// Bulwark issues eight-hour passwords. Allow clock skew while keeping
	// longer-lived passwords that happen to share the prefix.
	latestExpiry := now.Add(8*time.Hour + 5*time.Minute)
	for _, raw := range raws {
		var a account
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, fmt.Errorf("mailcreds: decode account: %w", err)
		}
		if strings.ToLower(a.EmailAddress) == address {
			return removeOldestSupportSessions(ctx, reg, a.ID, address, latestExpiry)
		}
	}
	return nil, nil
}

func removeOldestSupportSessions(ctx context.Context, reg Registry, id, address string, latestExpiry time.Time) ([]Removal, error) {
	removeMu.Lock()
	defer removeMu.Unlock()

	var removed []Removal
	limit := -1
	for {
		// Removing a password renumbers credentials. Read the latest keys
		// before each update, including after a concurrent panel sweep.
		raw, err := reg.Get(ctx, "Account", id)
		if err != nil {
			return removed, fmt.Errorf("mailcreds: read account %s: %w", id, err)
		}
		var a account
		if err := json.Unmarshal(raw, &a); err != nil {
			return removed, fmt.Errorf("mailcreds: decode account %s: %w", id, err)
		}
		if strings.ToLower(a.EmailAddress) != address {
			return removed, nil
		}
		if limit < 0 {
			limit = len(a.Credentials)
		}
		key, ok := oldestSupportSession(a.Credentials, latestExpiry)
		if !ok {
			return removed, nil
		}
		if len(removed) >= limit {
			return removed, fmt.Errorf("mailcreds: account %s still holds a support session to remove after %d removals", id, len(removed))
		}
		if !validKey(key) {
			return removed, fmt.Errorf("mailcreds: unexpected credential key on account %s", id)
		}
		if err := reg.Update(ctx, "Account", id, map[string]any{"credentials/" + key: nil}); err != nil {
			return removed, fmt.Errorf("mailcreds: remove support session from account %s: %w", id, err)
		}
		removed = append(removed, Removal{
			AccountID: id,
			Account:   address,
			Type:      typeAppPassword,
			Reason:    "oldest support session, the mailbox was at its app password limit",
		})
	}
}

func oldestSupportSession(credentials map[string]credential, latestExpiry time.Time) (string, bool) {
	var count int
	var found bool
	var oldest time.Time
	var oldestKey string
	for key, c := range credentials {
		if c.Type != typeAppPassword {
			continue
		}
		count++
		if !strings.HasPrefix(c.Description, ImpersonationPrefix) {
			continue
		}
		expires, err := time.Parse(time.RFC3339, c.ExpiresAt)
		if err != nil || expires.After(latestExpiry) {
			continue
		}
		if !found || expires.Before(oldest) || (expires.Equal(oldest) && key < oldestKey) {
			oldest, oldestKey, found = expires, key, true
		}
	}
	return oldestKey, count >= AppPasswordLimit && found
}

// FreeImpersonationSlot uses the sweeper's registry to make room for a handoff.
func (s Sweeper) FreeImpersonationSlot(ctx context.Context, address string) ([]Removal, error) {
	if s.Registry == nil {
		return nil, errors.New("mailcreds: no mail server client")
	}
	return FreeImpersonationSlot(ctx, s.Registry, address, time.Now())
}
