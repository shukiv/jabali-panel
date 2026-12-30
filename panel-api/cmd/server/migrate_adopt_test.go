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

type stubUsers struct {
	repository.UserRepository
	byName map[string]*models.User
}

func (s stubUsers) FindByUsername(_ context.Context, name string) (*models.User, error) {
	if u, ok := s.byName[name]; ok {
		return u, nil
	}
	return nil, repository.ErrNotFound
}

type stubDomains struct{ repository.DomainRepository }

func (stubDomains) FindByName(context.Context, string) (*models.Domain, error) {
	return nil, repository.ErrNotFound
}

type recBinder struct {
	bound []string
	err   error
}

func (r *recBinder) UpdateTargetUser(_ context.Context, _, userID string) error {
	r.bound = append(r.bound, userID)
	return r.err
}

func existingAcct() (*models.User, stubUsers) {
	u := &models.User{ID: "U-OTHER", Username: strp("acct")}
	return u, stubUsers{byName: map[string]*models.User{"acct": u}}
}

// A job whose target_user_id points at an account the job did not create must
// not get past validate: that stamp is also written for an unrelated account
// that merely carries the source user's name.
func TestValidateStage_RefusesUnrelatedExistingAccount(t *testing.T) {
	_, users := existingAcct()
	job := &models.MigrationJob{ID: "J1", TargetUserID: strp("U-OTHER")}
	cb := validateStageCallback(users, stubDomains{}, "acct", false)
	if _, _, err := cb(context.Background(), job, &cpanelRunPayload{}); err == nil {
		t.Fatal("validate accepted an existing account the job did not create")
	}
}

func TestValidateStage_AcceptsAdoptedAndJobCreated(t *testing.T) {
	_, users := existingAcct()
	adopted := &models.MigrationJob{ID: "J1", TargetUserID: strp("U-OTHER")}
	if _, _, err := validateStageCallback(users, stubDomains{}, "acct", true)(context.Background(), adopted, &cpanelRunPayload{}); err != nil {
		t.Fatalf("adopted account refused: %v", err)
	}
	created := &models.MigrationJob{ID: "J2", TargetUserID: strp("U-OTHER"), TargetUserCreated: true}
	if _, _, err := validateStageCallback(users, stubDomains{}, "acct", false)(context.Background(), created, &cpanelRunPayload{}); err != nil {
		t.Fatalf("account created by the job refused on resume: %v", err)
	}
}

// created_by_job is bound to the account id: a job that created some other
// account does not clear this one.
func TestValidateStage_CreatedFlagForAnotherAccountDoesNotCount(t *testing.T) {
	_, users := existingAcct()
	job := &models.MigrationJob{ID: "J1", TargetUserID: strp("U-MINE"), TargetUserCreated: true}
	if _, _, err := validateStageCallback(users, stubDomains{}, "acct", false)(context.Background(), job, &cpanelRunPayload{}); err == nil {
		t.Fatal("validate accepted an account that is not the one the job created")
	}
}

// CLI with no --target-user: the target defaults to the source user, and an
// unrelated account with that name is refused with nothing changed.
func TestAdoptOrRefuse_RefusesUnrelatedAccountWithoutFlag(t *testing.T) {
	u, _ := existingAcct()
	job := &models.MigrationJob{ID: "J1", SourceUser: "acct"}
	b, audited := &recBinder{}, 0
	err := adoptOrRefuseExistingTarget(context.Background(), b, &fakeConts{}, job, u, job.SourceUser, false,
		func(context.Context, *models.MigrationJob, *models.User, string) { audited++ })
	if err == nil || !strings.Contains(err.Error(), "target_user_exists") {
		t.Fatalf("want a target_user_exists refusal, got %v", err)
	}
	if len(b.bound) != 0 || audited != 0 || job.TargetUserID != nil {
		t.Fatalf("refusal changed state: bound=%v audited=%d job.TargetUserID=%v", b.bound, audited, job.TargetUserID)
	}
}

