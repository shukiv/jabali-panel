package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/freehostname"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/settingsops"
)

// Free-hostname activation from Server Settings (JAB-213). Lets an admin turn
// on a jabalihosted.com hostname on an ALREADY-installed box, not just at
// install. panel-api performs the register/claim HTTPS to the service (ADR-0050
// — the agent never talks to third parties); the observed source IP is this
// box's public IP, which is exactly the box that gets the label. On a
// successful claim the agent persists the token file + turns on the lifecycle,
// and the hostname is switched through the settings hostname plan
// (settingsops.HostnameEffects).

// freeHostnameAPI is the service base URL; overridable for tests.
var freeHostnameAPI = "https://api.jabalihosted.com"

// freeHostnameHTTP is the outbound client; overridable for tests. TLS
// verification stays ON (production defaults, per CONVENTIONS security rule).
// It dials IPv4 only: the service derives the label from the caller's IPv4
// address and refuses an IPv6 caller, and api.jabalihosted.com also answers
// AAAA, so a dual-stack box would otherwise get its email code and then have
// every claim refused.
var freeHostnameHTTP = freehostname.HTTPClient()

func (h *serverSettingsHandler) freeHostnamePost(ctx context.Context, path string, in any) (int, []byte, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, freeHostnameAPI+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := freeHostnameHTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, out, nil
}

type freeHostnameRegisterReq struct {
	Email string `json:"email"`
}

// register: POST /admin/settings/free-hostname/register — mail a code.
func (h *serverSettingsHandler) freeHostnameRegister(c *gin.Context) {
	var req freeHostnameRegisterReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bad_json"})
		return
	}
	if !isValidEmail(strings.TrimSpace(req.Email)) {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "bad_email"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	status, body, err := h.freeHostnamePost(ctx, "/v1/register", freeHostnameRegisterReq{Email: strings.TrimSpace(req.Email)})
	if err != nil {
		h.cfg.Log.Error("free-hostname register: service unreachable", "err", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "service_unreachable"})
		return
	}
	switch status {
	case http.StatusOK:
		c.JSON(http.StatusOK, gin.H{"ok": true})
	case http.StatusTooManyRequests:
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "rate_limited", "message": "a code was just sent — wait a minute"})
	default:
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "register_failed", "message": jsonField(body, "message")})
	}
}

type freeHostnameClaimReq struct {
	Email string `json:"email"`
	Code  string `json:"code"`
}

