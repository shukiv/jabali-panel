package api

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/audit"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

// GH #2907 — a tenant's own remote backup destinations (SFTP key-only, or an
// S3-compatible store), limited by the hosting package.
//
// This slice stores and validates them; nothing here connects to a
// destination. The S3 secret key and the restic repository password are
// sealed with the sso key, written only here and never returned, logged or
// put in an audit row. Every query is scoped to the session's user: another
// account's id is a 404, the same as a missing one. There is no admin bypass:
// the routes act on the caller's own account.

// tbdErr writes the contract's error body.
func tbdErr(c *gin.Context, status int, code string) {
	c.JSON(status, gin.H{"status": "error", "error": code})
}

// UserBackupDestinationsHandlerConfig wires /me/backup-destinations.
type UserBackupDestinationsHandlerConfig struct {
	Repo     repository.UserBackupDestinationRepository
	Users    repository.UserRepository
	Packages repository.PackageRepository
	SSOKey   *ssokey.Key
	Audit    audit.Recorder
	Log      *slog.Logger
	// RateLimit bounds the write routes per user (nil in tests).
	RateLimit gin.HandlerFunc
}

// RegisterUserBackupDestinationRoutes mounts /me/backup-destinations under v1.
func RegisterUserBackupDestinationRoutes(g *gin.RouterGroup, cfg UserBackupDestinationsHandlerConfig) {
	if cfg.Repo == nil || cfg.Users == nil || cfg.Packages == nil {
		panic("api.RegisterUserBackupDestinationRoutes: nil dep")
	}
	h := &tbdHandler{cfg: cfg}
	write := func(f gin.HandlerFunc) []gin.HandlerFunc {
		if cfg.RateLimit != nil {
			return []gin.HandlerFunc{cfg.RateLimit, f}
		}
		return []gin.HandlerFunc{f}
	}
	g.GET("/me/backup-destinations", h.list)
	g.POST("/me/backup-destinations", write(h.create)...)
	g.PATCH("/me/backup-destinations/:id", write(h.update)...)
	g.DELETE("/me/backup-destinations/:id", write(h.remove)...)
}

type tbdHandler struct {
	cfg UserBackupDestinationsHandlerConfig
}

// Input. Pointers tell "absent" (keep, on PATCH) from "empty". Fields the
// API does not know — sftp_host_key, host_key_fingerprint, at either level —
// are never read, so no input can set a stored host key.
type tbdInput struct {
	Name         *string    `json:"name"`
	Kind         *string    `json:"kind"`
	SFTP         *tbdSFTPIn `json:"sftp"`
	S3           *tbdS3In   `json:"s3"`
	Secret       *string    `json:"secret"`
	RepoPassword *string    `json:"repo_password"`
}

type tbdSFTPIn struct {
	Host    *string `json:"host"`
	Port    *int    `json:"port"`
	User    *string `json:"user"`
	Path    *string `json:"path"`
	KeyName *string `json:"key_name"`
}

type tbdS3In struct {
	Endpoint    *string `json:"endpoint"`
	Bucket      *string `json:"bucket"`
	Prefix      *string `json:"prefix"`
	Region      *string `json:"region"`
	AccessKeyID *string `json:"access_key_id"`
}

// Output. Never carries a secret, a repository password or a host key.
type tbdView struct {
	ID              string       `json:"id"`
	Name            string       `json:"name"`
	Kind            string       `json:"kind"`
	SFTP            *tbdSFTPView `json:"sftp,omitempty"`
	S3              *tbdS3View   `json:"s3,omitempty"`
	HasSecret       bool         `json:"has_secret"`
	HasRepoPassword bool         `json:"has_repo_password"`
	CreatedAt       time.Time    `json:"created_at"`
	UpdatedAt       time.Time    `json:"updated_at"`
}

