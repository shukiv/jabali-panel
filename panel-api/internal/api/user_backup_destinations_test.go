package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	internalbackup "git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/backupmetadata"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

// GH #2907: the /me/backup-destinations handler on in-memory fakes.

const (
	tbdS3Secret   = "S3-SECRET-ACCESS-KEY-0123456789"
	tbdRepoSecret = "restic-repo-password-XYZ-987"
)

// memTBD behaves like the real repository for what the handler relies on:
// every call scoped to the owner, the cap and the unique name decided under
// one lock (the real one holds the owner's users row).
type memTBD struct {
	mu   sync.Mutex
	rows []*models.UserBackupDestination
}

func (m *memTBD) List(_ context.Context, uid string) ([]models.UserBackupDestination, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []models.UserBackupDestination{}
	for _, r := range m.rows {
		if r.UserID == uid {
			out = append(out, *r)
		}
	}
	return out, nil
}

func (m *memTBD) find(uid, id string) *models.UserBackupDestination {
	for _, r := range m.rows {
		if r.UserID == uid && r.ID == id {
			return r
		}
	}
	return nil
}

func (m *memTBD) Get(_ context.Context, uid, id string) (*models.UserBackupDestination, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.find(uid, id); r != nil {
		c := *r
		return &c, nil
	}
	return nil, repository.ErrNotFound
}

func (m *memTBD) nameTaken(uid, name, exceptID string) bool {
	for _, r := range m.rows {
		if r.UserID == uid && r.Name == name && r.ID != exceptID {
			return true
		}
	}
	return false
}

func (m *memTBD) Create(_ context.Context, row *models.UserBackupDestination, max int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, r := range m.rows {
		if r.UserID == row.UserID {
			n++
		}
	}
	if n >= max {
		return repository.ErrUserBackupDestinationLimit
	}
	if m.nameTaken(row.UserID, row.Name, "") {
		return repository.ErrConflict
	}
	c := *row
	m.rows = append(m.rows, &c)
	return nil
}

func (m *memTBD) Update(_ context.Context, row *models.UserBackupDestination) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.find(row.UserID, row.ID)
	if r == nil {
		return repository.ErrNotFound
	}
	if m.nameTaken(row.UserID, row.Name, row.ID) {
		return repository.ErrConflict
	}
	*r = *row
	return nil
}

func (m *memTBD) Delete(_ context.Context, uid, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, r := range m.rows {
		if r.UserID == uid && r.ID == id {
			m.rows = append(m.rows[:i], m.rows[i+1:]...)
			return nil
		}
	}
	return repository.ErrNotFound
}

type tbdUsers struct {
	repository.UserRepository
	byID map[string]*models.User
}

func (u *tbdUsers) FindByID(_ context.Context, id string) (*models.User, error) {
	if x, ok := u.byID[id]; ok {
		return x, nil
	}
	return nil, repository.ErrNotFound
}

type tbdPackages struct {
	repository.PackageRepository
	byID map[string]*models.HostingPackage
}

func (p *tbdPackages) FindByID(_ context.Context, id string) (*models.HostingPackage, error) {
	if x, ok := p.byID[id]; ok {
		return x, nil
	}
	return nil, repository.ErrNotFound
}

type tbdAudit struct {
	mu     sync.Mutex
	events []*models.AuditEvent
}

func (a *tbdAudit) Record(e *models.AuditEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, e)
}

type tbdFixture struct {
	repo  *memTBD
	users *tbdUsers
	pkgs  *tbdPackages
	audit *tbdAudit
	key   *ssokey.Key
	cfg   UserBackupDestinationsHandlerConfig
}

func tbdPtr(s string) *string { return &s }

// Accounts: ua and ub are on a package with both kinds and outbound SSH;
// u-nossh lists sftp but has no outbound SSH; u-none's package has no kinds;
// u-nopkg has no package; u-s3 may add s3 only.
func newTBDFixture() *tbdFixture {
	f := &tbdFixture{repo: &memTBD{}, audit: &tbdAudit{}, key: &ssokey.Key{}}
	f.pkgs = &tbdPackages{byID: map[string]*models.HostingPackage{
		"p-both":  {ID: "p-both", TenantBackupDestinationKinds: "sftp,s3", EgressSSHOut: true},
		"p-nossh": {ID: "p-nossh", TenantBackupDestinationKinds: "sftp,s3", EgressSSHOut: false},
		"p-none":  {ID: "p-none", TenantBackupDestinationKinds: "", EgressSSHOut: true},
		"p-s3":    {ID: "p-s3", TenantBackupDestinationKinds: "s3", EgressSSHOut: true},
	}}
	f.users = &tbdUsers{byID: map[string]*models.User{
		"ua":      {ID: "ua", PackageID: tbdPtr("p-both")},
		"ub":      {ID: "ub", PackageID: tbdPtr("p-both")},
		"u-nossh": {ID: "u-nossh", PackageID: tbdPtr("p-nossh")},
		"u-none":  {ID: "u-none", PackageID: tbdPtr("p-none")},
		"u-nopkg": {ID: "u-nopkg"},
		"u-s3":    {ID: "u-s3", PackageID: tbdPtr("p-s3")},
		"u-gone":  {ID: "u-gone", PackageID: tbdPtr("p-missing")},
		"u-admin": {ID: "u-admin", IsAdmin: true},
	}}
	f.cfg = UserBackupDestinationsHandlerConfig{Repo: f.repo, Users: f.users, Packages: f.pkgs, SSOKey: f.key, Audit: f.audit}
	return f
}

