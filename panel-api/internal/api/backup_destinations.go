// M30.1 Step 7 — admin REST for backup_destinations (ADR-0078).
// Credentials are stored in env files at /etc/jabali-panel/restic-remotes/<id>.env
// (root:root 0600). Create/PATCH accept a `credentials_env` map in the
// request body which the handler writes to disk and pins to
// `credentials_ref`. GET responses NEVER return the env contents — only
// the file pointer + redacted preview ("AWS_ACCESS_KEY_ID=AKI...***").
package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	internalbackup "git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/backupwrapperhelpers"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

// CredentialsDir is the on-disk location for restic-remote env files.
// install.sh provisions /etc/jabali-panel/restic-remotes/ at root:root
// 0700; per-file mode is 0600.
const CredentialsDir = "/etc/jabali-panel/restic-remotes"

type BackupDestinationsConfig struct {
	Repo   repository.BackupDestinationRepository
	Agent  agent.AgentInterface
	SSOKey *ssokey.Key // M30.2: encrypts per-destination restic passwords
	// Jobs lets a delete refuse a destination that still holds backups waiting
	// for the background delete (GH #2998). Optional.
	Jobs repository.BackupJobRepository
}

func RegisterBackupDestinationRoutes(rg *gin.RouterGroup, cfg BackupDestinationsConfig) {
	if cfg.Repo == nil {
		return
	}
	h := &backupDestinationHandler{repo: cfg.Repo, agent: cfg.Agent, ssoKey: cfg.SSOKey, jobs: cfg.Jobs, log: slog.Default()}
	admin := rg.Group("/admin", middleware.RequireAdmin())
	admin.GET("/backup-destinations", h.list)
	admin.GET("/backup-destinations/:id", h.get)
	admin.POST("/backup-destinations", h.create)
	admin.PATCH("/backup-destinations/:id", h.update)
	admin.DELETE("/backup-destinations/:id", h.delete)
	admin.POST("/backup-destinations/:id/test", h.test)
	// M30.2: per-destination restic password rotation. Returns the
	// freshly-minted password ONCE so the operator can store it
	// off-band (the encrypted blob in DB is the only durable copy).
	admin.POST("/backup-destinations/:id/rotate-password", h.rotatePassword)
}

type backupDestinationHandler struct {
	repo   repository.BackupDestinationRepository
	agent  agent.AgentInterface
	ssoKey *ssokey.Key
	jobs   repository.BackupJobRepository
	log    *slog.Logger
}

// writeCreds dispatches the env-file write to the agent (root). panel-api
// runs as the jabali user with ProtectSystem=strict and cannot touch
// /etc/jabali-panel/. Returns the on-disk path the agent wrote.
func (h *backupDestinationHandler) writeCreds(ctx context.Context, destID string, env map[string]string) (string, error) {
	if h.agent == nil {
		return "", errors.New("agent unavailable")
	}
	raw, err := h.agent.Call(ctx, "backup.dest.creds_write", map[string]any{
		"dest_id": destID, "env": env,
	})
	if err != nil {
		return "", err
	}
	var resp struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("parse creds_write reply: %w", err)
	}
	return resp.Path, nil
}

// deleteCreds dispatches the file removal to the agent. The removal is
// non-fatal to the caller (the row is being deleted or has already been
// persisted regardless), but a failure is no longer swallowed: it leaves a
// root:root 0600 credentials file (SSHPASS / cloud keys) on disk with no row
// referencing it, so we log it at error level for an operator to reap. This
// brings the REST path to the no-swallow posture the CLI cores already have.
func (h *backupDestinationHandler) deleteCreds(ctx context.Context, destID string) {
	if h.agent == nil {
		return
	}
	if _, err := h.agent.Call(ctx, "backup.dest.creds_delete", map[string]any{
		"dest_id": destID,
	}); err != nil {
		lg := h.log
		if lg == nil {
			lg = slog.Default()
		}
		lg.ErrorContext(ctx, "backup dest creds_delete failed — a root:root 0600 credentials file may be left behind on disk",
			"dest_id", destID, "err", err)
	}
}

type backupDestinationDTO struct {
	ID                  string                                `json:"id"`
	Name                string                                `json:"name"`
	Kind                string                                `json:"kind"`
	URL                 string                                `json:"url"`
	HasCredentials      bool                                  `json:"has_credentials"`
	CredentialsRef      *string                               `json:"credentials_ref,omitempty"`
	CredentialsKeysMask []string                              `json:"credentials_keys_mask,omitempty"`
	ExtraOptions        *models.BackupDestinationExtraOptions `json:"extra_options,omitempty"`
	Enabled             bool                                  `json:"enabled"`
	CreatedAt           string                                `json:"created_at"`
	UpdatedAt           string                                `json:"updated_at"`
}

