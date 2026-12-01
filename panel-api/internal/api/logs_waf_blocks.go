package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const wafBlocksTimeout = 60 * time.Second

// Deliberately independent of the agent's types: additional agent fields
// cannot cross this tenant-facing boundary.
type wafBlock struct {
	Time   time.Time      `json:"time"`
	Host   string         `json:"host"`
	Path   string         `json:"path"`
	Rules  []wafBlockRule `json:"rules"`
	Action string         `json:"action"`
}
type wafBlockRule struct {
	ID      string `json:"id"`
	Message string `json:"message"`
}

func (h *logHandler) wafBlocks(c *gin.Context) {
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthenticated"})
		return
	}
	unavailable := func(status int) { c.JSON(status, gin.H{"error": "waf_blocks_unavailable"}) }
	if h.cfg.Domains == nil || h.cfg.CRSHostModes == nil || h.cfg.Agent == nil {
		unavailable(http.StatusServiceUnavailable)
		return
	}
	// Never use List (even for admins) or request-provided hosts as authority.
	owned := map[string]time.Time{}
	for offset := 0; ; {
		domains, total, err := h.cfg.Domains.ListByUserID(c.Request.Context(), claims.UserID, repository.ListOptions{
			Offset: offset, Limit: 200, Sort: "name", Order: "asc", OmitHeavyColumns: true,
		})
		if err != nil {
			unavailable(http.StatusServiceUnavailable)
			return
		}
		for _, d := range domains {
			for _, host := range []string{strings.ToLower(d.Name), "www." + strings.ToLower(d.Name)} {
				if old, ok := owned[host]; !ok || d.CreatedAt.After(old) {
					owned[host] = d.CreatedAt
				}
			}
		}
		offset += len(domains)
		if int64(offset) >= total {
			break
		}
		// An incomplete repository read must not masquerade as a complete log.
		if len(domains) == 0 {
			unavailable(http.StatusServiceUnavailable)
			return
		}
	}
	if values, provided := c.Request.URL.Query()["host"]; provided {
		host := strings.ToLower(strings.TrimSpace(values[0]))
		created, ok := owned[host]
		if !ok {
			c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
			return
		}
		owned = map[string]time.Time{host: created}
	}
	modes, err := h.cfg.CRSHostModes.List(c.Request.Context())
	if err != nil {
		unavailable(http.StatusServiceUnavailable)
		return
	}
	detect := []string{}
	for _, mode := range modes {
		host := strings.ToLower(mode.Host)
		if _, ok := owned[host]; ok && mode.Mode == "detect" {
			detect = append(detect, host)
		}
	}
	sort.Strings(detect)
	hosts := make([]string, 0, len(owned))
	for host := range owned {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	var result struct {
		Blocks     []wafBlock `json:"blocks"`
		ScanCapped bool       `json:"scan_capped"`
	}
	if len(hosts) > 0 {
		extendWriteDeadline(c, wafBlocksTimeout+10*time.Second)
		ctx, cancel := context.WithTimeout(c.Request.Context(), wafBlocksTimeout)
		defer cancel()
		raw, err := h.cfg.Agent.Call(ctx, "security.crowdsec.appsec.blocks", map[string]any{"hosts": hosts, "since_hours": 168, "limit": 200})
		if err != nil {
			var timeout net.Error
			if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() {
				unavailable(http.StatusGatewayTimeout)
			} else {
				unavailable(http.StatusBadGateway)
			}
			return
		}
		if err := json.Unmarshal(raw, &result); err != nil || result.Blocks == nil {
			unavailable(http.StatusBadGateway)
			return
		}
	}
	data := []wafBlock{}
	for _, row := range result.Blocks {
		created, ok := owned[row.Host]
		if !ok || row.Time.IsZero() || row.Time.Before(created) {
			continue
		}
		if i := strings.IndexAny(row.Path, "?#"); i >= 0 {
			row.Path = row.Path[:i]
		}
		row.Time = row.Time.UTC()
		row.Action = "blocked"
		if row.Rules == nil {
			row.Rules = []wafBlockRule{}
		}
		data = append(data, row)
	}
	sort.SliceStable(data, func(i, j int) bool { return data[i].Time.After(data[j].Time) })
	if len(data) > 200 {
		data = data[:200]
	}
	c.JSON(http.StatusOK, gin.H{"data": data, "total": len(data), "page": 1, "page_size": len(data), "detect_hosts": detect, "scan_capped": result.ScanCapped, "since_hours": 168})
}
