package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type drUsers struct {
	u   *models.User
	err error
}

func (d drUsers) FindByID(context.Context, string) (*models.User, error) { return d.u, d.err }

// Disaster recovery: the row is gone and the name is refused -> stop. This
// check runs before the agent client is even built.
func TestCheckDRTargetName_MissingRowRefusedName(t *testing.T) {
	err := checkDRTargetName(context.Background(), drUsers{err: repository.ErrNotFound}, "U1", "root")
	if err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("want a refused-name error, got %v", err)
	}
}

func TestCheckDRTargetName_MissingRowGoodNamePasses(t *testing.T) {
	if err := checkDRTargetName(context.Background(), drUsers{err: repository.ErrNotFound}, "U1", "shop1"); err != nil {
		t.Fatalf("a valid name for a missing row must pass: %v", err)
	}
}

// A lookup error other than not-found must not skip the name check.
func TestCheckDRTargetName_LookupErrorFailsClosed(t *testing.T) {
	boom := errors.New("db down")
	err := checkDRTargetName(context.Background(), drUsers{err: boom}, "U1", "shop1")
	if !errors.Is(err, boom) {
		t.Fatalf("want the lookup error returned, got %v", err)
	}
}

func TestCheckDRTargetName_ExistingRowSameNamePasses(t *testing.T) {
	shop1 := "shop1"
	if err := checkDRTargetName(context.Background(), drUsers{u: &models.User{ID: "U1", Username: &shop1}}, "U1", "shop1"); err != nil {
		t.Fatalf("an existing row with the same name must pass: %v", err)
	}
}

// The flags must never restore a different Linux name onto an existing row.
func TestCheckDRTargetName_ExistingRowDifferentNameRefused(t *testing.T) {
	shop1 := "shop1"
	for _, u := range []*models.User{{ID: "U1", Username: &shop1}, {ID: "U1"}} {
		err := checkDRTargetName(context.Background(), drUsers{u: u}, "U1", "root")
		if err == nil || !strings.Contains(err.Error(), `"root"`) {
			t.Fatalf("want a name-mismatch error naming both values, got %v", err)
		}
		if u.Username != nil && !strings.Contains(err.Error(), *u.Username) {
			t.Fatalf("error must name the row's username: %v", err)
		}
	}
}

// Names reserved for new accounts are refused for a missing row too.
func TestCheckDRTargetName_MissingRowReservedNewNameRefused(t *testing.T) {
	for _, name := range []string{"jabali-x", "docker"} {
		err := checkDRTargetName(context.Background(), drUsers{err: repository.ErrNotFound}, "U1", name)
		if err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Fatalf("%s: want a refused-name error, got %v", name, err)
		}
	}
}