// claim: POST /admin/settings/free-hostname/claim — verify code, persist the
// credential via the agent, and switch the panel hostname to the new label.
func (h *serverSettingsHandler) freeHostnameClaim(c *gin.Context) {
	var req freeHostnameClaimReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bad_json"})
		return
	}
	email := strings.TrimSpace(req.Email)
	code := strings.TrimSpace(req.Code)
	if !isValidEmail(email) || code == "" {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "bad_input"})
		return
	}
	if h.cfg.Agent == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "agent_unavailable"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	// The name the server holds now (names only, never its token). A claim
	// from a new address gets a new name; the agent keeps the replaced
	// credential as hostname.env.prev, released below once the panel switched.
	held, herr := freehostname.ReadHeld(ctx, h.cfg.Agent)
	if herr != nil {
		h.cfg.Log.Warn("free-hostname: could not read the stored name; a previous one is not released", "err", herr)
	}
	// One replaced name at a time: another new name would overwrite the
	// unreleased one's credential. Checked before the code is spent.
	if held.Current != nil && held.Previous != nil {
		c.JSON(http.StatusConflict, gin.H{"error": "previous_pending",
			"message": "release " + held.Previous.FQDN + " (the name a claim replaced) first"})
		return
	}
	status, body, err := h.freeHostnamePost(ctx, "/v1/claim", freeHostnameClaimReq{Email: email, Code: code})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "service_unreachable"})
		return
	}
	if status != http.StatusOK {
		// Surface the distinct failure so the UI can guide the operator.
		code := "claim_failed"
		switch status {
		case http.StatusForbidden:
			code = "code_invalid"
		case http.StatusTooManyRequests:
			code = "code_attempts"
			// The service also answers 429 when this address or email has
			// tried too often this hour; a new code doesn't help then.
			if jsonField(body, "error") == "rate_limited" {
				code = "rate_limited"
			}
		case http.StatusUnprocessableEntity:
			code = "bad_source" // CGNAT/bogon public IP — free hostname impossible
		}
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": code, "message": jsonField(body, "message")})
		return
	}

	var claim struct {
		Label string `json:"label"`
		FQDN  string `json:"fqdn"`
		Token string `json:"token"`
	}
	if json.Unmarshal(body, &claim) != nil || claim.FQDN == "" || claim.Token == "" {
		c.JSON(http.StatusBadGateway, gin.H{"error": "bad_claim_response"})
		return
	}

	// Persist the credential + turn on the lifecycle via the agent (root).
	applyCtx, applyCancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer applyCancel()
	prev := held.Current
	// Another name on the same address: the service still sees this server's
	// traffic leave from the address its name was claimed from (mid-move, or
	// NAT), so the new name is a duplicate on the old address. Give it back at
	// once (panel-api holds its fresh token only now) and change nothing.
	if prev != nil && prev.Label != claim.Label {
		if addr := freehostname.LabelIPv4(claim.Label); addr != "" && addr == freehostname.LabelIPv4(prev.Label) {
			dup := &freehostname.Credential{Label: claim.Label, FQDN: claim.FQDN, Token: claim.Token, API: freeHostnameAPI}
			if err := dup.Release(applyCtx, freeHostnameHTTP); err != nil && !errors.Is(err, freehostname.ErrGone) {
				h.cfg.Log.Warn("free-hostname: releasing a same-address duplicate failed", "fqdn", claim.FQDN, "err", err)
			}
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "same_address",
				"message": "this server still reaches the hostname service from " + addr + ", which " + prev.FQDN +
					" already covers; claim again once its traffic leaves from the new address"})
			return
		}
	}
	if _, aerr := h.cfg.Agent.Call(applyCtx, "hostname.free.apply", map[string]any{
		"fqdn":  claim.FQDN,
		"label": claim.Label,
		"email": email,
		"token": claim.Token,
		"api":   freeHostnameAPI,
	}); aerr != nil {
		h.cfg.Log.Error("free-hostname apply failed", "err", aerr)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "apply_failed"})
		return
	}

	// Switch the panel hostname to the claimed name and apply it on the host
	// with the same plan the settings PATCH runs (settingsops.HostnameEffects:
	// the OS name, /etc/hosts and config.toml; the :443 landing vhost),
	// detached and best-effort like there. The plan runs even when the row
	// already holds the name: the claim's one purpose is to serve on it, and
	// a prior claim may have stored it while its detached apply failed (the
	// calls are idempotent), so the "before" row has no hostname.
	if cur, gerr := h.cfg.Repo.Get(applyCtx); gerr == nil && cur != nil {
		cur.Hostname = claim.FQDN
		if uerr := h.cfg.Repo.Upsert(applyCtx, cur); uerr != nil {
			h.cfg.Log.Error("free-hostname: hostname update failed", "err", uerr)
		} else {
			for _, call := range settingsops.HostnameEffects(&models.ServerSettings{}, cur).Calls() {
				go func(call settingsops.AgentCall) {
					bg, cancel := context.WithTimeout(context.Background(), call.Timeout)
					defer cancel()
					if _, err := h.cfg.Agent.Call(bg, call.Method, call.Params); err != nil {
						h.cfg.Log.Error("free-hostname: "+call.Method+" failed", "err", err)
					}
				}(call)
			}
		}
	}

	resp := gin.H{"ok": true, "fqdn": claim.FQDN}
	if prev != nil && prev.Label != claim.Label {
		// The old name points at an address this server may no longer have;
		// releasing it keeps it from resolving to whoever gets that address
		// next. Anything still under it (a mail switchover) keeps it for now,
		// and the card offers the release later.
		relCtx, relCancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 45*time.Second)
		defer relCancel()
		out, err := freehostname.ReleaseVia(relCtx, h.cfg.Agent, true, prev.Label)
		switch {
		case err == nil && out.Error == "":
			resp["released"] = out.Released
		case err == nil && out.Error == freehostname.OutcomeInUse:
			resp["previous_in_use"] = prev.FQDN
		default:
			h.cfg.Log.Warn("free-hostname: releasing the previous name failed", "fqdn", prev.FQDN, "err", err, "outcome", out.Error)
			resp["release_failed"] = prev.FQDN
		}
	}
	c.JSON(http.StatusOK, resp)
}