func toDestDTO(d *models.BackupDestination) backupDestinationDTO {
	dto := backupDestinationDTO{
		ID:        d.ID,
		Name:      d.Name,
		Kind:      d.Kind,
		URL:       d.URL,
		Enabled:   d.Enabled,
		CreatedAt: d.CreatedAt.Format("2006-01-02T15:04:05Z"),
		UpdatedAt: d.UpdatedAt.Format("2006-01-02T15:04:05Z"),
	}
	if d.CredentialsRef != nil && *d.CredentialsRef != "" {
		dto.HasCredentials = true
		dto.CredentialsRef = d.CredentialsRef
		// Read just the keys (no values) for the UI to display
		// "stored credentials: AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY".
		if env, err := internalbackup.LoadEnvFile(*d.CredentialsRef); err == nil {
			for _, line := range env {
				if i := strings.Index(line, "="); i > 0 {
					dto.CredentialsKeysMask = append(dto.CredentialsKeysMask, line[:i])
				}
			}
		}
	}
	if len(d.ExtraOptions) > 0 {
		opts := d.ExtraOptionsTyped()
		dto.ExtraOptions = &opts
	}
	return dto
}

func (h *backupDestinationHandler) list(c *gin.Context) {
	rows, err := h.repo.List(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "db_list"})
		return
	}
	out := make([]backupDestinationDTO, 0, len(rows))
	for i := range rows {
		out = append(out, toDestDTO(&rows[i]))
	}
	c.JSON(http.StatusOK, gin.H{"data": out, "total": len(out)})
}

func (h *backupDestinationHandler) get(c *gin.Context) {
	d, err := h.repo.Get(c.Request.Context(), c.Param("id"))
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"status": "error", "error": "not_found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "db_get"})
		return
	}
	c.JSON(http.StatusOK, toDestDTO(d))
}

type createDestinationRequest struct {
	Name           string            `json:"name"            binding:"required"`
	Kind           string            `json:"kind"            binding:"required"`
	URL            string            `json:"url"`
	Enabled        *bool             `json:"enabled"`
	CredentialsEnv map[string]string `json:"credentials_env"`
	// SFTP-only structured fields. When Kind == "sftp" the handler
	// composes URL + extra_options from these and ignores any URL the
	// client sent (UI doesn't expose the URL field for sftp).
	SFTP         *sftpRequestOptions `json:"sftp,omitempty"`
	SFTPPassword string              `json:"sftp_password,omitempty"` // plain — written to creds env as SSHPASS
}

type sftpRequestOptions struct {
	Host    string `json:"host"`
	User    string `json:"user"`
	Port    int    `json:"port,omitempty"`
	Path    string `json:"path"`
	Auth    string `json:"auth"`               // "key" | "password"
	KeyPath string `json:"key_path,omitempty"` // absolute path to private key
}