func (f *tbdFixture) do(t *testing.T, method, path string, claims *auth.AccessClaims, body any) (int, map[string]any, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if claims != nil {
			ginctx.SetClaims(c, claims)
		}
	})
	RegisterUserBackupDestinationRoutes(r.Group("/api/v1"), f.cfg)
	var rdr *bytes.Reader
	switch b := body.(type) {
	case nil:
		rdr = bytes.NewReader(nil)
	case string:
		rdr = bytes.NewReader([]byte(b))
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, "/api/v1/me/backup-destinations"+path, rdr)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out, w.Body.String()
}

func as(uid string) *auth.AccessClaims { return &auth.AccessClaims{UserID: uid} }

func sftpBody() map[string]any {
	return map[string]any{
		"name": "offsite", "kind": "sftp", "repo_password": tbdRepoSecret,
		"sftp": map[string]any{"host": "backup.example.com", "user": "bk", "path": "/srv/backups", "key_name": "id_backup"},
	}
}

func s3Body() map[string]any {
	return map[string]any{
		"name": "bucket", "kind": "s3", "secret": tbdS3Secret, "repo_password": tbdRepoSecret,
		"s3": map[string]any{"endpoint": "https://s3.example.com", "bucket": "my-bucket", "access_key_id": "AKIAEXAMPLE"},
	}
}

