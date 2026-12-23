package main

import (
	"errors"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// `jabali domain create` refuses on a containment read error with the
// unreadable text, and keeps the contained text for a contained account.
func TestCLICreateError_ContainmentReadAndContained(t *testing.T) {
	owner := &models.User{ID: "u1"}
	in := cliDomainInput{Name: "shop.example.com"}

	err := cliCreateError(errors.Join(containops.ErrContainmentUnreadable, errors.New("db down")), in, owner)
	if err == nil || !errors.Is(err, containops.ErrContainmentUnreadable) || errors.Is(err, containops.ErrAccountContained) ||
		!strings.Contains(err.Error(), "could not read the account's containment") {
		t.Fatalf("read error: want the unreadable refusal, got %v", err)
	}
	err = cliCreateError(containops.ErrAccountContained, in, owner)
	if err == nil || !errors.Is(err, containops.ErrAccountContained) || errors.Is(err, containops.ErrContainmentUnreadable) {
		t.Fatalf("contained: want the contained refusal, got %v", err)
	}
}