type tbdSFTPView struct {
	Host               string `json:"host"`
	Port               int    `json:"port"`
	User               string `json:"user"`
	Path               string `json:"path"`
	KeyName            string `json:"key_name"`
	HostKeyFingerprint string `json:"host_key_fingerprint,omitempty"`
}

type tbdS3View struct {
	Endpoint    string `json:"endpoint"`
	Bucket      string `json:"bucket"`
	Prefix      string `json:"prefix"`
	Region      string `json:"region"`
	AccessKeyID string `json:"access_key_id"`
}

func tbdViewOf(r *models.UserBackupDestination) tbdView {
	v := tbdView{
		ID: r.ID, Name: r.Name, Kind: r.Kind,
		HasSecret: len(r.SecretEnc) > 0, HasRepoPassword: len(r.RepoPasswordEnc) > 0,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
	switch r.Kind {
	case models.TenantBackupKindSFTP:
		v.SFTP = &tbdSFTPView{Host: r.SFTPHost, Port: r.SFTPPort, User: r.SFTPUser, Path: r.SFTPPath,
			KeyName: r.SFTPKeyName, HostKeyFingerprint: tbdFingerprint(r.SFTPHostKey)}
	case models.TenantBackupKindS3:
		v.S3 = &tbdS3View{Endpoint: r.S3Endpoint, Bucket: r.S3Bucket, Prefix: r.S3Prefix,
			Region: r.S3Region, AccessKeyID: r.S3AccessKeyID}
	}
	return v
}

// tbdFingerprint is the SHA256 fingerprint of the stored host key line
// ("<type> <base64 key>"), in ssh's own format; "" when no key is pinned.
func tbdFingerprint(hostKey *string) string {
	if hostKey == nil || *hostKey == "" {
		return ""
	}
	blob := []byte(*hostKey)
	if f := strings.Fields(*hostKey); len(f) >= 2 {
		if b, err := base64.StdEncoding.DecodeString(f[1]); err == nil {
			blob = b
		}
	}
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// plan loads the caller's package. A user with no package, or one whose
// package is gone, has no kinds (#282: privileged features DENY).
func (h *tbdHandler) plan(c *gin.Context, userID string) (*models.HostingPackage, bool) {
	ctx := c.Request.Context()
	user, err := h.cfg.Users.FindByID(ctx, userID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			tbdErr(c, http.StatusNotFound, "user_not_found")
		} else {
			tbdErr(c, http.StatusInternalServerError, "user_read_failed")
		}
		return nil, false
	}
	if user.PackageID == nil {
		return nil, true
	}
	pkg, err := h.cfg.Packages.FindByID(ctx, *user.PackageID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, true
		}
		tbdErr(c, http.StatusInternalServerError, "package_read_failed")
		return nil, false
	}
	return pkg, true
}

// tbdGate is the plan check for one kind: "" when allowed.
func tbdGate(pkg *models.HostingPackage, kind string) string {
	if pkg == nil || !pkg.AllowsTenantBackupKind(kind) {
		return "kind_not_allowed"
	}
	if kind == models.TenantBackupKindSFTP && !pkg.EgressSSHOut {
		return "ssh_egress_required"
	}
	return ""
}

// tbdAllowedKinds is what the package lets the caller add right now: sftp
// only counts with the package's outbound SSH.
func tbdAllowedKinds(pkg *models.HostingPackage) []string {
	out := []string{}
	if pkg == nil {
		return out
	}
	for _, k := range pkg.AllowedTenantBackupKinds() {
		if tbdGate(pkg, k) == "" {
			out = append(out, k)
		}
	}
	return out
}

func (h *tbdHandler) caller(c *gin.Context) (string, bool) {
	cl := ginctx.Claims(c)
	if cl == nil || cl.UserID == "" {
		tbdErr(c, http.StatusUnauthorized, "unauthenticated")
		return "", false
	}
	return cl.UserID, true
}