func (h *backupDestinationHandler) create(c *gin.Context) {
	var req createDestinationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "error": "invalid_body", "detail": err.Error()})
		return
	}
	if !validKind(req.Kind) {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "error": "invalid_kind"})
		return
	}

	id := ids.NewULID()

	// SFTP path: derive URL + extra_options + (optional) password env
	// from the structured req.SFTP block. Falls back to req.URL for
	// non-SFTP backends.
	var (
		composedURL  string
		extraOptions json.RawMessage
		credsEnv     = req.CredentialsEnv
	)
	if req.Kind == models.BackupDestinationKindSFTP {
		if req.SFTP == nil {
			c.JSON(http.StatusBadRequest, gin.H{"status": "error", "error": "sftp_block_required"})
			return
		}
		if err := validateSFTPInputs(req.SFTP); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"status": "error", "error": "invalid_sftp", "detail": err.Error()})
			return
		}
		composedURL = internalbackup.ComposeSFTPURL(internalbackup.SFTPInputs{
			Host: req.SFTP.Host, User: req.SFTP.User, Path: req.SFTP.Path,
		})
		raw, _ := json.Marshal(models.BackupDestinationExtraOptions{
			SFTP: &models.SFTPOptions{
				Host: req.SFTP.Host, User: req.SFTP.User, Port: req.SFTP.Port,
				Path: req.SFTP.Path, Auth: req.SFTP.Auth, KeyPath: req.SFTP.KeyPath,
			},
		})
		extraOptions = raw
		if req.SFTP.Auth == models.SFTPAuthPassword {
			if req.SFTPPassword == "" {
				c.JSON(http.StatusBadRequest, gin.H{"status": "error", "error": "sftp_password_required"})
				return
			}
			if credsEnv == nil {
				credsEnv = map[string]string{}
			}
			credsEnv["SSHPASS"] = req.SFTPPassword
		}
	} else {
		if err := internalbackup.ValidateURLForKind(req.Kind, req.URL); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"status": "error", "error": "invalid_url", "detail": err.Error()})
			return
		}
		composedURL = req.URL
	}

	d := &models.BackupDestination{
		ID:           id,
		Name:         strings.TrimSpace(req.Name),
		Kind:         req.Kind,
		URL:          composedURL,
		ExtraOptions: extraOptions,
		Enabled:      true,
	}
	if req.Enabled != nil {
		d.Enabled = *req.Enabled
	}
	if len(credsEnv) > 0 {
		path, err := h.writeCreds(c.Request.Context(), id, credsEnv)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "creds_write_failed", "detail": err.Error()})
			return
		}
		d.CredentialsRef = &path
	}
	if err := h.repo.Create(c.Request.Context(), d); err != nil {
		// Roll back creds file on DB failure.
		if d.CredentialsRef != nil {
			h.deleteCreds(c.Request.Context(), id)
		}
		if errors.Is(err, repository.ErrConflict) {
			c.JSON(http.StatusConflict, gin.H{"status": "error", "error": "name_in_use"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "db_create"})
		return
	}
	c.JSON(http.StatusCreated, toDestDTO(d))
}

// validateSFTPInputs enforces non-empty host+user, non-empty path, and
// auth ∈ {key, password}. Key path absolute when auth=key.
func validateSFTPInputs(s *sftpRequestOptions) error {
	if s.Host == "" || s.User == "" {
		return errors.New("host and user are required")
	}
	// Host and user end up inside the restic `-o sftp.command=...` string,
	// which restic tokenizes on whitespace and executes. Reject whitespace and
	// shell metacharacters at the boundary via the shared rule (JAB-310), the
	// single owner both the REST and CLI validators call.
	if err := models.ValidateSFTPHostUser(s.Host, s.User); err != nil {
		return err
	}
	if s.Path == "" {
		return errors.New("path is required")
	}
	switch s.Auth {
	case models.SFTPAuthKey:
		if s.KeyPath != "" && !strings.HasPrefix(s.KeyPath, "/") {
			return errors.New("key_path must be an absolute path")
		}
	case models.SFTPAuthPassword:
		// password value lives in req.SFTPPassword
	case "":
		// blank = key auth using default ssh config
	default:
		return errors.New("auth must be 'key' or 'password'")
	}
	return nil
}

type updateDestinationRequest struct {
	Name           *string             `json:"name"`
	Kind           *string             `json:"kind"`
	URL            *string             `json:"url"`
	Enabled        *bool               `json:"enabled"`
	CredentialsEnv map[string]string   `json:"credentials_env"` // empty map = no change; nil = clear
	ClearCreds     bool                `json:"clear_credentials"`
	SFTP           *sftpRequestOptions `json:"sftp,omitempty"`
	SFTPPassword   string              `json:"sftp_password,omitempty"`
}

