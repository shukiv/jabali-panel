package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type pruneOrderJobs struct {
	*forgetFakeJobs
	active  bool
	created []*models.BackupJob
	counted int
}

func (j *pruneOrderJobs) CountRetainedForUser(ctx context.Context, id string) (int64, error) {
	j.counted++
	return j.forgetFakeJobs.CountRetainedForUser(ctx, id)
}

func (j *pruneOrderJobs) HasActiveOfKind(context.Context, string, string) (bool, error) {
	return j.active, nil
}

func (j *pruneOrderJobs) Create(_ context.Context, job *models.BackupJob) error {
	j.created = append(j.created, job)
	return nil
}

func (j *pruneOrderJobs) MarkStarted(context.Context, string) error { return nil }

type pruneOrderPackages struct {
	repository.PackageRepository
	pkg *models.HostingPackage
}

func (p pruneOrderPackages) FindByID(context.Context, string) (*models.HostingPackage, error) {
	return p.pkg, nil
}

type pruneOrderUsers struct{ repository.UserRepository }

func (pruneOrderUsers) FindByID(context.Context, string) (*models.User, error) {
	id := "prune-order-user"
	return &models.User{ID: id, PackageID: &id}, nil
}

func pruneOrderCall(t *testing.T, h *meBackupHandler, userID string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/me/backups", strings.NewReader(`{}`))
	c.Request.Header.Set("Content-Type", "application/json")
	ginctx.SetClaims(c, &auth.AccessClaims{UserID: userID})
	h.create(c)
	return rec
}

