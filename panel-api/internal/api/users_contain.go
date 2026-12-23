package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/audit"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// users_contain.go — admin contain / release of an account. The work lives in
// containops.Contain/Release; the `jabali malware contain|release` CLI shares
// it through containwire.Build. A malformed body is a 400; a rule violation
// (reason, effects, ids) is a 422.

const (
	// ContainReasonMaxRunes bounds the operator's reason (the column is varchar(500)).
	ContainReasonMaxRunes = 500
	containTimeout        = 5 * time.Minute
	containApplyPending   = "apply_pending: the egress, DNS and mail holds are being applied; the result is recorded in the audit log"
)

var containULIDRe = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)

// ValidateContainReason trims and checks an operator reason.
func ValidateContainReason(reason string) (string, error) {
	r := strings.TrimSpace(reason)
	if r == "" {
		return "", errors.New("reason is required")
	}
	if utf8.RuneCountInString(r) > ContainReasonMaxRunes {
		return "", fmt.Errorf("reason must be at most %d characters", ContainReasonMaxRunes)
	}
	return r, nil
}

// ValidateContainULID checks an optional id; a nil pointer is fine.
func ValidateContainULID(name string, id *string) error {
	if id != nil && !containULIDRe.MatchString(*id) {
		return fmt.Errorf("%s must be a 26-character ULID", name)
	}
	return nil
}

type containEffectsBody struct {
	Egress      bool `json:"egress"`
	Cron        bool `json:"cron"`
	Mail        bool `json:"mail"`
	SiteOffline bool `json:"site_offline"`
	Docker      bool `json:"docker"`
}

func (e containEffectsBody) effects() containops.Effects {
	return containops.Effects{Egress: e.Egress, Cron: e.Cron, Mail: e.Mail, SiteOffline: e.SiteOffline, Docker: e.Docker}
}

func (e containEffectsBody) names() []string {
	var out []string
	for _, p := range []struct {
		on   bool
		name string
	}{{e.Egress, "egress"}, {e.Cron, "cron"}, {e.Mail, "mail"}, {e.SiteOffline, "site_offline"}, {e.Docker, "docker"}} {
		if p.on {
			out = append(out, p.name)
		}
	}
	return out
}

type containRequest struct {
	Reason              string              `json:"reason"`
	Effects             *containEffectsBody `json:"effects"`
	MalwareEventID      *string             `json:"malware_event_id"`
	MalwareQuarantineID *string             `json:"malware_quarantine_id"`
}

type releaseRequest struct {
	Effects *containEffectsBody `json:"effects"`
}

// decodeStrict rejects unknown fields and trailing data.
func decodeStrict(c *gin.Context, dst any) error {
	dec := json.NewDecoder(c.Request.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	// More() is false for a trailing "]" or "}", so ask for the next token: the
	// body must end here.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the JSON body")
	}
	return nil
}

// containBadRequest answers 400: the body is not readable JSON of the right shape.
func containBadRequest(c *gin.Context, detail string) {
	c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "detail": detail})
}

// containInvalid answers 422: the body parsed but breaks a rule.
func containInvalid(c *gin.Context, detail string) {
	c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid_request", "detail": detail})
}

func nonNil(w []string) []string {
	if w == nil {
		return []string{}
	}
	return w
}

// containDeps returns the wired Deps, or false (and a 503) when the route is
// mounted without them.
func (h *userHandler) containDeps(c *gin.Context) (containops.Deps, bool) {
	d := h.cfg.Containment
	if d.Containments == nil || d.Users == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "containment_unavailable", "detail": "account containment is not wired on this server"})
		return d, false
	}
	return d, true
}

// containTarget loads the user: 404 when there is none, 500 when the lookup failed.
func (h *userHandler) containTarget(c *gin.Context, ctx context.Context) (*models.User, bool) {
	id := c.Param("id")
	user, err := h.cfg.Repo.FindByID(ctx, id)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		h.logContainError("contain: user lookup failed", id, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return nil, false
	}
	if err != nil || user == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
		return nil, false
	}
	return user, true
}

// logContainError logs one error line with the user id and the error.
func (h *userHandler) logContainError(msg, userID string, err error) {
	log := h.cfg.Log
	if log == nil {
		log = slog.Default()
	}
	log.Error(msg, "user_id", userID, "error", err)
}

// containFailure maps a containops error. Anything but a refusal is a 500 with
// no error text; the error goes to the log.
func (h *userHandler) containFailure(c *gin.Context, userID string, err error) {
	for _, refused := range []error{containops.ErrAdminUser, containops.ErrReservedAccount, containops.ErrNoUsername, containops.ErrNoLinuxUID} {
		if errors.Is(err, refused) {
			c.JSON(http.StatusConflict, gin.H{"error": "not_containable", "detail": err.Error()})
			return
		}
	}
	for _, bad := range []error{containops.ErrNoReason, containops.ErrReasonTooLong, containops.ErrNoEffectSet, containops.ErrEffectNotSupported, containops.ErrBadSource} {
		if errors.Is(err, bad) {
			containInvalid(c, err.Error())
			return
		}
	}
	h.logContainError("contain: containment failed", userID, err)
	c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
}

