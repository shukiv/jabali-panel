package api

// A tenant's restore upload is limited three ways: the plan must include
// backups, the staged files together stay inside the tenant's disk quota, and
// no chunk is written once the disk is under the host reserve. Stale staged
// files of every account are removed by one pass.

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type stagingUsers struct {
	repository.UserRepository
	admin bool
	noPkg bool
}

func (u stagingUsers) FindByID(_ context.Context, id string) (*models.User, error) {
	name := "u" + id
	user := &models.User{ID: id, Username: &name, IsAdmin: u.admin}
	if !u.noPkg {
		pkgID := "pkg1"
		user.PackageID = &pkgID
	}
	return user, nil
}

type stagingPackages struct {
	repository.PackageRepository
	pkg *models.HostingPackage
}

func (p stagingPackages) FindByID(context.Context, string) (*models.HostingPackage, error) {
	return p.pkg, nil
}

// stagingTenantHandler is the tenant handler for a user on the given plan.
func stagingTenantHandler(users stagingUsers, pkg *models.HostingPackage) *meBackupHandler {
	return &meBackupHandler{cfg: MeBackupsHandlerConfig{Users: users, Packages: stagingPackages{pkg: pkg}}}
}

// withBackups is a plan that includes backups, with diskMB of disk quota.
func withBackups(diskMB uint32) *models.HostingPackage {
	return &models.HostingPackage{MaxBackups: 5, DiskQuotaMB: diskMB}
}

func stagingPost(t *testing.T, handler gin.HandlerFunc, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, target, bytes.NewReader([]byte(body)))
	c.Request.Header.Set("Content-Type", "application/json")
	ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
	handler(c)
	return w
}

func stagingDir(t *testing.T) {
	t.Helper()
	restoreUploadDir = t.TempDir()
	t.Cleanup(func() { restoreUploadDir = "/var/lib/jabali-uploads" })
}