// edit returns a deep copy of body with fn applied.
func edit(body map[string]any, fn func(m map[string]any)) map[string]any {
	raw, _ := json.Marshal(body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	fn(m)
	return m
}

func errCode(out map[string]any) string {
	s, _ := out["error"].(string)
	return s
}

func TestTBD_CreateValidationCodes(t *testing.T) {
	sftpSub := func(m map[string]any) map[string]any { return m["sftp"].(map[string]any) }
	s3Sub := func(m map[string]any) map[string]any { return m["s3"].(map[string]any) }
	tests := []struct {
		name string
		uid  string
		body map[string]any
		want string
	}{
		{"name empty", "ua", edit(sftpBody(), func(m map[string]any) { m["name"] = "" }), "invalid_name"},
		{"name bad char", "ua", edit(sftpBody(), func(m map[string]any) { m["name"] = "a/b" }), "invalid_name"},
		{"name missing", "ua", edit(sftpBody(), func(m map[string]any) { delete(m, "name") }), "invalid_name"},
		{"kind unknown", "ua", edit(sftpBody(), func(m map[string]any) { m["kind"] = "b2" }), "invalid_kind"},
		{"kind missing", "ua", edit(sftpBody(), func(m map[string]any) { delete(m, "kind") }), "invalid_kind"},
		{"kind not allowed (no kinds)", "u-none", sftpBody(), "kind_not_allowed"},
		{"kind not allowed (no package)", "u-nopkg", s3Body(), "kind_not_allowed"},
		{"kind not allowed (package gone)", "u-gone", s3Body(), "kind_not_allowed"},
		{"kind not allowed (s3 only package, sftp asked)", "u-s3", sftpBody(), "kind_not_allowed"},
		{"admin has no bypass", "u-admin", s3Body(), "kind_not_allowed"},
		{"ssh egress required", "u-nossh", sftpBody(), "ssh_egress_required"},
		{"sftp host missing", "ua", edit(sftpBody(), func(m map[string]any) { delete(sftpSub(m), "host") }), "invalid_host"},
		{"sftp block missing", "ua", edit(sftpBody(), func(m map[string]any) { delete(m, "sftp") }), "invalid_host"},
		{"sftp host bad", "ua", edit(sftpBody(), func(m map[string]any) { sftpSub(m)["host"] = "bad host" }), "invalid_host"},
		{"sftp host localhost", "ua", edit(sftpBody(), func(m map[string]any) { sftpSub(m)["host"] = "localhost" }), "blocked_host"},
		{"sftp host loopback", "ua", edit(sftpBody(), func(m map[string]any) { sftpSub(m)["host"] = "127.0.0.1" }), "blocked_host"},
		{"sftp host metadata", "ua", edit(sftpBody(), func(m map[string]any) { sftpSub(m)["host"] = "169.254.169.254" }), "blocked_host"},
		{"sftp port 0", "ua", edit(sftpBody(), func(m map[string]any) { sftpSub(m)["port"] = 0 }), "invalid_port"},
		{"sftp port too big", "ua", edit(sftpBody(), func(m map[string]any) { sftpSub(m)["port"] = 70000 }), "invalid_port"},
		{"sftp port 2222", "ua", edit(sftpBody(), func(m map[string]any) { sftpSub(m)["port"] = 2222 }), "port_not_allowed"},
		{"sftp user bad", "ua", edit(sftpBody(), func(m map[string]any) { sftpSub(m)["user"] = "a b" }), "invalid_user"},
		{"sftp path bad", "ua", edit(sftpBody(), func(m map[string]any) { sftpSub(m)["path"] = "/a/../b" }), "invalid_path"},
		{"sftp key missing", "ua", edit(sftpBody(), func(m map[string]any) { delete(sftpSub(m), "key_name") }), "invalid_key_name"},
		{"sftp key dotdot", "ua", edit(sftpBody(), func(m map[string]any) { sftpSub(m)["key_name"] = ".." }), "invalid_key_name"},
		{"sftp takes no secret", "ua", edit(sftpBody(), func(m map[string]any) { m["secret"] = "hunter2hunter2" }), "invalid_secret"},
		{"s3 endpoint missing", "ua", edit(s3Body(), func(m map[string]any) { delete(s3Sub(m), "endpoint") }), "invalid_endpoint"},
		{"s3 endpoint http", "ua", edit(s3Body(), func(m map[string]any) { s3Sub(m)["endpoint"] = "http://s3.example.com" }), "invalid_endpoint"},
		{"s3 endpoint userinfo", "ua", edit(s3Body(), func(m map[string]any) { s3Sub(m)["endpoint"] = "https://u:p@s3.example.com" }), "invalid_endpoint"},
		{"s3 endpoint loopback", "ua", edit(s3Body(), func(m map[string]any) { s3Sub(m)["endpoint"] = "https://127.0.0.1" }), "blocked_host"},
		{"s3 endpoint port", "ua", edit(s3Body(), func(m map[string]any) { s3Sub(m)["endpoint"] = "https://s3.example.com:9000" }), "port_not_allowed"},
		{"s3 bucket bad", "ua", edit(s3Body(), func(m map[string]any) { s3Sub(m)["bucket"] = "Bad_Bucket" }), "invalid_bucket"},
		{"s3 prefix bad", "ua", edit(s3Body(), func(m map[string]any) { s3Sub(m)["prefix"] = "../x" }), "invalid_prefix"},
		{"s3 region bad", "ua", edit(s3Body(), func(m map[string]any) { s3Sub(m)["region"] = "US East" }), "invalid_region"},
		{"s3 access key missing", "ua", edit(s3Body(), func(m map[string]any) { delete(s3Sub(m), "access_key_id") }), "invalid_access_key"},
		{"s3 secret missing", "ua", edit(s3Body(), func(m map[string]any) { delete(m, "secret") }), "secret_required"},
		{"s3 secret empty", "ua", edit(s3Body(), func(m map[string]any) { m["secret"] = "" }), "secret_required"},
		{"s3 secret space", "ua", edit(s3Body(), func(m map[string]any) { m["secret"] = "has space in it" }), "invalid_secret"},
		{"repo password missing", "ua", edit(s3Body(), func(m map[string]any) { delete(m, "repo_password") }), "repo_password_required"},
		{"repo password short", "ua", edit(s3Body(), func(m map[string]any) { m["repo_password"] = "short" }), "invalid_repo_password"},
		{"repo password newline", "ua", edit(s3Body(), func(m map[string]any) { m["repo_password"] = "long enough\npassword" }), "invalid_repo_password"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newTBDFixture()
			code, out, raw := f.do(t, http.MethodPost, "", as(tc.uid), tc.body)
			if code != http.StatusUnprocessableEntity || errCode(out) != tc.want {
				t.Fatalf("got %d %s, want 422 %s", code, raw, tc.want)
			}
			if len(f.repo.rows) != 0 {
				t.Fatal("a refused create stored a row")
			}
		})
	}
	t.Run("bad json", func(t *testing.T) {
		f := newTBDFixture()
		code, out, _ := f.do(t, http.MethodPost, "", as("ua"), "{not json")
		if code != http.StatusBadRequest || errCode(out) != "invalid_request" {
			t.Fatalf("got %d %v", code, out)
		}
	})
	t.Run("unauthenticated", func(t *testing.T) {
		f := newTBDFixture()
		code, _, _ := f.do(t, http.MethodPost, "", nil, sftpBody())
		if code != http.StatusUnauthorized {
			t.Fatalf("got %d", code)
		}
	})
}

func TestTBD_CreateOK_BothKinds(t *testing.T) {
	f := newTBDFixture()
	code, out, raw := f.do(t, http.MethodPost, "", as("ua"), sftpBody())
	if code != http.StatusCreated {
		t.Fatalf("sftp create: %d %s", code, raw)
	}
	sftp := out["sftp"].(map[string]any)
	if sftp["host"] != "backup.example.com" || sftp["port"].(float64) != 22 || sftp["key_name"] != "id_backup" {
		t.Fatalf("sftp view: %v", sftp)
	}
	if out["has_secret"] != false || out["has_repo_password"] != true {
		t.Fatalf("flags: %v", out)
	}
	code, out, raw = f.do(t, http.MethodPost, "", as("ua"), s3Body())
	if code != http.StatusCreated {
		t.Fatalf("s3 create: %d %s", code, raw)
	}
	if out["has_secret"] != true || out["s3"].(map[string]any)["endpoint"] != "https://s3.example.com" {
		t.Fatalf("s3 view: %v", out)
	}
}