// detachApply copies d with Apply wrapped: the real Apply runs in its own
// goroutine, on a context that outlives the request, and its warnings are
// recorded as a second audit event. The wrapper returns at once.
func (h *userHandler) detachApply(d containops.Deps, c *gin.Context, action, userID string) containops.Deps {
	real := d.Apply
	if real == nil {
		return d
	}
	actor := ""
	if cl := ginctx.Claims(c); cl != nil {
		actor = cl.UserID
	}
	rec := h.cfg.Recorder
	d.Apply = func(ctx context.Context) []string {
		go func() {
			bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), containTimeout)
			defer cancel()
			var warns []string
			result := models.AuditResultOK
			defer func() {
				if r := recover(); r != nil {
					warns = []string{fmt.Sprintf("apply_panic: %v", r)}
					result = models.AuditResultError
				}
				if rec == nil {
					return
				}
				ev := audit.APIMutation(actor, models.AuditActorAdmin, "", action, "user", userID, result, "", "")
				if raw, err := json.Marshal(map[string]any{"warnings": nonNil(warns)}); err == nil {
					ev.Meta = raw
				}
				rec.Record(ev)
			}()
			warns = real(bg)
		}()
		return []string{containApplyPending}
	}
	return d
}

func containMeta(c *gin.Context, meta map[string]any) { ginctx.SetAuditMeta(c, meta) }

// getContainment handles GET /admin/users/:id/containment.
func (h *userHandler) getContainment(c *gin.Context) {
	d, ok := h.containDeps(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if _, ok := h.containTarget(c, ctx); !ok {
		return
	}
	row, err := containops.Get(ctx, d, c.Param("id"))
	if err != nil {
		h.logContainError("contain: read containment failed", c.Param("id"), err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"containment": row})
}

// contain handles POST /admin/users/:id/contain.
func (h *userHandler) contain(c *gin.Context) {
	d, ok := h.containDeps(c)
	if !ok {
		return
	}
	var req containRequest
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<16)
	if err := decodeStrict(c, &req); err != nil {
		containBadRequest(c, "invalid JSON body: "+err.Error())
		return
	}
	reason, err := ValidateContainReason(req.Reason)
	if err != nil {
		containInvalid(c, err.Error())
		return
	}
	if req.Effects == nil || len(req.Effects.names()) == 0 {
		containInvalid(c, "effects is required and must turn at least one effect on")
		return
	}
	if err := ValidateContainULID("malware_event_id", req.MalwareEventID); err != nil {
		containInvalid(c, err.Error())
		return
	}
	if err := ValidateContainULID("malware_quarantine_id", req.MalwareQuarantineID); err != nil {
		containInvalid(c, err.Error())
		return
	}

	// A dropped connection must not stop a contain half-way.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), containTimeout)
	defer cancel()
	user, ok := h.containTarget(c, ctx)
	if !ok {
		return
	}
	var by *string
	if cl := ginctx.Claims(c); cl != nil && cl.UserID != "" {
		id := cl.UserID
		by = &id
	}
	c.Set("audit_action", "security.account.contain")
	c.Set("audit_target_type", "user")
	c.Set("audit_target", user.ID)

	res, err := containops.Contain(ctx, h.detachApply(d, c, "security.account.contain.applied", user.ID), user, containops.ContainRequest{
		Reason: reason, Effects: req.Effects.effects(), ContainedBy: by, Source: "manual",
		MalwareEventID: req.MalwareEventID, MalwareQuarantineID: req.MalwareQuarantineID,
	})
	if err != nil {
		h.containFailure(c, user.ID, err)
		return
	}
	meta := map[string]any{"effects": req.Effects.names(), "source": "manual", "warnings": nonNil(res.Warnings)}
	if req.MalwareEventID != nil {
		meta["malware_event_id"] = *req.MalwareEventID
	}
	if req.MalwareQuarantineID != nil {
		meta["malware_quarantine_id"] = *req.MalwareQuarantineID
	}
	containMeta(c, meta)
	c.JSON(http.StatusOK, gin.H{"containment": res.Containment, "warnings": nonNil(res.Warnings)})
}

// release handles POST /admin/users/:id/release. No effects = release all.
func (h *userHandler) release(c *gin.Context) {
	d, ok := h.containDeps(c)
	if !ok {
		return
	}
	var req releaseRequest
	// The body is optional: an empty one releases everything.
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<16))
	if err != nil {
		containBadRequest(c, "invalid body")
		return
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		c.Request.Body = io.NopCloser(bytes.NewReader(raw))
		if err := decodeStrict(c, &req); err != nil {
			containBadRequest(c, "invalid JSON body: "+err.Error())
			return
		}
	}
	var effects *containops.Effects
	names := []string{"all"}
	if req.Effects != nil {
		if len(req.Effects.names()) == 0 {
			containInvalid(c, "effects must turn at least one effect on, or be left out to release everything")
			return
		}
		e := req.Effects.effects()
		effects = &e
		names = req.Effects.names()
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), containTimeout)
	defer cancel()
	user, ok := h.containTarget(c, ctx)
	if !ok {
		return
	}
	c.Set("audit_action", "security.account.release")
	c.Set("audit_target_type", "user")
	c.Set("audit_target", user.ID)

	res, err := containops.Release(ctx, h.detachApply(d, c, "security.account.release.applied", user.ID), user, effects)
	if err != nil {
		h.containFailure(c, user.ID, err)
		return
	}
	containMeta(c, map[string]any{"effects": names, "released": res.Released, "warnings": nonNil(res.Warnings)})
	c.JSON(http.StatusOK, gin.H{"released": res.Released, "containment": res.Containment, "warnings": nonNil(res.Warnings)})
}
