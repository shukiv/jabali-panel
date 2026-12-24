package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

func foldersBody(folders []string) string {
	b, _ := json.Marshal(map[string]any{"content": "folders", "compression": "off", "folders": folders})
	return string(b)
}

func postMeFolders(t *testing.T, folders []string) (*httptest.ResponseRecorder, *meCreateAgent) {
	t.Helper()
	ag := &meCreateAgent{}
	key := ssokey.Key{9}
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{
		Users:        stubBackupUsers{u: &models.User{ID: "u1", IsAdmin: true, Email: "a@x.tld"}},
		Destinations: stubBackupDests{},
		Jobs:         &meCreateJobs{},
		Agent:        ag,
		SSOKey:       &key,
	}}
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/me/backups", strings.NewReader(foldersBody(folders)))
	c.Request.Header.Set("Content-Type", "application/json")
	ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
	h.create(c)
	return rec, ag
}

func postAdminFolders(t *testing.T, folders []string) *httptest.ResponseRecorder {
	t.Helper()
	h := &backupHandler{cfg: BackupHandlerConfig{
		Users: stubBackupUsers{u: &models.User{ID: "u1", IsAdmin: true, Email: "a@x.tld"}},
	}}
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Params = gin.Params{{Key: "id", Value: "u1"}}
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/users/u1/backups", strings.NewReader(foldersBody(folders)))
	c.Request.Header.Set("Content-Type", "application/json")
	h.createForUser(c)
	return rec
}

func badFolderLists() map[string][]string {
	many := make([]string, 101)
	for i := range many {
		many[i] = "a"
	}
	return map[string][]string{
		"control": {"a\x01b"}, "newline": {"a\nb"}, "dotdot": {"x/../y"}, "empty": {""},
		"long": {strings.Repeat("a", 4097)}, "many": many,
	}
}

func TestBackupFolders_InvalidIs422OnBothCreateRoutes(t *testing.T) {
	for name, list := range badFolderLists() {
		rec, ag := postMeFolders(t, list)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"invalid_folders"`) {
			t.Errorf("tenant route %s: %d %s", name, rec.Code, rec.Body.String())
		}
		if ag.find("backup.create") != nil {
			t.Errorf("tenant route %s reached the agent", name)
		}
		rec = postAdminFolders(t, list)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"invalid_folders"`) {
			t.Errorf("admin route %s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
}

func TestBackupFolders_ValidListIsPassedThrough(t *testing.T) {
	want := []string{"domains/a.example/public_html", "/home/u1/docs", "x[1]", "d$HOME"}
	rec, ag := postMeFolders(t, want)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	bc := ag.find("backup.create")
	if bc == nil {
		t.Fatal("backup.create not called")
	}
	got, _ := bc.params["folders"].([]string)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("folders = %v, want %v", got, want)
	}
}