func (h *tbdHandler) list(c *gin.Context) {
	uid, ok := h.caller(c)
	if !ok {
		return
	}
	pkg, ok := h.plan(c, uid)
	if !ok {
		return
	}
	rows, err := h.cfg.Repo.List(c.Request.Context(), uid)
	if err != nil {
		tbdErr(c, http.StatusInternalServerError, "list_failed")
		return
	}
	data := make([]tbdView, 0, len(rows))
	for i := range rows {
		data = append(data, tbdViewOf(&rows[i]))
	}
	c.JSON(http.StatusOK, gin.H{
		"data": data, "total": len(data),
		"allowed_kinds": tbdAllowedKinds(pkg), "max": models.MaxTenantBackupDestinations,
	})
}

// tbdApplySFTP validates the sftp block into row. On create every field is
// required; on PATCH only the fields sent are checked and changed. A changed
// host, port or user drops the pinned host key: it belonged to the old server.
func tbdApplySFTP(row *models.UserBackupDestination, s *tbdSFTPIn, create bool) string {
	if s == nil {
		if create {
			return "invalid_host"
		}
		return ""
	}
	oldHost, oldPort, oldUser := row.SFTPHost, row.SFTPPort, row.SFTPUser
	if create || s.Host != nil {
		host, code := tbdValidHost(deref(s.Host))
		if code != "" {
			return code
		}
		row.SFTPHost = host
	}
	if create || s.Port != nil {
		port, code := tbdSFTPPortValue(s.Port)
		if code != "" {
			return code
		}
		row.SFTPPort = port
	}
	if create || s.User != nil {
		if code := tbdValidSFTPUser(deref(s.User)); code != "" {
			return code
		}
		row.SFTPUser = deref(s.User)
	}
	if create || s.Path != nil {
		if code := tbdValidSFTPPath(deref(s.Path)); code != "" {
			return code
		}
		row.SFTPPath = deref(s.Path)
	}
	if create || s.KeyName != nil {
		if code := tbdValidKeyName(deref(s.KeyName)); code != "" {
			return code
		}
		row.SFTPKeyName = deref(s.KeyName)
	}
	if !create && (row.SFTPHost != oldHost || row.SFTPPort != oldPort || row.SFTPUser != oldUser) {
		row.SFTPHostKey = nil
	}
	return ""
}

// tbdApplyS3 validates the s3 block into row, as tbdApplySFTP does.
func tbdApplyS3(row *models.UserBackupDestination, s *tbdS3In, create bool) string {
	if s == nil {
		if create {
			return "invalid_endpoint"
		}
		return ""
	}
	if create || s.Endpoint != nil {
		ep, code := tbdValidEndpoint(deref(s.Endpoint))
		if code != "" {
			return code
		}
		row.S3Endpoint = ep
	}
	if create || s.Bucket != nil {
		if code := tbdValidBucket(deref(s.Bucket)); code != "" {
			return code
		}
		row.S3Bucket = deref(s.Bucket)
	}
	if s.Prefix != nil {
		if code := tbdValidPrefix(*s.Prefix); code != "" {
			return code
		}
		row.S3Prefix = *s.Prefix
	}
	if s.Region != nil {
		if code := tbdValidRegion(*s.Region); code != "" {
			return code
		}
		row.S3Region = *s.Region
	}
	if create || s.AccessKeyID != nil {
		if code := tbdValidAccessKey(deref(s.AccessKeyID)); code != "" {
			return code
		}
		row.S3AccessKeyID = deref(s.AccessKeyID)
	}
	return ""
}

