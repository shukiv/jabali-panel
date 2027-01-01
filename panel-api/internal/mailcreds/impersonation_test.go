package mailcreds

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

const impersonationTestAddress = "anna@example.com"

func sessionPassword(description, expiresAt string) credential {
	return credential{Type: "AppPassword", Description: description, ExpiresAt: expiresAt}
}

func impersonationRegistry(cs ...credential) *fakeRegistry {
	return &fakeRegistry{accounts: map[string]*account{
		"n1": {ID: "n1", EmailAddress: impersonationTestAddress, Credentials: creds(cs...)},
	}}
}

func TestFreeImpersonationSlot(t *testing.T) {
	phone := sessionPassword("Phone", at(30*time.Minute))
	laptop := sessionPassword("Laptop", "")
	tablet := sessionPassword("Tablet", "")
	old := sessionPassword("Support session old", at(time.Hour))
	middle := sessionPassword("Support session middle", at(2*time.Hour))
	newest := sessionPassword("Support session new", at(3*time.Hour))
	undated := sessionPassword("Support session undated", "")
	longLived := sessionPassword("Support session long-lived", at(30*24*time.Hour))
	malformed := sessionPassword("Support session malformed", "tomorrow")
	other := credential{Type: "Password", Description: "Support session password", ExpiresAt: at(time.Minute)}

	for _, tt := range []struct {
		name    string
		address string
		initial []credential
		left    []credential
		updates []string
	}{
		{
			name: "evicts oldest support session", address: impersonationTestAddress,
			initial: []credential{phone, laptop, newest, tablet, old},
			left:    []credential{phone, laptop, newest, tablet},
			updates: []string{"n1:credentials/4"},
		},
		{
			name: "four app passwords", address: impersonationTestAddress,
			initial: []credential{phone, laptop, old, newest, other},
			left:    []credential{phone, laptop, old, newest, other},
		},
		{
			name: "five own passwords", address: impersonationTestAddress,
			initial: []credential{phone, laptop, tablet, sessionPassword("Desktop", ""), sessionPassword("Spare", "")},
			left:    []credential{phone, laptop, tablet, sessionPassword("Desktop", ""), sessionPassword("Spare", "")},
		},
		{
			name: "keeps lookalikes with missing invalid or distant expiry", address: impersonationTestAddress,
			initial: []credential{phone, laptop, undated, longLived, malformed},
			left:    []credential{phone, laptop, undated, longLived, malformed},
		},
		{
			name: "rereads renumbered keys and ignores address case", address: "Anna@Example.com",
			initial: []credential{newest, old, phone, middle, laptop, tablet},
			left:    []credential{newest, phone, laptop, tablet},
			updates: []string{"n1:credentials/1", "n1:credentials/2"},
		},
		{
			name: "unknown address", address: "unknown@example.com",
			initial: []credential{phone, laptop, tablet, old, newest},
			left:    []credential{phone, laptop, tablet, old, newest},
		},
		{
			name: "keeps other credential types", address: impersonationTestAddress,
			initial: []credential{phone, laptop, tablet, old, other, newest},
			left:    []credential{phone, laptop, tablet, other, newest},
			updates: []string{"n1:credentials/3"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reg := impersonationRegistry(tt.initial...)
			reg.accounts["n0"] = &account{ID: "n0", EmailAddress: "other@example.com", Credentials: creds(tt.initial...)}
			removed, err := FreeImpersonationSlot(context.Background(), reg, tt.address, changed)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(reg.updates, tt.updates) {
				t.Errorf("updates = %v, want %v", reg.updates, tt.updates)
			}
			if len(removed) != len(tt.updates) {
				t.Errorf("removals = %+v, want %d", removed, len(tt.updates))
			}
			for _, got := range removed {
				want := Removal{"n1", impersonationTestAddress, "AppPassword", "oldest support session, the mailbox was at its app password limit"}
				if got != want {
					t.Errorf("removal = %+v, want %+v", got, want)
				}
			}
			if got, want := reg.accounts["n1"].Credentials, creds(tt.left...); !reflect.DeepEqual(got, want) {
				t.Errorf("credentials = %+v, want %+v", got, want)
			}
			if got := reg.accounts["n0"].Credentials; !reflect.DeepEqual(got, creds(tt.initial...)) {
				t.Errorf("credentials on the other account changed: %+v", got)
			}
		})
	}
}

