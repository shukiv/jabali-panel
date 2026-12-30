package migrate

import (
	"context"
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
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

type fakeContainments struct {
	row   *models.AccountContainment
	err   error
	calls int
}

func (f *fakeContainments) Get(context.Context, string) (*models.AccountContainment, error) {
	f.calls++
	return f.row, f.err
}

func TestCheckImportTarget(t *testing.T) {
	name := "acme"
	u := &models.User{ID: "U1", Username: &name}
	boom := errors.New("db down")
	cases := []struct {
		name      string
		getter    ContainmentGetter
		u         *models.User
		want      error
		wantCalls int
	}{
		{"no row", &fakeContainments{err: repository.ErrNotFound}, u, nil, 1},
		{"nil row, nil error", &fakeContainments{}, u, nil, 1},
		{"only mail held", &fakeContainments{row: &models.AccountContainment{UserID: "U1", Mail: true}}, u, ErrTargetContained, 1},
		{"row with every effect off", &fakeContainments{row: &models.AccountContainment{UserID: "U1"}}, u, ErrTargetContained, 1},
		{"read error", &fakeContainments{err: boom}, u, ErrTargetContainmentUnreadable, 1},
		{"admin is refused before any read", &fakeContainments{}, &models.User{ID: "A1", IsAdmin: true}, ErrTargetIsAdmin, 0},
		{"suspended is refused before any read", &fakeContainments{}, &models.User{ID: "SU1", Username: &name, Suspended: true}, ErrTargetSuspended, 0},
	}
	for _, c := range cases {
		got := CheckImportTarget(context.Background(), c.getter, c.u)
		if c.want == nil && got != nil || c.want != nil && !errors.Is(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
		if f := c.getter.(*fakeContainments); f.calls != c.wantCalls {
			t.Errorf("%s: containment read %d times, want %d", c.name, f.calls, c.wantCalls)
		}
	}
	if err := CheckImportTarget(context.Background(), nil, u); err == nil {
		t.Error("nil getter: want an error (fail closed), got nil")
	}
}