// Nothing secret in any response, and what is stored is sealed, not plain.
func TestTBD_SecretsNeverLeaveAndAreSealed(t *testing.T) {
	f := newTBDFixture()
	var all strings.Builder
	_, out, raw := f.do(t, http.MethodPost, "", as("ua"), s3Body())
	all.WriteString(raw)
	id := out["id"].(string)
	_, _, raw = f.do(t, http.MethodGet, "", as("ua"), nil)
	all.WriteString(raw)
	_, _, raw = f.do(t, http.MethodPatch, "/"+id, as("ua"), map[string]any{
		"name": "renamed", "secret": tbdS3Secret + "-v2", "repo_password": tbdRepoSecret + "-v2",
	})
	all.WriteString(raw)
	_, _, raw = f.do(t, http.MethodGet, "", as("ua"), nil)
	all.WriteString(raw)
	for _, secret := range []string{tbdS3Secret, tbdRepoSecret, tbdS3Secret + "-v2", tbdRepoSecret + "-v2"} {
		if strings.Contains(all.String(), secret) {
			t.Fatalf("a response carries %q", secret)
		}
	}
	for _, key := range []string{`"secret"`, `"secret_enc"`, `"repo_password"`, `"repo_password_enc"`, `"sftp_host_key"`} {
		if strings.Contains(all.String(), key) {
			t.Fatalf("a response has the key %s", key)
		}
	}

	row := f.repo.rows[0]
	if bytes.Contains(row.SecretEnc, []byte(tbdS3Secret)) || bytes.Contains(row.RepoPasswordEnc, []byte(tbdRepoSecret)) {
		t.Fatal("stored value is not sealed")
	}
	opened, err := f.key.Open(row.SecretEnc)
	if err != nil || string(opened) != tbdS3Secret+"-v2" {
		t.Fatalf("secret_enc opens to %q, %v", opened, err)
	}
	opened, err = f.key.Open(row.RepoPasswordEnc)
	if err != nil || string(opened) != tbdRepoSecret+"-v2" {
		t.Fatalf("repo_password_enc opens to %q, %v", opened, err)
	}
}

// The longest allowed secrets still fit the VARBINARY(1024) columns once sealed.
func TestTBD_LongestSecretsFitTheColumns(t *testing.T) {
	f := newTBDFixture()
	body := s3Body()
	body["secret"] = strings.Repeat("s", 256)
	body["repo_password"] = strings.Repeat("p", 256)
	if code, _, raw := f.do(t, http.MethodPost, "", as("ua"), body); code != http.StatusCreated {
		t.Fatalf("%d %s", code, raw)
	}
	row := f.repo.rows[0]
	if len(row.SecretEnc) > 1024 || len(row.RepoPasswordEnc) > 1024 {
		t.Fatalf("sealed sizes %d / %d exceed the column", len(row.SecretEnc), len(row.RepoPasswordEnc))
	}
}

func TestTBD_NoSSOKeyStoresNothing(t *testing.T) {
	f := newTBDFixture()
	f.cfg.SSOKey = nil
	code, out, _ := f.do(t, http.MethodPost, "", as("ua"), s3Body())
	if code != http.StatusServiceUnavailable || errCode(out) != "sso_key_unavailable" || len(f.repo.rows) != 0 {
		t.Fatalf("got %d %v rows=%d", code, out, len(f.repo.rows))
	}
}

func TestTBD_CrossTenant(t *testing.T) {
	f := newTBDFixture()
	_, out, _ := f.do(t, http.MethodPost, "", as("ua"), s3Body())
	id := out["id"].(string)

	// B never sees A's row in its list.
	code, out, raw := f.do(t, http.MethodGet, "", as("ub"), nil)
	if code != http.StatusOK || out["total"].(float64) != 0 || strings.Contains(raw, id) || strings.Contains(raw, "my-bucket") {
		t.Fatalf("B's list: %d %s", code, raw)
	}
	// PATCH and DELETE of A's id by B: 404 not_found, the same as an id that
	// does not exist, and A's row is untouched.
	_, _, missing := f.do(t, http.MethodPatch, "/01HZMISSING000000000000000", as("ub"), map[string]any{"name": "x"})
	code, _, raw = f.do(t, http.MethodPatch, "/"+id, as("ub"), map[string]any{"name": "hijacked"})
	if code != http.StatusNotFound || raw != missing || !strings.Contains(raw, `"not_found"`) {
		t.Fatalf("B PATCH: %d %s (missing id answers %s)", code, raw, missing)
	}
	code, _, raw = f.do(t, http.MethodDelete, "/"+id, as("ub"), nil)
	if code != http.StatusNotFound || !strings.Contains(raw, `"not_found"`) {
		t.Fatalf("B DELETE: %d %s", code, raw)
	}
	if len(f.repo.rows) != 1 || f.repo.rows[0].Name != "bucket" || f.repo.rows[0].UserID != "ua" {
		t.Fatalf("A's row changed: %+v", f.repo.rows)
	}
	// A still can.
	if code, _, _ := f.do(t, http.MethodDelete, "/"+id, as("ua"), nil); code != http.StatusNoContent {
		t.Fatalf("A DELETE: %d", code)
	}
}