type impersonationFailSecondUpdate struct {
	*fakeRegistry
	calls []string
	err   error
}

func (r *impersonationFailSecondUpdate) Get(ctx context.Context, typeName, id string) (json.RawMessage, error) {
	r.calls = append(r.calls, "get")
	return r.fakeRegistry.Get(ctx, typeName, id)
}

func (r *impersonationFailSecondUpdate) Update(ctx context.Context, typeName, id string, payload any) error {
	r.calls = append(r.calls, "update")
	if len(r.updates) == 1 {
		return r.err
	}
	return r.fakeRegistry.Update(ctx, typeName, id, payload)
}

func TestFreeImpersonationSlot_RegistryErrors(t *testing.T) {
	t.Run("query", func(t *testing.T) {
		queryErr := errors.New("query failed")
		reg := &fakeRegistry{queryErr: queryErr}
		removed, err := FreeImpersonationSlot(context.Background(), reg, impersonationTestAddress, changed)
		if !errors.Is(err, queryErr) || len(removed) != 0 || len(reg.updates) != 0 {
			t.Fatalf("removals = %+v, err = %v, updates = %v", removed, err, reg.updates)
		}
	})

	t.Run("update after a successful removal", func(t *testing.T) {
		updateErr := errors.New("update failed")
		reg := &impersonationFailSecondUpdate{
			fakeRegistry: impersonationRegistry(
				sessionPassword("Support session old", at(time.Hour)),
				appPassword(""), appPassword(""), appPassword(""), appPassword(""),
				sessionPassword("Support session new", at(2*time.Hour))),
			err: updateErr,
		}
		removed, err := FreeImpersonationSlot(context.Background(), reg, impersonationTestAddress, changed)
		if !errors.Is(err, updateErr) || len(removed) != 1 {
			t.Errorf("removals = %+v, err = %v, want one removal and %v", removed, err, updateErr)
		}
		if want := []string{"get", "update", "get", "update"}; !reflect.DeepEqual(reg.calls, want) {
			t.Errorf("calls = %v, want %v", reg.calls, want)
		}
		if want := []string{"n1:credentials/0"}; !reflect.DeepEqual(reg.updates, want) {
			t.Errorf("successful updates = %v, want %v", reg.updates, want)
		}
	})
}

func TestFreeImpersonationSlot_RefusesInvalidKey(t *testing.T) {
	reg := impersonationRegistry(appPassword(""), appPassword(""), appPassword(""), appPassword(""))
	reg.accounts["n1"].Credentials["4/0"] = sessionPassword("Support session x", at(time.Hour))
	removed, err := FreeImpersonationSlot(context.Background(), reg, impersonationTestAddress, changed)
	if err == nil || len(removed) != 0 || len(reg.updates) != 0 {
		t.Fatalf("removals = %+v, err = %v, updates = %v", removed, err, reg.updates)
	}
}

func TestFreeImpersonationSlot_CapsRemovals(t *testing.T) {
	reg := &stuckRegistry{fakeRegistry: *impersonationRegistry(
		appPassword(""), appPassword(""), appPassword(""), appPassword(""),
		sessionPassword("Support session x", at(time.Hour)))}
	removed, err := FreeImpersonationSlot(context.Background(), reg, impersonationTestAddress, changed)
	if err == nil || len(removed) != 5 || reg.updates != 5 {
		t.Fatalf("removals = %d, err = %v, updates = %d, want an error after 5 updates", len(removed), err, reg.updates)
	}
}

func TestSweeper_FreeImpersonationSlot(t *testing.T) {
	if _, err := (Sweeper{}).FreeImpersonationSlot(context.Background(), impersonationTestAddress); err == nil {
		t.Fatal("an unwired sweeper reported success")
	}
	expiry := time.Now().Add(time.Hour).Format(time.RFC3339)
	reg := impersonationRegistry(appPassword(""), appPassword(""), appPassword(""), appPassword(""),
		sessionPassword("Support session x", expiry))
	removed, err := (Sweeper{Registry: reg}).FreeImpersonationSlot(context.Background(), impersonationTestAddress)
	if err != nil || len(removed) != 1 {
		t.Fatalf("removals = %+v, err = %v, want one removal", removed, err)
	}
}