func (h *backupDestinationHandler) update(c *gin.Context) {
	id := c.Param("id")
	d, err := h.repo.Get(c.Request.Context(), id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"status": "error", "error": "not_found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "db_get"})
		return
	}
	// origHadCredsFile records whether the DB row already had a credential file
	// BEFORE this call. It gates the persist-failure compensation below and MUST
	// be captured here, before the --clear-creds and creds-write blocks mutate
	// d.CredentialsRef.
	origHadCredsFile := d.CredentialsRef != nil
	var req updateDestinationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "error": "invalid_body", "detail": err.Error()})
		return
	}
	if req.Name != nil {
		d.Name = strings.TrimSpace(*req.Name)
	}
	if req.Kind != nil {
		if !validKind(*req.Kind) {
			c.JSON(http.StatusBadRequest, gin.H{"status": "error", "error": "invalid_kind"})
			return
		}
		d.Kind = *req.Kind
	}
	if req.URL != nil && d.Kind != models.BackupDestinationKindSFTP {
		if err := internalbackup.ValidateURLForKind(d.Kind, *req.URL); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"status": "error", "error": "invalid_url", "detail": err.Error()})
			return
		}
		d.URL = *req.URL
	}
	if req.SFTP != nil {
		if d.Kind != models.BackupDestinationKindSFTP {
			c.JSON(http.StatusBadRequest, gin.H{"status": "error", "error": "sftp_block_only_for_sftp_kind"})
			return
		}
		if err := validateSFTPInputs(req.SFTP); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"status": "error", "error": "invalid_sftp", "detail": err.Error()})
			return
		}
		d.URL = internalbackup.ComposeSFTPURL(internalbackup.SFTPInputs{
			Host: req.SFTP.Host, User: req.SFTP.User, Path: req.SFTP.Path,
		})
		raw, _ := json.Marshal(models.BackupDestinationExtraOptions{
			SFTP: &models.SFTPOptions{
				Host: req.SFTP.Host, User: req.SFTP.User, Port: req.SFTP.Port,
				Path: req.SFTP.Path, Auth: req.SFTP.Auth, KeyPath: req.SFTP.KeyPath,
			},
		})
		d.ExtraOptions = raw
	}
	if req.Enabled != nil {
		d.Enabled = *req.Enabled
	}
	// Clear stored credentials. Drop the reference here, but DEFER the on-disk
	// file removal to after the row persists (the reap below): deleting it now,
	// before persist, would leave a surviving row (failed persist) pointing at an
	// already-deleted file — a dangling reference, the reverse of the orphan leak
	// (JAB-310). Credential writes come AFTER this block, so under
	// !origHadCredsFile a cleared reference cannot occur, and the fail-branch gate
	// below needs no widening (the CLI adapter writes --sftp-password before its
	// clear, so its gate does).
	clearedCredsFile := false
	if req.ClearCreds {
		if d.CredentialsRef != nil {
			clearedCredsFile = true
		}
		d.CredentialsRef = nil
	}
	credsEnv := req.CredentialsEnv
	// SFTP password (SSHPASS) is an independent credential write, gated on the
	// destination's EFFECTIVE kind/auth — the block being set this request if the
	// caller sent one (d.ExtraOptions was rewritten above), else the stored block.
	// A password-only rotation (sftp_password with no sftp block) therefore lands
	// on an already-password-auth destination, mirroring the CLI's --sftp-password
	// affordance (JAB-310 AC5), instead of being silently dropped with a 200. The
	// shared gate fails loud on a key-auth or non-sftp destination — including the
	// req.SFTP=key-auth-block + sftp_password case, which used to be silently
	// ignored. An empty sftp_password means "absent" (omitempty), so it is skipped,
	// leaving any stored SSHPASS untouched (an unchanged-password edit).
	if req.SFTPPassword != "" {
		effAuth := ""
		if s := d.ExtraOptionsTyped().SFTP; s != nil {
			effAuth = s.Auth
		}
		if err := models.SFTPPasswordWriteAllowed(d.Kind, effAuth); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"status": "error", "error": "sftp_password_not_applicable", "detail": err.Error()})
			return
		}
		if credsEnv == nil {
			credsEnv = map[string]string{}
		}
		credsEnv["SSHPASS"] = req.SFTPPassword
	}
	if len(credsEnv) > 0 {
		path, err := h.writeCreds(c.Request.Context(), d.ID, credsEnv)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "creds_write_failed", "detail": err.Error()})
			return
		}
		d.CredentialsRef = &path
	}
	if err := h.repo.Update(c.Request.Context(), d); err != nil {
		// Compensate a just-written credential file. If this update wrote a
		// brand-new file (the row had none before) and the persist then failed,
		// the file would otherwise be orphaned behind a row whose credentials_ref
		// stayed NULL — the same root:root 0600 secrets leak the create handler
		// compensates above and the CLI update path fixed under JAB-310. A PRE-EXISTING
		// file is deliberately left in place: the surviving row still references
		// it (the path is deterministic per id), so deleting it would break the
		// live destination. deleteCreds is non-fatal here (we already return
		// db_update) but logs at error level if the cleanup itself fails.
		if !origHadCredsFile && d.CredentialsRef != nil {
			h.deleteCreds(c.Request.Context(), d.ID)
		}
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "db_update"})
		return
	}
	// --clear-creds reap. The persist succeeded and the committed row no longer
	// references a file (d.CredentialsRef nil), so remove the on-disk file now —
	// AFTER the row that dropped the reference committed. Doing it here rather than
	// in the clear block above keeps a failed persist from stranding the surviving
	// row against a deleted file. The reap is skipped when a creds_write later in
	// the same request re-created the file and re-set the reference (--clear-creds
	// with new credentials): the committed row points at it, so it must stay.
	// deleteCreds is best-effort and stays silent on failure by existing design.
	if clearedCredsFile && d.CredentialsRef == nil {
		h.deleteCreds(c.Request.Context(), d.ID)
	}
	c.JSON(http.StatusOK, toDestDTO(d))
}

