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

func TestCheckDRTargetName_ExistingRowPasses(t *testing.T) {
	if err := checkDRTargetName(context.Background(), drUsers{u: &models.User{ID: "U1"}}, "U1", "root"); err != nil {
		t.Fatalf("an existing row keeps its name: %v", err)
	}
}
