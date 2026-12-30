package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// fakeConts is a containment source: rows by user id, an optional read error,
// and a count of reads. The zero value holds no containment.
type fakeConts struct {
	rows  map[string]*models.AccountContainment
	err   error
	calls int
}

func (f *fakeConts) Get(_ context.Context, userID string) (*models.AccountContainment, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	if r, ok := f.rows[userID]; ok {
		return r, nil
	}
	return nil, repository.ErrNotFound
}

type usersByID struct{ byID map[string]*models.User }

func (s usersByID) FindByID(_ context.Context, id string) (*models.User, error) {
	if u, ok := s.byID[id]; ok {
		return u, nil
	}
	return nil, repository.ErrNotFound
}

func mapStub() usersByID {
	return usersByID{byID: map[string]*models.User{"U1": {ID: "U1", Username: strp("acme")}}}
}

func mappedJob(kind, src, uid string, created bool) *models.MigrationJob {
	return &models.MigrationJob{ID: "J1", SourceKind: kind, SourceUser: src, TargetUserID: &uid, TargetUserCreated: created}
}

func TestImportTargetUsername_MappedUsesMappedAccount(t *testing.T) {
	name, mapped, err := importTargetUsername(context.Background(), mapStub(), &fakeConts{}, mappedJob(models.MigrationSourcePlesk, "domain.com", "U1", false))
	if err != nil || name != "acme" || !mapped {
		t.Fatalf("got name=%q mapped=%v err=%v; want acme, true, nil", name, mapped, err)
	}
}

func TestImportTargetUsername_MappedUserGoneIsErrorNoFallback(t *testing.T) {
	name, mapped, err := importTargetUsername(context.Background(), mapStub(), &fakeConts{}, mappedJob(models.MigrationSourcePlesk, "domain.com", "GONE", false))
	if err == nil || name != "" || !mapped {
		t.Fatalf("got name=%q mapped=%v err=%v; want error, no name", name, mapped, err)
	}
	if !strings.Contains(err.Error(), "J1") || !strings.Contains(err.Error(), "no longer exists") {
		t.Fatalf("error must name the job and say the account is gone: %v", err)
	}
}

func TestImportTargetUsername_UnmappedDefaults(t *testing.T) {
	cases := []struct{ kind, src, want string }{
		{models.MigrationSourcePlesk, "demolab.test", "demolab_test"},
		{models.MigrationSourceCpanel, "alice", "alice"},
	}
	for _, c := range cases {
		name, mapped, err := importTargetUsername(context.Background(), mapStub(), &fakeConts{}, &models.MigrationJob{ID: "J1", SourceKind: c.kind, SourceUser: c.src})
		if err != nil || mapped || name != c.want {
			t.Errorf("%s/%s: got %q mapped=%v err=%v; want %q", c.kind, c.src, name, mapped, err, c.want)
		}
	}
}

func TestAutoKickTarget(t *testing.T) {
	ctx := context.Background()
	// mapped to an existing account the job did not create: no kick
	if n, kick, err := autoKickTarget(ctx, mapStub(), &fakeConts{}, mappedJob(models.MigrationSourcePlesk, "domain.com", "U1", false)); err != nil || kick || n != "acme" {
		t.Errorf("mapped existing: got %q kick=%v err=%v; want acme, no kick", n, kick, err)
	}
	// mapped to an account the job created: kick with that name
	if n, kick, err := autoKickTarget(ctx, mapStub(), &fakeConts{}, mappedJob(models.MigrationSourcePlesk, "domain.com", "U1", true)); err != nil || !kick || n != "acme" {
		t.Errorf("mapped created: got %q kick=%v err=%v; want acme, kick", n, kick, err)
	}
	// unmapped Plesk: kick with the slug
	if n, kick, err := autoKickTarget(ctx, mapStub(), &fakeConts{}, &models.MigrationJob{ID: "J1", SourceKind: models.MigrationSourcePlesk, SourceUser: "demolab.test"}); err != nil || !kick || n != "demolab_test" {
		t.Errorf("unmapped plesk: got %q kick=%v err=%v; want demolab_test, kick", n, kick, err)
	}
	// mapped account gone: error, no kick
	if _, kick, err := autoKickTarget(ctx, mapStub(), &fakeConts{}, mappedJob(models.MigrationSourcePlesk, "domain.com", "GONE", false)); err == nil || kick {
		t.Errorf("mapped gone: want error and no kick, got kick=%v err=%v", kick, err)
	}
}

type errUsers struct{ err error }

func (e errUsers) FindByID(context.Context, string) (*models.User, error) { return nil, e.err }

func adminUsers() usersByID {
	return usersByID{byID: map[string]*models.User{
		"A1":  {ID: "A1", Username: strp("boss"), IsAdmin: true},
		"SU1": {ID: "SU1", Username: strp("held"), Suspended: true},
	}}
}

func TestImportTargetUsername_MappedToAdminIsError(t *testing.T) {
	_, _, err := importTargetUsername(context.Background(), adminUsers(), &fakeConts{}, mappedJob(models.MigrationSourcePlesk, "d.com", "A1", false))
	if !errors.Is(err, migrate.ErrTargetIsAdmin) {
		t.Fatalf("mapped to an admin: err=%v, want ErrTargetIsAdmin", err)
	}
}

func TestAutoKickTarget_MappedToAdminOrSuspendedDoesNotKick(t *testing.T) {
	for _, id := range []string{"A1", "SU1"} {
		if _, kick, err := autoKickTarget(context.Background(), adminUsers(), &fakeConts{}, mappedJob(models.MigrationSourcePlesk, "d.com", id, true)); err == nil || kick {
			t.Errorf("%s: want error and no kick, got kick=%v err=%v", id, kick, err)
		}
	}
}

func TestImportTargetUsername_LookupErrorIsNotNoLongerExists(t *testing.T) {
	_, _, err := importTargetUsername(context.Background(), errUsers{errors.New("db down")}, &fakeConts{}, mappedJob(models.MigrationSourcePlesk, "d.com", "U1", false))
	if err == nil || !strings.Contains(err.Error(), "lookup of mapped account") || strings.Contains(err.Error(), "no longer exists") {
		t.Fatalf("want a lookup-failed error, got %v", err)
	}
}

func containedConts(userID string) *fakeConts {
	return &fakeConts{rows: map[string]*models.AccountContainment{userID: {UserID: userID, Mail: true}}}
}

func TestImportTargetUsername_MappedToContainedAccountIsError(t *testing.T) {
	_, _, err := importTargetUsername(context.Background(), mapStub(), containedConts("U1"), mappedJob(models.MigrationSourcePlesk, "d.com", "U1", false))
	if !errors.Is(err, migrate.ErrTargetContained) {
		t.Fatalf("mapped to a contained account: err=%v, want ErrTargetContained", err)
	}
}

func TestAutoKickTarget_MappedToContainedAccountDoesNotKick(t *testing.T) {
	for _, created := range []bool{false, true} {
		_, kick, err := autoKickTarget(context.Background(), mapStub(), containedConts("U1"), mappedJob(models.MigrationSourcePlesk, "d.com", "U1", created))
		if !errors.Is(err, migrate.ErrTargetContained) || kick {
			t.Errorf("created=%v: want ErrTargetContained and no kick, got kick=%v err=%v", created, kick, err)
		}
	}
}
