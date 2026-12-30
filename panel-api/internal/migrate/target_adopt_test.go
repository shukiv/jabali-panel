package migrate

import (
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestAcceptExistingTarget(t *testing.T) {
	id := func(s string) *string { return &s }
	cases := []struct {
		name  string
		job   *models.MigrationJob
		user  string
		adopt bool
		want  bool
	}{
		{"stamped id only", &models.MigrationJob{TargetUserID: id("U1")}, "U1", false, false},
		{"created by this job", &models.MigrationJob{TargetUserID: id("U1"), TargetUserCreated: true}, "U1", false, true},
		{"created flag, other account", &models.MigrationJob{TargetUserID: id("U2"), TargetUserCreated: true}, "U1", false, false},
		{"created flag, no id", &models.MigrationJob{TargetUserCreated: true}, "U1", false, false},
		{"explicit adopt", &models.MigrationJob{}, "U1", true, true},
		{"nil job", nil, "U1", false, false},
	}
	for _, c := range cases {
		if got := AcceptExistingTarget(c.job, c.user, c.adopt); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestImportableTarget(t *testing.T) {
	name := "acme"
	cases := []struct {
		name string
		u    *models.User
		want error
	}{
		{"admin", &models.User{IsAdmin: true}, ErrTargetIsAdmin},
		{"suspended", &models.User{Username: &name, Suspended: true}, ErrTargetSuspended},
		{"ordinary", &models.User{Username: &name}, nil},
	}
	for _, c := range cases {
		if got := ImportableTarget(c.u); !errors.Is(got, c.want) || (c.want == nil && got != nil) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