// status: GET /admin/settings/free-hostname — the free name this server holds
// (and a replaced one not released yet), what uses it, and whether it was
// claimed from another address than the server's public IPv4 (an IP move).
// The token stays root-side: the agent returns names only.
func (h *serverSettingsHandler) freeHostnameStatus(c *gin.Context) {
	if h.cfg.Agent == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "agent_unavailable"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	held, err := freehostname.ReadHeld(ctx, h.cfg.Agent)
	if err != nil {
		h.cfg.Log.Error("free-hostname status: read the stored name", "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "credential_unreadable"})
		return
	}
	s, err := h.cfg.Repo.Get(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "settings_unavailable"})
		return
	}
	c.JSON(http.StatusOK, freehostname.StatusOf(held, s))
}

// release: POST /admin/settings/free-hostname/release {"previous": bool} —
// give a free name back and remove its credential, so the server can use its
// own hostname or claim a new one. The agent runs the root CLI, which reads
// the token itself. Refused while anything still uses the name.
func (h *serverSettingsHandler) freeHostnameRelease(c *gin.Context) {
	if h.cfg.Agent == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "agent_unavailable"})
		return
	}
	var req struct {
		Previous bool `json:"previous"`
	}
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bad_json"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 60*time.Second)
	defer cancel()
	held, err := freehostname.ReadHeld(ctx, h.cfg.Agent)
	if err != nil {
		h.cfg.Log.Error("free-hostname release: read the stored name", "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "credential_unreadable"})
		return
	}
	target := held.Current
	if req.Previous {
		target = held.Previous
	}
	if target == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": freehostname.OutcomeNone, "message": "this server has no such free hostname"})
		return
	}
	out, err := freehostname.ReleaseVia(ctx, h.cfg.Agent, req.Previous, target.Label)
	if err != nil {
		h.cfg.Log.Error("free-hostname release", "fqdn", target.FQDN, "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "release_unavailable", "message": "the release could not be run on this server"})
		return
	}
	switch out.Error {
	case "":
		// The CLI's audit row names root; this one names the admin.
		if claims := ginctx.Claims(c); claims != nil {
			h.cfg.Log.Info("event=audit kind=free_hostname_released actor_id="+claims.UserID, "fqdn", out.Released)
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "released": out.Released})
	case freehostname.OutcomeNone:
		c.JSON(http.StatusNotFound, gin.H{"error": out.Error, "message": out.Message})
	case freehostname.OutcomeInUse, freehostname.OutcomeChanged:
		c.JSON(http.StatusConflict, gin.H{"error": out.Error, "message": out.Message, "used_by": out.UsedBy})
	case freehostname.OutcomeRefused:
		// 422, not 502: Cloudflare replaces a 502's body (GH #2077).
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": out.Error, "message": out.Message})
	case freehostname.OutcomeUnreachable:
		c.JSON(http.StatusBadGateway, gin.H{"error": "service_unreachable"})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": out.Error, "message": out.Message})
	}
}

// jsonField pulls a top-level string field from a JSON body, "" on any miss.
func jsonField(body []byte, key string) string {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}