// A plan without backups gets the answer the create route gives, from every
// route of the restore upload, and nothing is staged. So does a user with no
// plan at all.
func TestTenantRestoreUpload_PlanWithoutBackupsRefused(t *testing.T) {
	cases := map[string]struct {
		users stagingUsers
		pkg   *models.HostingPackage
	}{
		"plan without backups": {stagingUsers{}, &models.HostingPackage{MaxBackups: 0}},
		"no plan":              {stagingUsers{noPkg: true}, withBackups(0)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			stagingDir(t)
			h := stagingTenantHandler(tc.users, tc.pkg)
			routes := map[string]gin.HandlerFunc{
				"chunk":   h.restoreUploadChunk,
				"inspect": h.restoreUploadInspect,
				"apply":   h.restoreUploadApply,
			}
			for route, handler := range routes {
				w := stagingPost(t, handler, "/x?upload_id="+testUploadID+"&offset=0", `{"upload_id":"`+testUploadID+`"}`)
				if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"backups_not_included"`) {
					t.Errorf("%s: want 403 backups_not_included, got %d %s", route, w.Code, w.Body)
				}
			}
			if _, err := os.Stat(restoreUploadTenantPath("u1", testUploadID)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a refused plan staged a file: %v", err)
			}
		})
	}
}

// An admin has no plan limit.
func TestTenantRestoreUpload_AdminNeedsNoPlan(t *testing.T) {
	stagingDir(t)
	h := stagingTenantHandler(stagingUsers{admin: true, noPkg: true}, nil)
	w := stagingPost(t, h.restoreUploadChunk, "/x?upload_id="+testUploadID+"&offset=0", "hello")
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d %s", w.Code, w.Body)
	}
}

func writeStaged(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0o640); err != nil {
		t.Fatal(err)
	}
}

// The staged files of one tenant together stay inside the tenant's disk
// quota; what another tenant staged does not count.
func TestTenantRestoreUpload_StagedTotalCappedByQuota(t *testing.T) {
	stagingDir(t)
	h := stagingTenantHandler(stagingUsers{}, withBackups(1)) // 1 MiB of quota
	const quota = 1 << 20
	writeStaged(t, restoreUploadTenantPath("u1", "an-older-upload-1"), quota-4)
	writeStaged(t, restoreUploadTenantPath("u2", "someone-elses-up"), 5<<20)

	over := stagingPost(t, h.restoreUploadChunk, "/x?upload_id="+testUploadID+"&offset=0", "12345")
	if over.Code != http.StatusRequestEntityTooLarge || !strings.Contains(over.Body.String(), `"archive_too_large"`) {
		t.Fatalf("5 bytes over the quota: want 413 archive_too_large, got %d %s", over.Code, over.Body)
	}
	if _, err := os.Stat(restoreUploadTenantPath("u1", testUploadID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused upload left a file: %v", err)
	}

	fits := stagingPost(t, h.restoreUploadChunk, "/x?upload_id="+testUploadID+"&offset=0", "1234")
	if fits.Code != http.StatusOK {
		t.Fatalf("4 bytes that fit: want 200, got %d %s", fits.Code, fits.Body)
	}
}

// With no quota on the plan, one archive is still capped at the fixed limit.
func TestTenantStagedCap(t *testing.T) {
	if got := tenantStagedCap(withBackups(0)); got != maxRestoreUploadBytes {
		t.Errorf("no quota: cap = %d, want %d", got, maxRestoreUploadBytes)
	}
	if got := tenantStagedCap(withBackups(2048)); got != int64(2048)<<20 {
		t.Errorf("2048 MB quota: cap = %d, want %d", got, int64(2048)<<20)
	}
	if got := tenantStagedCap(withBackups(4_000_000_000)); got != maxRestoreUploadBytes {
		t.Errorf("a quota above the fixed limit: cap = %d, want %d", got, maxRestoreUploadBytes)
	}
}

// Under the host reserve a chunk is refused with 507 and the staged file stays
// at the last whole chunk.
func TestRestoreUploadChunk_RefusedUnderHostReserve(t *testing.T) {
	restoreChunkCase(t, func(t *testing.T, post func(int64, string) *httptest.ResponseRecorder, path string) {
		if w := post(0, "hello "); w.Code != http.StatusOK {
			t.Fatalf("chunk 0: %d %s", w.Code, w.Body)
		}
		prev := restoreReserveCheck
		restoreReserveCheck = func(string, int64) error { return errors.New("host reserve: test disk is full") }
		t.Cleanup(func() { restoreReserveCheck = prev })

		w := post(6, "world")
		if w.Code != http.StatusInsufficientStorage || !strings.Contains(w.Body.String(), `"insufficient_storage"`) {
			t.Fatalf("want 507 insufficient_storage, got %d %s", w.Code, w.Body)
		}
		if got := readStaged(t, path); got != "hello " {
			t.Fatalf("staged %q, want the last whole chunk %q", got, "hello ")
		}

		restoreReserveCheck = prev
		if w := post(6, "world"); w.Code != http.StatusOK {
			t.Fatalf("retry at the same offset: %d %s", w.Code, w.Body)
		}
	})
}

// A refused first chunk leaves no file behind.
func TestRestoreUploadChunk_FirstChunkUnderHostReserveLeavesNoFile(t *testing.T) {
	restoreChunkCase(t, func(t *testing.T, post func(int64, string) *httptest.ResponseRecorder, path string) {
		prev := restoreReserveCheck
		restoreReserveCheck = func(string, int64) error { return errors.New("host reserve: test disk is full") }
		t.Cleanup(func() { restoreReserveCheck = prev })

		if w := post(0, "hello "); w.Code != http.StatusInsufficientStorage {
			t.Fatalf("want 507, got %d %s", w.Code, w.Body)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a refused first chunk left a file: %v", err)
		}
	})
}

func ageFile(t *testing.T, path string, age time.Duration) {
	t.Helper()
	old := time.Now().Add(-age)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

// One pass removes the stale tenant staging of every account, keeps what is
// fresh, and touches nothing but plain files with the staging names.
func TestReapRestoreUploads_RemovesStaleOfEveryAccount(t *testing.T) {
	dir := t.TempDir()
	staleOther := filepath.Join(dir, "rupt-"+restoreUploadTenantTag("other")+"-aaaa.tar.zst")
	staleMarker := filepath.Join(dir, "ruot-"+restoreUploadTenantTag("other")+"-aaaa.json")
	fresh := filepath.Join(dir, "rupt-"+restoreUploadTenantTag("other")+"-bbbb.tar.zst")
	adminStale := filepath.Join(dir, "rup-"+restoreUploadAdminTag("other")+"-cccc.tar.zst")
	for _, p := range []string{staleOther, staleMarker, fresh, adminStale} {
		writeStaged(t, p, 8)
	}
	for _, p := range []string{staleOther, staleMarker, adminStale} {
		ageFile(t, p, 2*restoreUploadTTL)
	}
	// A link with a staging name; the file it points at is not staging.
	target := filepath.Join(t.TempDir(), "keep")
	writeStaged(t, target, 8)
	link := filepath.Join(dir, "rupt-"+restoreUploadTenantTag("other")+"-dddd.tar.zst")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	n := reapRestoreUploads(dir, restoreUploadTTL, time.Now())

	if n != 2 {
		t.Errorf("removed %d, want 2", n)
	}
	for _, gone := range []string{staleOther, staleMarker} {
		if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was not removed: %v", filepath.Base(gone), err)
		}
	}
	for _, kept := range []string{fresh, adminStale, link, target} {
		if _, err := os.Lstat(kept); err != nil {
			t.Errorf("%s was removed: %v", filepath.Base(kept), err)
		}
	}
}

func TestTenantStagedOthers_CountsOnlyThisTenantsOtherFiles(t *testing.T) {
	stagingDir(t)
	mine := restoreUploadTenantPath("u1", "mine-upload-aaaa")
	writeStaged(t, mine, 100)
	writeStaged(t, restoreUploadTenantPath("u1", "mine-upload-bbbb"), 30)
	writeStaged(t, restoreUploadTenantPath("u2", "theirs-upload-a"), 999)
	if got := tenantStagedOthers("u1", mine); got != 30 {
		t.Fatalf("others = %d, want 30", got)
	}
}