func (h *backupDestinationHandler) delete(c *gin.Context) {
	id := c.Param("id")
	d, err := h.repo.Get(c.Request.Context(), id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"status": "error", "error": "not_found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "db_get"})
		return
	}
	// GH #2998: backups on this destination still wait for the background
	// delete, and the worker needs the destination's repo and credentials.
	if h.jobs != nil {
		n, cerr := h.jobs.CountPendingDelete(c.Request.Context(), id)
		if cerr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "db_get"})
			return
		}
		if n > 0 {
			c.JSON(http.StatusConflict, gin.H{"status": "error", "error": errBackupDeleting,
				"detail": "backups on this destination are still being deleted; try again when they are gone"})
			return
		}
	}
	if err := h.repo.Delete(c.Request.Context(), id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "db_delete"})
		return
	}
	if d.CredentialsRef != nil {
		h.deleteCreds(c.Request.Context(), d.ID)
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

// test runs `restic snapshots --json` against the destination using
// the stored creds. Used by the admin "Test" button on the destination
// drawer. Returns the snapshot count on success; on failure returns
// the restic error verbatim so the operator can fix bad creds.
// backupDestTestBudget bounds a destination test. A first test of an empty
// destination runs restic init, which over SFTP creates the repository's
// folders one round trip at a time, so it can take tens of seconds on a slow
// link. The response's write deadline is extended past it by
// backupDestTestWriteSlack. Both stay under Cloudflare's 100 s. A var so tests
// can shorten it.
var backupDestTestBudget = 60 * time.Second

const backupDestTestWriteSlack = 15 * time.Second

func (h *backupDestinationHandler) test(c *gin.Context) {
	id := c.Param("id")
	d, err := h.repo.Get(c.Request.Context(), id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"status": "error", "error": "not_found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "db_get"})
		return
	}
	if d.Kind == models.BackupDestinationKindLocal {
		c.JSON(http.StatusOK, gin.H{"status": "ok", "detail": "local destination — no remote test"})
		return
	}
	if h.agent == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "error": "agent_unavailable"})
		return
	}
	relDest, ok := beginRestic(c, &d.ID)
	if !ok {
		return
	}
	defer relDest()
	var credsRef string
	if d.CredentialsRef != nil {
		credsRef = *d.CredentialsRef
	}
	// GH #2077: the answer must outlive the server's WriteTimeout (30 s),
	// or a long test loses it and the browser gets a closed connection
	// (Cloudflare's "invalid or incomplete response"). A test that fails or
	// runs out of time answers 422, not 502 or 504: Cloudflare replaces an
	// origin's 502 or 504 with its own error page, which hid the reason.
	extendWriteDeadline(c, backupDestTestBudget+backupDestTestWriteSlack)
	ctx, cancel := context.WithTimeout(c.Request.Context(), backupDestTestBudget)
	defer cancel()
	payload := map[string]any{
		"url":             d.URL,
		"credentials_ref": credsRef,
		"sftp":            backupwrapperhelpers.SFTPWireParams(d),
	}
	if d.Kind == models.BackupDestinationKindSFTP {
		if s := d.ExtraOptionsTyped().SFTP; s != nil {
			payload["sftp"] = map[string]any{
				"host":     s.Host,
				"user":     s.User,
				"port":     s.Port,
				"path":     s.Path,
				"auth":     s.Auth,
				"key_path": s.KeyPath,
			}
		}
	}
	raw, err := h.agent.Call(ctx, "backup.dest.test", payload)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			logAgentError(c, "backup_dest_test_timeout", err)
			c.JSON(http.StatusUnprocessableEntity, gin.H{
				"status": "error",
				"error":  "test_timeout",
				"detail": fmt.Sprintf("The destination didn't answer within %d seconds. Check the host and the port, and that this server can reach it: a firewall that drops the connection looks like this.", int(backupDestTestBudget/time.Second)),
			})
			return
		}
		respondAgentErrStatus(c, "agent_call", err)
		return
	}
	var resp struct {
		Status        string `json:"status"`
		StdoutPreview string `json:"stdout_preview,omitempty"`
		Stderr        string `json:"stderr,omitempty"`
		Detail        string `json:"detail,omitempty"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "agent_reply_parse"})
		return
	}
	if resp.Status != "ok" {
		slog.WarnContext(c.Request.Context(), "backup destination test failed",
			"destination_id", d.ID, "kind", d.Kind, "detail", resp.Detail)
		c.JSON(http.StatusUnprocessableEntity, gin.H{
			"status": "error",
			"error":  "restic_test_failed",
			"detail": resp.Detail,
			"stderr": resp.Stderr,
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"status":         "ok",
		"stdout_preview": resp.StdoutPreview,
	})
}

func validKind(kind string) bool {
	for _, k := range models.AllBackupDestinationKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// rotatePassword runs an atomic restic-key rotation against the
// destination's repository: derive the OLD password from the row
// (sealed) or the legacy shared file (one-time bootstrap), mint a
// fresh 32-byte secret, dispatch the agent's
// backup.repo.password.rotate command, persist the AES-GCM-sealed
// new value on success, and return it once (reveal-and-forget).
func (h *backupDestinationHandler) rotatePassword(c *gin.Context) {
	ctx := c.Request.Context()
	if h.ssoKey == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "error": "sso_key_unavailable"})
		return
	}
	if h.agent == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "error": "agent_unavailable"})
		return
	}
	id := c.Param("id")
	dest, err := h.repo.Get(ctx, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"status": "error", "error": "not_found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "internal"})
		return
	}

	relDest, ok := beginRestic(c, &dest.ID)
	if !ok {
		return
	}
	defer relDest()

	// Resolve the old password. Sealed column wins; otherwise the
	// agent surfaces the legacy /etc/jabali-panel/restic-repo.password
	// file (M30.1 bootstrap).
	oldPassword, err := h.resolveOldPassword(ctx, dest)
	if err != nil {
		c.JSON(http.StatusInternalServerError,
			gin.H{"status": "error", "error": "old_password_unavailable", "detail": err.Error()})
		return
	}

	// 32 random bytes → 64 hex chars. Restic accepts arbitrary bytes
	// in the password file, but hex keeps copy/paste safe.
	rawBuf := make([]byte, 32)
	if _, err := rand.Read(rawBuf); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "rand"})
		return
	}
	newPassword := hex.EncodeToString(rawBuf)

	credsRef := ""
	if dest.CredentialsRef != nil {
		credsRef = *dest.CredentialsRef
	}
	rotateParams := map[string]any{
		"repo_url":        dest.URL,
		"credentials_ref": credsRef,
		"old_password":    oldPassword,
		"new_password":    newPassword,
	}
	if _, err := h.agent.Call(ctx, "backup.repo.password.rotate", rotateParams); err != nil {
		c.JSON(http.StatusInternalServerError,
			gin.H{"status": "error", "error": "agent_rotate_failed", "detail": err.Error()})
		return
	}

	sealed, err := h.ssoKey.Seal([]byte(newPassword))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "seal"})
		return
	}
	now := time.Now().UTC()
	if err := h.repo.SetPassword(ctx, dest.ID, sealed, now); err != nil {
		c.JSON(http.StatusInternalServerError,
			gin.H{"status": "error", "error": "persist", "detail": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"status":              "ok",
		"password":            newPassword,
		"password_rotated_at": now,
	})
}

// resolveOldPassword reads the destination's sealed password if set,
// otherwise asks the agent to surface the legacy shared file.
func (h *backupDestinationHandler) resolveOldPassword(ctx context.Context, dest *models.BackupDestination) (string, error) {
	if len(dest.PasswordEnc) > 0 {
		plaintext, err := h.ssoKey.Open(dest.PasswordEnc)
		if err != nil {
			return "", fmt.Errorf("decrypt sealed password: %w", err)
		}
		return string(plaintext), nil
	}
	raw, err := h.agent.Call(ctx, "backup.repo.password.read", map[string]any{})
	if err != nil {
		return "", fmt.Errorf("agent read legacy password: %w", err)
	}
	var resp struct {
		Password string `json:"password"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("parse agent response: %w", err)
	}
	if resp.Password == "" {
		return "", errors.New("legacy password file is empty")
	}
	return resp.Password, nil
}