func TestTBD_PlanGate(t *testing.T) {
	f := newTBDFixture()
	for _, tc := range []struct {
		uid  string
		want []string
	}{
		{"ua", []string{"sftp", "s3"}},
		{"u-nossh", []string{"s3"}}, // sftp listed in the package but its firewall has :22 closed
		{"u-s3", []string{"s3"}},
		{"u-none", nil},
		{"u-nopkg", nil},
		{"u-gone", nil},
		{"u-admin", nil},
	} {
		code, out, raw := f.do(t, http.MethodGet, "", as(tc.uid), nil)
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.uid, code, raw)
		}
		if !strings.Contains(raw, `"allowed_kinds":[`) || strings.Contains(raw, `"data":null`) {
			t.Fatalf("%s: allowed_kinds and data must be arrays: %s", tc.uid, raw)
		}
		var got []string
		for _, k := range out["allowed_kinds"].([]any) {
			got = append(got, k.(string))
		}
		if !reflect.DeepEqual(got, tc.want) || out["max"].(float64) != 5 {
			t.Fatalf("%s: allowed_kinds %v max %v, want %v", tc.uid, got, out["max"], tc.want)
		}
	}
}

// A row whose kind the package no longer allows is still listed and can be
// deleted, but not changed.
func TestTBD_RowsOfARemovedKindStayListedAndDeletable(t *testing.T) {
	f := newTBDFixture()
	_, out, _ := f.do(t, http.MethodPost, "", as("ua"), sftpBody())
	id := out["id"].(string)

	f.pkgs.byID["p-both"].TenantBackupDestinationKinds = "s3"
	code, out, raw := f.do(t, http.MethodGet, "", as("ua"), nil)
	if code != http.StatusOK || out["total"].(float64) != 1 {
		t.Fatalf("list: %d %s", code, raw)
	}
	code, out, _ = f.do(t, http.MethodPatch, "/"+id, as("ua"), map[string]any{"name": "new"})
	if code != http.StatusUnprocessableEntity || errCode(out) != "kind_not_allowed" {
		t.Fatalf("PATCH: %d %v", code, out)
	}
	// Outbound SSH taken away: the same refusal for an sftp row.
	f.pkgs.byID["p-both"].TenantBackupDestinationKinds = "sftp,s3"
	f.pkgs.byID["p-both"].EgressSSHOut = false
	code, out, _ = f.do(t, http.MethodPatch, "/"+id, as("ua"), map[string]any{"name": "new"})
	if code != http.StatusUnprocessableEntity || errCode(out) != "ssh_egress_required" {
		t.Fatalf("PATCH without egress: %d %v", code, out)
	}
	if code, _, _ := f.do(t, http.MethodDelete, "/"+id, as("ua"), nil); code != http.StatusNoContent {
		t.Fatalf("DELETE: %d", code)
	}
}

func TestTBD_CapOfFiveAndNameTaken(t *testing.T) {
	f := newTBDFixture()
	for i := 0; i < 5; i++ {
		body := edit(s3Body(), func(m map[string]any) { m["name"] = "d" + string(rune('a'+i)) })
		if code, _, raw := f.do(t, http.MethodPost, "", as("ua"), body); code != http.StatusCreated {
			t.Fatalf("create %d: %d %s", i, code, raw)
		}
	}
	code, out, _ := f.do(t, http.MethodPost, "", as("ua"), edit(s3Body(), func(m map[string]any) { m["name"] = "sixth" }))
	if code != http.StatusConflict || errCode(out) != "limit_reached" {
		t.Fatalf("6th: %d %v", code, out)
	}
	// The cap is per account.
	if code, _, _ := f.do(t, http.MethodPost, "", as("ub"), s3Body()); code != http.StatusCreated {
		t.Fatalf("B's first: %d", code)
	}
	// Same name: taken for A (a PATCH rename too), free for B.
	f.repo.rows = f.repo.rows[:2]
	code, out, _ = f.do(t, http.MethodPost, "", as("ua"), edit(s3Body(), func(m map[string]any) { m["name"] = "da" }))
	if code != http.StatusConflict || errCode(out) != "name_taken" {
		t.Fatalf("dup name: %d %v", code, out)
	}
	code, out, _ = f.do(t, http.MethodPatch, "/"+f.repo.rows[1].ID, as("ua"), map[string]any{"name": "da"})
	if code != http.StatusConflict || errCode(out) != "name_taken" {
		t.Fatalf("rename onto a taken name: %d %v", code, out)
	}
}

// Parallel creates against the cap: exactly 5 succeed. The fake decides the
// count and the insert under one lock, as the real repository does under the
// owner's row lock; the SQL order is asserted in the repository test.
func TestTBD_ParallelCreatesNeverPassTheCap(t *testing.T) {
	f := newTBDFixture()
	var wg sync.WaitGroup
	var mu sync.Mutex
	created, limited := 0, 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := edit(s3Body(), func(m map[string]any) { m["name"] = "p" + string(rune('a'+i)) })
			code, out, _ := f.do(t, http.MethodPost, "", as("ua"), body)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case code == http.StatusCreated:
				created++
			case code == http.StatusConflict && errCode(out) == "limit_reached":
				limited++
			}
		}(i)
	}
	wg.Wait()
	if created != 5 || limited != 15 || len(f.repo.rows) != 5 {
		t.Fatalf("created %d, limited %d, stored %d", created, limited, len(f.repo.rows))
	}
}