func TestMeCreatePendingAtCapDoesNotPrune(t *testing.T) {
	jobs := &pruneOrderJobs{
		forgetFakeJobs: &forgetFakeJobs{retained: []models.BackupJob{{ID: "old", UserID: "prune-order-user", Kind: models.BackupJobKindAccountBackup}}},
		active:         true,
	}
	ag := &forgetAgent{}
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{
		Jobs: jobs, Agent: ag, Users: pruneOrderUsers{},
		Packages: pruneOrderPackages{pkg: &models.HostingPackage{MaxBackups: 1, BackupRetentionPolicy: "prune", AllowedBackupDestinationKinds: "local"}},
	}}

	rec := pruneOrderCall(t, h, "prune-order-user")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"backup_in_progress"`) {
		t.Fatalf("status = %d body %s, want 409 backup_in_progress", rec.Code, rec.Body)
	}
	if len(ag.forgets) != 0 || len(jobs.deleted) != 0 || len(jobs.created) != 0 {
		t.Fatalf("pending request must not prune or create; forgets=%v deleted=%v created=%d", ag.forgets, jobs.deleted, len(jobs.created))
	}
}

// At the limit under "prune", the new backup is queued and the oldest stays
// until the new one has succeeded.
func TestMeCreateAtCapQueuesWithoutForgetting(t *testing.T) {
	jobs := &pruneOrderJobs{forgetFakeJobs: &forgetFakeJobs{retained: []models.BackupJob{{ID: "old", UserID: "prune-order-user", Kind: models.BackupJobKindAccountBackup, Status: models.BackupJobStatusSucceeded}}}}
	ag := &forgetAgent{}
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{
		Jobs: jobs, Agent: ag, Users: pruneOrderUsers{},
		Packages: pruneOrderPackages{pkg: &models.HostingPackage{MaxBackups: 1, BackupRetentionPolicy: "prune", AllowedBackupDestinationKinds: "local"}},
	}}

	rec := pruneOrderCall(t, h, "prune-order-user")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d body %s, want 201", rec.Code, rec.Body)
	}
	if len(jobs.deleted) != 0 || len(ag.forgets) != 0 || len(jobs.created) != 1 {
		t.Fatalf("want one queued job and nothing forgotten; deleted=%v forgets=%v created=%d", jobs.deleted, ag.forgets, len(jobs.created))
	}
}

// A partial backup that is not the newest succeeded one makes room; the
// succeeded one stays.
func TestMeCreateAtCapForgetsAPartialBackupNotTheSucceededOne(t *testing.T) {
	jobs := &pruneOrderJobs{forgetFakeJobs: &forgetFakeJobs{retained: []models.BackupJob{
		{ID: "A", UserID: "prune-order-user", Kind: models.BackupJobKindAccountBackup, Status: models.BackupJobStatusSucceeded},
		{ID: "B", UserID: "prune-order-user", Kind: models.BackupJobKindAccountBackup, Status: models.BackupJobStatusPartial},
	}}}
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{
		Jobs: jobs, Users: pruneOrderUsers{},
		Packages: pruneOrderPackages{pkg: &models.HostingPackage{MaxBackups: 1, BackupRetentionPolicy: "prune", AllowedBackupDestinationKinds: "local"}},
	}}

	rec := pruneOrderCall(t, h, "prune-order-user")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d body %s, want 201", rec.Code, rec.Body)
	}
	if len(jobs.deleted) != 1 || jobs.deleted[0] != "B" || len(jobs.created) != 1 {
		t.Fatalf("want B forgotten and one queued job; deleted=%v created=%d", jobs.deleted, len(jobs.created))
	}
}

// A succeeded backup next to one still queued or running: the submit slot
// refuses the request (it sees scheduled jobs too) before the limit is looked
// at, so nothing is counted, forgotten or created.
func TestMeCreateWithAQueuedBackupIsRefusedBySubmitSlotBeforeTheLimit(t *testing.T) {
	jobs := &pruneOrderJobs{
		forgetFakeJobs: &forgetFakeJobs{retained: []models.BackupJob{
			{ID: "A", UserID: "prune-order-user", Kind: models.BackupJobKindAccountBackup, Status: models.BackupJobStatusSucceeded},
			{ID: "B", UserID: "prune-order-user", Kind: models.BackupJobKindAccountBackup, Status: models.BackupJobStatusQueued},
		}},
		active: true,
	}
	ag := &forgetAgent{}
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{
		Jobs: jobs, Agent: ag, Users: pruneOrderUsers{},
		Packages: pruneOrderPackages{pkg: &models.HostingPackage{MaxBackups: 1, BackupRetentionPolicy: "prune", AllowedBackupDestinationKinds: "local"}},
	}}

	rec := pruneOrderCall(t, h, "prune-order-user")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"backup_in_progress"`) {
		t.Fatalf("status = %d body %s, want 409 backup_in_progress", rec.Code, rec.Body)
	}
	if jobs.counted != 0 {
		t.Errorf("the limit must not be consulted; CountRetainedForUser called %d times", jobs.counted)
	}
	if len(jobs.deleted) != 0 || len(ag.forgets) != 0 || len(jobs.created) != 0 {
		t.Fatalf("nothing may change; deleted=%v forgets=%v created=%d", jobs.deleted, ag.forgets, len(jobs.created))
	}
}

func TestMeCreateRejectAtCapReleasesSubmitSlot(t *testing.T) {
	jobs := &pruneOrderJobs{forgetFakeJobs: &forgetFakeJobs{retained: []models.BackupJob{{ID: "old", UserID: "prune-order-user", Kind: models.BackupJobKindAccountBackup}}}}
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{
		Jobs: jobs, Users: pruneOrderUsers{},
		Packages: pruneOrderPackages{pkg: &models.HostingPackage{MaxBackups: 1, BackupRetentionPolicy: "reject", AllowedBackupDestinationKinds: "local"}},
	}}

	first := pruneOrderCall(t, h, "prune-order-user")
	second := pruneOrderCall(t, h, "prune-order-user")
	for i, rec := range []*httptest.ResponseRecorder{first, second} {
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"backup_limit_reached"`) {
			t.Fatalf("request %d status = %d body %s, want 403 backup_limit_reached", i+1, rec.Code, rec.Body)
		}
	}
}
