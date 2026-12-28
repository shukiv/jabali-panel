package domainops

import (
	"context"
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// GH #1898: CheckName is Create's name-guard sequence, exported so a backup
// restore runs the same guards. The cross-tenant guard binds only a non-admin
// actor; the rest bind everyone.
func TestCheckName_Guards(t *testing.T) {
	store := newCreateStore(&models.Domain{ID: "d-other", Name: "example.com", UserID: "other"})
	deps := NameCheckDeps{Domains: store}
	ctx := context.Background()

	if err := CheckName(ctx, deps, "sub.example.com", "me", false); !errors.Is(err, ErrDomainConflictsTenant) {
		t.Fatalf("tenant nesting under another owner: want ErrDomainConflictsTenant, got %v", err)
	}
	if err := CheckName(ctx, deps, "sub.example.com", "me", true); err != nil {
		t.Fatalf("admin actor is trusted to delegate: got %v", err)
	}
	if err := CheckName(ctx, deps, "sub.example.com", "other", false); err != nil {
		t.Fatalf("same owner may nest: got %v", err)
	}
	if err := CheckName(ctx, deps, "fresh.org", "", false); !errors.Is(err, ErrOwnerRequired) {
		t.Fatalf("no owner: want ErrOwnerRequired, got %v", err)
	}
	if err := CheckName(ctx, deps, "not a domain", "me", true); err == nil {
		t.Fatal("an invalid name passed")
	}
	if err := CheckName(ctx, deps, "fresh.org", "me", false); err != nil {
		t.Fatalf("a free name was refused: %v", err)
	}
}

type teardownLookup struct {
	row *models.DomainTeardown
	err error
}

func (f teardownLookup) Get(context.Context, string) (*models.DomainTeardown, error) {
	return f.row, f.err
}

func TestCheckName_TeardownPendingRefused(t *testing.T) {
	err := CheckName(context.Background(), NameCheckDeps{Teardowns: teardownLookup{
		row: &models.DomainTeardown{Attempts: 3, LastError: "agent unavailable"},
	}}, "fresh.org", "owner", false)
	var pending *TeardownPendingError
	if !errors.Is(err, ErrTeardownPending) || !errors.As(err, &pending) || pending.Attempts != 3 || pending.LastError != "agent unavailable" {
		t.Fatalf("pending teardown error = %#v, want sentinel and retry details", err)
	}
}

func TestCheckName_TeardownLookupFailsClosed(t *testing.T) {
	cause := errors.New("database unavailable")
	err := CheckName(context.Background(), NameCheckDeps{Teardowns: teardownLookup{err: cause}}, "fresh.org", "owner", false)
	if !errors.Is(err, ErrTeardownLookup) || !errors.Is(err, cause) {
		t.Fatalf("lookup error = %v, want ErrTeardownLookup wrapping cause", err)
	}
}

func TestCheckName_NilTeardownsKeepsCurrentBehavior(t *testing.T) {
	if err := CheckName(context.Background(), NameCheckDeps{}, "fresh.org", "owner", false); err != nil {
		t.Fatalf("nil teardown lookup refused a free name: %v", err)
	}
}