func TestTBD_PatchKeepsAndReplacesSecrets(t *testing.T) {
	f := newTBDFixture()
	_, out, _ := f.do(t, http.MethodPost, "", as("ua"), s3Body())
	id := out["id"].(string)
	before := *f.repo.rows[0]

	for name, body := range map[string]map[string]any{
		"absent":        {"name": "n1"},
		"empty strings": {"name": "n2", "secret": "", "repo_password": ""},
	} {
		if code, _, raw := f.do(t, http.MethodPatch, "/"+id, as("ua"), body); code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, code, raw)
		}
		row := f.repo.rows[0]
		if !bytes.Equal(row.SecretEnc, before.SecretEnc) || !bytes.Equal(row.RepoPasswordEnc, before.RepoPasswordEnc) {
			t.Fatalf("%s: a secret changed", name)
		}
	}
	if code, _, _ := f.do(t, http.MethodPatch, "/"+id, as("ua"), map[string]any{"secret": "short secret"}); code != http.StatusUnprocessableEntity {
		t.Fatalf("a bad new secret: %d", code)
	}
	if code, _, raw := f.do(t, http.MethodPatch, "/"+id, as("ua"), map[string]any{"secret": "NEW-SECRET-VALUE-1"}); code != http.StatusOK {
		t.Fatalf("new secret: %d %s", code, raw)
	}
	row := f.repo.rows[0]
	if bytes.Equal(row.SecretEnc, before.SecretEnc) || !bytes.Equal(row.RepoPasswordEnc, before.RepoPasswordEnc) {
		t.Fatal("only the secret should have been replaced")
	}
	if p, _ := f.key.Open(row.SecretEnc); string(p) != "NEW-SECRET-VALUE-1" {
		t.Fatalf("secret opens to %q", p)
	}
	// kind is not patchable; an sftp row takes no secret.
	if code, out, _ := f.do(t, http.MethodPatch, "/"+id, as("ua"), map[string]any{"kind": "sftp"}); code != http.StatusUnprocessableEntity || errCode(out) != "invalid_kind" {
		t.Fatalf("kind change: %d %v", code, out)
	}
	if code, out, _ := f.do(t, http.MethodPatch, "/"+id, as("ua"), map[string]any{"kind": "s3", "name": "same-kind-ok"}); code != http.StatusOK {
		t.Fatalf("same kind sent: %d %v", code, out)
	}
	_, out, _ = f.do(t, http.MethodPost, "", as("ua"), sftpBody())
	if code, out, _ := f.do(t, http.MethodPatch, "/"+out["id"].(string), as("ua"), map[string]any{"secret": "a-password-12345"}); code != http.StatusUnprocessableEntity || errCode(out) != "invalid_secret" {
		t.Fatalf("sftp secret: %d %v", code, out)
	}
}

const tbdPinnedKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"

func tbdSeedSFTPWithHostKey(t *testing.T, f *tbdFixture) string {
	t.Helper()
	_, out, raw := f.do(t, http.MethodPost, "", as("ua"), sftpBody())
	if out["id"] == nil {
		t.Fatalf("seed: %s", raw)
	}
	key := tbdPinnedKey
	f.repo.rows[0].SFTPHostKey = &key
	return out["id"].(string)
}

func TestTBD_PatchHostOrUserChangeClearsThePinnedHostKey(t *testing.T) {
	sftp := func(k, v string) map[string]any { return map[string]any{"sftp": map[string]any{k: v}} }
	for name, body := range map[string]map[string]any{
		"host changed": sftp("host", "other.example.com"),
		"user changed": sftp("user", "someone"),
	} {
		t.Run(name, func(t *testing.T) {
			f := newTBDFixture()
			id := tbdSeedSFTPWithHostKey(t, f)
			if code, _, raw := f.do(t, http.MethodPatch, "/"+id, as("ua"), body); code != http.StatusOK {
				t.Fatalf("%d %s", code, raw)
			}
			if f.repo.rows[0].SFTPHostKey != nil {
				t.Fatal("the host key of the old server is still pinned")
			}
		})
	}
	for name, body := range map[string]map[string]any{
		"same host resent": sftp("host", "BACKUP.example.com."),
		"path changed":     sftp("path", "/other/dir"),
		"key name changed": sftp("key_name", "id_other"),
		"port 22 resent":   {"sftp": map[string]any{"port": 22}},
		"name only":        {"name": "renamed"},
		"unknown fields":   {"sftp": map[string]any{"sftp_host_key": "x", "host_key_fingerprint": "y"}},
	} {
		t.Run("kept: "+name, func(t *testing.T) {
			f := newTBDFixture()
			id := tbdSeedSFTPWithHostKey(t, f)
			if code, _, raw := f.do(t, http.MethodPatch, "/"+id, as("ua"), body); code != http.StatusOK {
				t.Fatalf("%d %s", code, raw)
			}
			if k := f.repo.rows[0].SFTPHostKey; k == nil || *k != tbdPinnedKey {
				t.Fatal("the pinned host key was dropped")
			}
		})
	}
}