// tbdCheckSecrets validates the write-only secrets and returns the plaintexts
// to seal ("" = keep). On create an s3 secret and the repo password are
// required and an sftp row takes no secret; on PATCH empty or absent keeps.
func tbdCheckSecrets(kind string, in *tbdInput, create bool) (secret, repoPW, code string) {
	secret, repoPW = deref(in.Secret), deref(in.RepoPassword)
	switch kind {
	case models.TenantBackupKindSFTP:
		if secret != "" {
			return "", "", "invalid_secret"
		}
	case models.TenantBackupKindS3:
		if secret == "" && create {
			return "", "", "secret_required"
		}
		if secret != "" {
			if code := tbdValidS3Secret(secret); code != "" {
				return "", "", code
			}
		}
	}
	if repoPW == "" && create {
		return "", "", "repo_password_required"
	}
	if repoPW != "" {
		if code := tbdValidRepoPassword(repoPW); code != "" {
			return "", "", code
		}
	}
	return secret, repoPW, ""
}

func (h *tbdHandler) seal(c *gin.Context, plain string) ([]byte, bool) {
	if h.cfg.SSOKey == nil {
		tbdErr(c, http.StatusServiceUnavailable, "sso_key_unavailable")
		return nil, false
	}
	b, err := h.cfg.SSOKey.Seal([]byte(plain))
	if err != nil {
		tbdErr(c, http.StatusInternalServerError, "seal_failed")
		return nil, false
	}
	return b, true
}

func (h *tbdHandler) create(c *gin.Context) {
	uid, ok := h.caller(c)
	if !ok {
		return
	}
	var in tbdInput
	if err := c.ShouldBindJSON(&in); err != nil {
		tbdErr(c, http.StatusBadRequest, "invalid_request")
		return
	}
	name := strings.TrimSpace(deref(in.Name))
	if code := tbdValidName(name); code != "" {
		tbdErr(c, http.StatusUnprocessableEntity, code)
		return
	}
	kind := deref(in.Kind)
	if !models.IsValidTenantBackupKind(kind) {
		tbdErr(c, http.StatusUnprocessableEntity, "invalid_kind")
		return
	}
	pkg, ok := h.plan(c, uid)
	if !ok {
		return
	}
	if code := tbdGate(pkg, kind); code != "" {
		tbdErr(c, http.StatusUnprocessableEntity, code)
		return
	}
	row := &models.UserBackupDestination{ID: ids.NewULID(), UserID: uid, Name: name, Kind: kind}
	var code string
	if kind == models.TenantBackupKindSFTP {
		code = tbdApplySFTP(row, in.SFTP, true)
	} else {
		code = tbdApplyS3(row, in.S3, true)
	}
	if code != "" {
		tbdErr(c, http.StatusUnprocessableEntity, code)
		return
	}
	secret, repoPW, code := tbdCheckSecrets(kind, &in, true)
	if code != "" {
		tbdErr(c, http.StatusUnprocessableEntity, code)
		return
	}
	if secret != "" {
		if row.SecretEnc, ok = h.seal(c, secret); !ok {
			return
		}
	}
	if row.RepoPasswordEnc, ok = h.seal(c, repoPW); !ok {
		return
	}
	if err := h.cfg.Repo.Create(c.Request.Context(), row, models.MaxTenantBackupDestinations); err != nil {
		switch {
		case errors.Is(err, repository.ErrUserBackupDestinationLimit):
			tbdErr(c, http.StatusConflict, "limit_reached")
		case errors.Is(err, repository.ErrConflict):
			tbdErr(c, http.StatusConflict, "name_taken")
		default:
			tbdErr(c, http.StatusInternalServerError, "create_failed")
		}
		return
	}
	h.record(c, "create", row)
	c.JSON(http.StatusCreated, tbdViewOf(row))
}

