package domainops

import (
	"context"
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// ccRepo is a containment store: one row, or a failing read.
type ccRepo struct {
	repository.AccountContainmentRepository
	row *models.AccountContainment
	err error
}

func (r ccRepo) Get(context.Context, string) (*models.AccountContainment, error) {
	if r.err != nil {
		return nil, r.err
	}
	if r.row == nil {
		return nil, repository.ErrNotFound
	}
	return r.row, nil
}

// Create refuses on a containment read error, as the unreadable error and not
// as "contained", and stores nothing; a contained row still says contained.
func TestCreate_ContainmentRead(t *testing.T) {
	uname := "alice"
	owner := &models.User{ID: "u1", Username: &uname}
	for name, tc := range map[string]struct {
		repo ccRepo
		want error
		not  error
	}{
		"read error": {ccRepo{err: errors.New("db down")}, containops.ErrContainmentUnreadable, containops.ErrAccountContained},
		"contained":  {ccRepo{row: &models.AccountContainment{UserID: "u1", SiteOffline: true}}, containops.ErrAccountContained, containops.ErrContainmentUnreadable},
	} {
		t.Run(name, func(t *testing.T) {
			s, l := newCreateStore(), &hookLog{}
			deps := CreateDeps{Domains: s, Users: createOwners{"u1": owner}, Ownership: ownershipPolicy{require: false}, Containments: tc.repo}
			_, err := Create(context.Background(), deps, l.hooks(), CreateInput{OwnerID: "u1", Name: "shop.example.com"})
			if !errors.Is(err, tc.want) || errors.Is(err, tc.not) {
				t.Fatalf("want %v and not %v, got %v", tc.want, tc.not, err)
			}
			if len(s.created) != 0 || len(l.calls) != 0 {
				t.Fatalf("a refused create must store and run nothing: %v %v", s.created, l.calls)
			}
		})
	}
}