func TestAdoptOrRefuse_AdoptFlagProceedsAndAudits(t *testing.T) {
	u, _ := existingAcct()
	job := &models.MigrationJob{ID: "J1", SourceUser: "acct"}
	b := &recBinder{}
	var gotJob, gotAccount string
	err := adoptOrRefuseExistingTarget(context.Background(), b, &fakeConts{}, job, u, "acct", true,
		func(_ context.Context, j *models.MigrationJob, _ *models.User, account string) {
			gotJob, gotAccount = j.ID, account
		})
	if err != nil {
		t.Fatalf("adopt refused: %v", err)
	}
	if gotJob != "J1" || gotAccount != "acct" {
		t.Fatalf("audit named job=%q account=%q", gotJob, gotAccount)
	}
	if len(b.bound) != 1 || b.bound[0] != "U-OTHER" || job.TargetUserID == nil || *job.TargetUserID != "U-OTHER" || job.TargetUserCreated {
		t.Fatalf("job not bound as adopted: bound=%v job=%+v", b.bound, job)
	}
}

func TestAdoptOrRefuse_ResumeOfJobCreatedAccountNeedsNoFlag(t *testing.T) {
	u, _ := existingAcct()
	job := &models.MigrationJob{ID: "J1", TargetUserID: strp("U-OTHER"), TargetUserCreated: true}
	b, audited := &recBinder{}, 0
	err := adoptOrRefuseExistingTarget(context.Background(), b, &fakeConts{}, job, u, "acct", false,
		func(context.Context, *models.MigrationJob, *models.User, string) { audited++ })
	if err != nil || len(b.bound) != 0 || audited != 0 {
		t.Fatalf("resume: err=%v bound=%v audited=%d", err, b.bound, audited)
	}
}

func TestAdoptOrRefuse_BindFailureStopsTheRun(t *testing.T) {
	u, _ := existingAcct()
	job := &models.MigrationJob{ID: "J1"}
	err := adoptOrRefuseExistingTarget(context.Background(), &recBinder{err: errors.New("db down")}, &fakeConts{}, job, u, "acct", true,
		func(context.Context, *models.MigrationJob, *models.User, string) {})
	if err == nil {
		t.Fatal("a failed bind must stop the run")
	}
}

func TestAdoptOrRefuse_AdminTargetRefusedEvenWithAdopt(t *testing.T) {
	u := &models.User{ID: "A1", Username: strp("boss"), IsAdmin: true}
	b, audited := &recBinder{}, 0
	err := adoptOrRefuseExistingTarget(context.Background(), b, &fakeConts{}, &models.MigrationJob{ID: "J1"}, u, "boss", true,
		func(context.Context, *models.MigrationJob, *models.User, string) { audited++ })
	if !errors.Is(err, migrate.ErrTargetIsAdmin) || len(b.bound) != 0 || audited != 0 {
		t.Fatalf("err=%v bound=%v audited=%d, want ErrTargetIsAdmin and nothing changed", err, b.bound, audited)
	}
}

func TestAdoptOrRefuse_SuspendedTargetCreatedByJobRefused(t *testing.T) {
	u := &models.User{ID: "SU1", Username: strp("held"), Suspended: true}
	job := &models.MigrationJob{ID: "J1", TargetUserID: strp("SU1"), TargetUserCreated: true}
	err := adoptOrRefuseExistingTarget(context.Background(), &recBinder{}, &fakeConts{}, job, u, "held", false,
		func(context.Context, *models.MigrationJob, *models.User, string) {})
	if !errors.Is(err, migrate.ErrTargetSuspended) {
		t.Fatalf("err=%v, want ErrTargetSuspended for a resumed import", err)
	}
}

func TestAdoptOrRefuse_ContainedTargetRefusedEvenWithAdopt(t *testing.T) {
	u, _ := existingAcct()
	b, audited := &recBinder{}, 0
	job := &models.MigrationJob{ID: "J1"}
	err := adoptOrRefuseExistingTarget(context.Background(), b, containedConts(u.ID), job, u, "acct", true,
		func(context.Context, *models.MigrationJob, *models.User, string) { audited++ })
	if !errors.Is(err, migrate.ErrTargetContained) || len(b.bound) != 0 || audited != 0 || job.TargetUserID != nil {
		t.Fatalf("err=%v bound=%v audited=%d job.TargetUserID=%v, want ErrTargetContained and nothing changed", err, b.bound, audited, job.TargetUserID)
	}
}