func (h *tbdHandler) update(c *gin.Context) {
	uid, ok := h.caller(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	cur, err := h.cfg.Repo.Get(ctx, uid, c.Param("id"))
	if err != nil {
		h.notFoundOr500(c, err)
		return
	}
	var in tbdInput
	if err := c.ShouldBindJSON(&in); err != nil {
		tbdErr(c, http.StatusBadRequest, "invalid_request")
		return
	}
	if in.Kind != nil && *in.Kind != cur.Kind {
		tbdErr(c, http.StatusUnprocessableEntity, "invalid_kind")
		return
	}
	pkg, ok := h.plan(c, uid)
	if !ok {
		return
	}
	if code := tbdGate(pkg, cur.Kind); code != "" {
		tbdErr(c, http.StatusUnprocessableEntity, code)
		return
	}
	upd := *cur
	if in.Name != nil {
		upd.Name = strings.TrimSpace(*in.Name)
		if code := tbdValidName(upd.Name); code != "" {
			tbdErr(c, http.StatusUnprocessableEntity, code)
			return
		}
	}
	var code string
	if cur.Kind == models.TenantBackupKindSFTP {
		code = tbdApplySFTP(&upd, in.SFTP, false)
	} else {
		code = tbdApplyS3(&upd, in.S3, false)
	}
	if code != "" {
		tbdErr(c, http.StatusUnprocessableEntity, code)
		return
	}
	secret, repoPW, code := tbdCheckSecrets(cur.Kind, &in, false)
	if code != "" {
		tbdErr(c, http.StatusUnprocessableEntity, code)
		return
	}
	if secret != "" {
		if upd.SecretEnc, ok = h.seal(c, secret); !ok {
			return
		}
	}
	if repoPW != "" {
		if upd.RepoPasswordEnc, ok = h.seal(c, repoPW); !ok {
			return
		}
	}
	upd.UpdatedAt = time.Now().UTC()
	if err := h.cfg.Repo.Update(ctx, &upd); err != nil {
		switch {
		case errors.Is(err, repository.ErrNotFound):
			tbdErr(c, http.StatusNotFound, "not_found")
		case errors.Is(err, repository.ErrConflict):
			tbdErr(c, http.StatusConflict, "name_taken")
		default:
			tbdErr(c, http.StatusInternalServerError, "update_failed")
		}
		return
	}
	h.record(c, "update", &upd)
	c.JSON(http.StatusOK, tbdViewOf(&upd))
}

func (h *tbdHandler) remove(c *gin.Context) {
	uid, ok := h.caller(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	cur, err := h.cfg.Repo.Get(ctx, uid, c.Param("id"))
	if err != nil {
		h.notFoundOr500(c, err)
		return
	}
	if err := h.cfg.Repo.Delete(ctx, uid, cur.ID); err != nil {
		h.notFoundOr500(c, err)
		return
	}
	h.record(c, "delete", cur)
	c.Status(http.StatusNoContent)
}

func (h *tbdHandler) notFoundOr500(c *gin.Context, err error) {
	if errors.Is(err, repository.ErrNotFound) {
		tbdErr(c, http.StatusNotFound, "not_found")
		return
	}
	tbdErr(c, http.StatusInternalServerError, "destination_failed")
}

// record writes the audit row: id, name and kind, never a secret. Under
// act-as the real admin is the actor and the account the subject.
func (h *tbdHandler) record(c *gin.Context, action string, row *models.UserBackupDestination) {
	if h.cfg.Audit != nil {
		if cl := ginctx.Claims(c); cl != nil {
			actor, kind := cl.UserID, models.AuditActorUser
			switch {
			case cl.ImpersonatedBy != "":
				actor, kind = cl.ImpersonatedBy, models.AuditActorReseller
				if cl.ImpersonatorIsAdmin {
					kind = models.AuditActorAdmin
				}
			}
			h.cfg.Audit.Record(audit.TenantBackupDestination(actor, kind, cl.UserID,
				"tenant_backup_destination."+action, row.ID, row.Name, row.Kind, c.ClientIP(), ginctx.RequestID(c)))
		}
	}
	if h.cfg.Log != nil {
		h.cfg.Log.Info("tenant backup destination "+action, "user_id", row.UserID, "destination_id", row.ID, "kind", row.Kind)
	}
}