// The host key and its fingerprint are server-set: no input field reaches them.
func TestTBD_HostKeyIsNeverSettableFromInput(t *testing.T) {
	forged := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFORGEDFORGEDFORGEDFORGEDFORGEDFORGEDFORGEDFORG"
	f := newTBDFixture()
	body := edit(sftpBody(), func(m map[string]any) {
		m["sftp_host_key"] = forged
		m["host_key_fingerprint"] = "SHA256:forged"
		s := m["sftp"].(map[string]any)
		s["sftp_host_key"] = forged
		s["host_key"] = forged
		s["host_key_fingerprint"] = "SHA256:forged"
	})
	code, out, raw := f.do(t, http.MethodPost, "", as("ua"), body)
	if code != http.StatusCreated {
		t.Fatalf("%d %s", code, raw)
	}
	if f.repo.rows[0].SFTPHostKey != nil {
		t.Fatal("create stored a host key from input")
	}
	if strings.Contains(raw, "forged") || out["sftp"].(map[string]any)["host_key_fingerprint"] != nil {
		t.Fatalf("response shows an input-supplied key: %s", raw)
	}

	id := out["id"].(string)
	real := tbdPinnedKey
	f.repo.rows[0].SFTPHostKey = &real
	code, _, raw = f.do(t, http.MethodPatch, "/"+id, as("ua"), map[string]any{
		"sftp_host_key": forged, "host_key_fingerprint": "SHA256:forged",
		"sftp": map[string]any{"sftp_host_key": forged, "host_key": forged, "host_key_fingerprint": "SHA256:forged"},
	})
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, raw)
	}
	if k := f.repo.rows[0].SFTPHostKey; k == nil || *k != real {
		t.Fatal("PATCH replaced the stored host key from input")
	}
}

func TestTBD_FingerprintIsSHA256OfTheKeyBlobAndTheKeyIsNeverShown(t *testing.T) {
	f := newTBDFixture()
	tbdSeedSFTPWithHostKey(t, f)
	_, out, raw := f.do(t, http.MethodGet, "", as("ua"), nil)
	blob, _ := base64.StdEncoding.DecodeString(strings.Fields(tbdPinnedKey)[1])
	sum := sha256.Sum256(blob)
	want := "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
	got := out["data"].([]any)[0].(map[string]any)["sftp"].(map[string]any)["host_key_fingerprint"]
	if got != want {
		t.Fatalf("fingerprint %v, want %s", got, want)
	}
	if strings.Contains(raw, strings.Fields(tbdPinnedKey)[1]) {
		t.Fatal("the host key itself is in the response")
	}
}

func TestTBD_Audit(t *testing.T) {
	f := newTBDFixture()
	_, out, _ := f.do(t, http.MethodPost, "", as("ua"), s3Body())
	id := out["id"].(string)
	f.do(t, http.MethodPatch, "/"+id, as("ua"), map[string]any{"name": "renamed", "secret": "ANOTHER-SECRET-1"})
	f.do(t, http.MethodDelete, "/"+id, &auth.AccessClaims{UserID: "ua", ImpersonatedBy: "admin1", ImpersonatorIsAdmin: true}, nil)
	f.do(t, http.MethodDelete, "/"+id, as("ua"), nil) // 404: no event

	var actions []string
	for _, e := range f.audit.events {
		actions = append(actions, e.Action)
		blob, _ := json.Marshal(e)
		for _, secret := range []string{tbdS3Secret, tbdRepoSecret, "ANOTHER-SECRET-1", "s3.example.com", "my-bucket", "AKIAEXAMPLE"} {
			if strings.Contains(string(blob), secret) {
				t.Fatalf("audit event carries %q: %s", secret, blob)
			}
		}
		var meta map[string]any
		_ = json.Unmarshal(e.Meta, &meta)
		if meta["id"] != id || meta["kind"] != "s3" || len(meta) != 3 {
			t.Fatalf("meta %v", meta)
		}
	}
	want := []string{"tenant_backup_destination.create", "tenant_backup_destination.update", "tenant_backup_destination.delete"}
	if !reflect.DeepEqual(actions, want) {
		t.Fatalf("actions %v, want %v", actions, want)
	}
	if e := f.audit.events[1]; !strings.Contains(string(e.Meta), `"renamed"`) {
		t.Fatalf("update meta %s", e.Meta)
	}
	// Under act-as the admin is the actor and the account the subject.
	del := f.audit.events[2]
	if del.ActorUserID == nil || *del.ActorUserID != "admin1" || del.ActorKind != models.AuditActorAdmin || *del.SubjectUserID != "ua" {
		t.Fatalf("delete under act-as: actor %v kind %s subject %v", del.ActorUserID, del.ActorKind, del.SubjectUserID)
	}
	if c := f.audit.events[0]; *c.ActorUserID != "ua" || c.ActorKind != models.AuditActorUser {
		t.Fatalf("create actor %v %s", c.ActorUserID, c.ActorKind)
	}
}

