package api

// The chown response carries the moved users' new passwords once, with
// no-store headers, and no password reaches the audit row or the log.

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type chownRotAgent struct{ rotated map[string]string }

func (a *chownRotAgent) Call(_ context.Context, command string, params any) (json.RawMessage, error) {
	switch command {
	case "db_user.rotate_password":
		m := params.(map[string]any)
		if a.rotated == nil {
			a.rotated = map[string]string{}
		}
		a.rotated[m["db_user_name"].(string)] = m["new_password"].(string)
	case "db.processlist":
		return json.RawMessage(`{"processes":[]}`), nil
	}
	return json.RawMessage(`{}`), nil
}

type chownRotUsers struct {
	repository.UserRepository
	byID map[string]*models.User
}

func (r *chownRotUsers) FindByID(_ context.Context, id string) (*models.User, error) {
	if u, ok := r.byID[id]; ok {
		return u, nil
	}
	return nil, repository.ErrNotFound
}

type chownRotDBs struct {
	repository.DatabaseRepository
	row *models.Database
}

func (r *chownRotDBs) FindByID(context.Context, string) (*models.Database, error) { return r.row, nil }
func (r *chownRotDBs) CountByUserID(context.Context, string) (int64, error)       { return 0, nil }
func (r *chownRotDBs) ExistsByUserAndName(context.Context, string, string) (bool, error) {
	return false, nil
}
func (r *chownRotDBs) TransferOwner(context.Context, string, string, string) error { return nil }

type chownRotDBUsers struct {
	repository.DatabaseUserRepository
	du     *models.DatabaseUser
	hashes map[string]string
}

func (r *chownRotDBUsers) FindByID(context.Context, string) (*models.DatabaseUser, error) {
	return r.du, nil
}
func (r *chownRotDBUsers) ExistsByUserAndUsername(context.Context, string, string) (bool, error) {
	return false, nil
}
func (r *chownRotDBUsers) CountByUserID(context.Context, string) (int64, error) { return 0, nil }
func (r *chownRotDBUsers) TransferOwner(context.Context, string, string, string) error {
	return nil
}
func (r *chownRotDBUsers) UpdatePasswordHash(_ context.Context, id, h string) error {
	r.hashes[id] = h
	return nil
}

type chownRotGrants struct {
	repository.DatabaseUserGrantRepository
	g models.DatabaseUserGrant
}

func (r *chownRotGrants) ListByDatabaseID(context.Context, string) ([]models.DatabaseUserGrant, error) {
	return []models.DatabaseUserGrant{r.g}, nil
}
func (r *chownRotGrants) ListByDatabaseUserID(context.Context, string) ([]models.DatabaseUserGrant, error) {
	return []models.DatabaseUserGrant{r.g}, nil
}

type chownRotInstalls struct {
	repository.ApplicationInstallRepository
}

func (chownRotInstalls) FindByDBID(context.Context, string) (*models.ApplicationInstall, error) {
	return nil, repository.ErrNotFound
}

type chownRotAudit struct {
	repository.AuditEventRepository
	events []*models.AuditEvent
}

func (r *chownRotAudit) Create(_ context.Context, e *models.AuditEvent) error {
	r.events = append(r.events, e)
	return nil
}

func TestDatabaseChown_ReturnsRotatedPasswordsOnceWithNoStoreAndNoLeak(t *testing.T) {
	gin.SetMode(gin.TestMode)
	un := func(s string) *string { return &s }
	uid := uint32(1002)
	ag := &chownRotAgent{}
	audit := &chownRotAudit{}
	dus := &chownRotDBUsers{
		du:     &models.DatabaseUser{ID: "du1", UserID: "alice", Username: "alice_web", Engine: "mariadb"},
		hashes: map[string]string{},
	}
	h := &databaseHandler{cfg: DatabaseHandlerConfig{
		Users: &chownRotUsers{byID: map[string]*models.User{
			"alice": {ID: "alice", Username: un("alice"), LinuxUID: func() *uint32 { v := uint32(1001); return &v }()},
			"bob":   {ID: "bob", Username: un("bob"), LinuxUID: &uid},
		}},
		Databases:      &chownRotDBs{row: &models.Database{ID: "db1", UserID: "alice", Name: "alice_blog", Engine: "mariadb"}},
		DatabaseUsers:  dus,
		DatabaseGrants: &chownRotGrants{g: models.DatabaseUserGrant{ID: "g1", DatabaseID: "db1", DatabaseUserID: "du1", Privileges: "ALL"}},
		Packages:       nil,
		Installs:       chownRotInstalls{},
		Agent:          ag,
		AuditEvents:    audit,
	}}
	// Packages is required by dbops.ReassignDatabaseOwner; an empty fake keeps it non-nil.
	h.cfg.Packages = chownRotPackages{}

	var logBuf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "admin1", IsAdmin: true, Source: auth.SourceKratos, AuthenticatedAt: time.Now()})
	})
	r.POST("/admin/databases/:id/chown", h.chown)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/databases/db1/chown", strings.NewReader(`{"new_owner_id":"bob"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	if w.Header().Get("Pragma") != "no-cache" {
		t.Errorf("Pragma = %q, want no-cache", w.Header().Get("Pragma"))
	}
	var body struct {
		Rotated []struct {
			DBUserName string `json:"db_user_name"`
			Password   string `json:"password"`
		} `json:"rotated_passwords"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Rotated) != 1 || body.Rotated[0].DBUserName != "bob_web" || body.Rotated[0].Password == "" {
		t.Fatalf("rotated_passwords = %+v", body.Rotated)
	}
	pw := body.Rotated[0].Password
	if ag.rotated["bob_web"] != pw {
		t.Errorf("response password differs from the one set on the box")
	}
	if len(audit.events) != 1 {
		t.Fatalf("audit events = %d, want 1", len(audit.events))
	}
	if strings.Contains(string(audit.events[0].Meta), pw) || strings.Contains(logBuf.String(), pw) {
		t.Errorf("new password leaked into the audit meta or the log")
	}
}

type chownRotPackages struct{ repository.PackageRepository }