// A destination (name, host, endpoint) must not travel in the account backup
// metadata: Build has no destination source and the bundle carries none.
func TestTBD_AccountMetadataHoldsNoDestination(t *testing.T) {
	f := newTBDFixture()
	f.do(t, http.MethodPost, "", as("ua"), s3Body())
	f.do(t, http.MethodPost, "", as("ua"), sftpBody())

	depsType := reflect.TypeOf(backupmetadata.Deps{})
	want := reflect.TypeFor[repository.UserBackupDestinationRepository]()
	for i := 0; i < depsType.NumField(); i++ {
		if depsType.Field(i).Type == want {
			t.Fatalf("backupmetadata.Deps.%s is a tenant destination repository", depsType.Field(i).Name)
		}
	}
	meta := backupmetadata.Build(context.Background(), f.users.byID["ua"], backupmetadata.Deps{Users: f.users})
	blob, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"offsite", "bucket", "backup.example.com", "s3.example.com", "my-bucket", "AKIAEXAMPLE", "id_backup", "repo_password", "secret_enc"} {
		if strings.Contains(string(blob), s) {
			t.Fatalf("AccountMetadata contains %q", s)
		}
	}
}

// 1b sends the whole sftp/s3 object on every PATCH, kind included.
func TestTBD_PatchWithTheFullObject(t *testing.T) {
	f := newTBDFixture()
	id := tbdSeedSFTPWithHostKey(t, f)
	full := func(host string) map[string]any {
		return map[string]any{"name": "offsite", "kind": "sftp", "sftp": map[string]any{
			"host": host, "port": 22, "user": "bk", "path": "/srv/backups", "key_name": "id_backup"}}
	}
	if code, _, raw := f.do(t, http.MethodPatch, "/"+id, as("ua"), full("backup.example.com")); code != http.StatusOK {
		t.Fatalf("same kind, unchanged values: %d %s", code, raw)
	}
	if k := f.repo.rows[0].SFTPHostKey; k == nil || *k != tbdPinnedKey {
		t.Fatal("unchanged host/port/user must keep the pinned host key")
	}
	if code, _, raw := f.do(t, http.MethodPatch, "/"+id, as("ua"), full("other.example.com")); code != http.StatusOK {
		t.Fatalf("changed host: %d %s", code, raw)
	}
	if f.repo.rows[0].SFTPHostKey != nil {
		t.Fatal("a changed host must clear the pinned host key")
	}
	body := full("other.example.com")
	body["kind"] = "s3"
	if code, out, _ := f.do(t, http.MethodPatch, "/"+id, as("ua"), body); code != http.StatusUnprocessableEntity || errCode(out) != "invalid_kind" {
		t.Fatalf("different kind: %d %v", code, out)
	}
}

func TestTBD_PatchEmptyPrefixAndRegionClearAbsentKeeps(t *testing.T) {
	f := newTBDFixture()
	b := s3Body()
	b["s3"].(map[string]any)["prefix"] = "site/a"
	b["s3"].(map[string]any)["region"] = "eu-west-1"
	_, out, raw := f.do(t, http.MethodPost, "", as("ua"), b)
	id, _ := out["id"].(string)
	if id == "" {
		t.Fatal(raw)
	}
	if code, _, raw := f.do(t, http.MethodPatch, "/"+id, as("ua"), map[string]any{"s3": map[string]any{"bucket": "my-bucket"}}); code != http.StatusOK {
		t.Fatalf("%d %s", code, raw)
	}
	if r := f.repo.rows[0]; r.S3Prefix != "site/a" || r.S3Region != "eu-west-1" {
		t.Fatalf("absent prefix/region must keep: %q %q", r.S3Prefix, r.S3Region)
	}
	if code, _, raw := f.do(t, http.MethodPatch, "/"+id, as("ua"), map[string]any{"s3": map[string]any{"prefix": "", "region": ""}}); code != http.StatusOK {
		t.Fatalf("%d %s", code, raw)
	}
	if r := f.repo.rows[0]; r.S3Prefix != "" || r.S3Region != "" {
		t.Fatalf("empty prefix/region must clear: %q %q", r.S3Prefix, r.S3Region)
	}
}

// The bundle's own type has no place for a tenant destination or a sealed
// backup credential: no field anywhere in AccountMetadata is named for one.
func TestTBD_AccountMetadataTypeHasNoDestinationField(t *testing.T) {
	seen := map[reflect.Type]bool{}
	var walk func(rt reflect.Type, path string)
	walk = func(rt reflect.Type, path string) {
		for rt.Kind() == reflect.Ptr || rt.Kind() == reflect.Slice || rt.Kind() == reflect.Array || rt.Kind() == reflect.Map {
			rt = rt.Elem()
		}
		if rt.Kind() != reflect.Struct || seen[rt] {
			return
		}
		seen[rt] = true
		for i := 0; i < rt.NumField(); i++ {
			f := rt.Field(i)
			name := strings.ToLower(f.Name + " " + f.Tag.Get("json"))
			if strings.Contains(name, "destination") || strings.Contains(name, "repo_password") || strings.Contains(name, "repopassword") {
				t.Fatalf("AccountMetadata%s.%s looks like a backup destination or its credential", path, f.Name)
			}
			walk(f.Type, path+"."+f.Name)
		}
	}
	walk(reflect.TypeOf(internalbackup.AccountMetadata{}), "")
	if len(seen) < 3 {
		t.Fatalf("walked only %d struct types; the check is not looking at the bundle", len(seen))
	}
}
