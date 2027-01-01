package repository

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// AliasMove describes the folder that moved and the new owner's home.
type AliasMove struct{ From, To, NewHome string }

// Moving folders can only change targets or remove rules.
func ruleTargetsChanged(before, after models.NginxRules) bool {
	if len(before) != len(after) {
		return true
	}
	for i := range before {
		if before[i].Target != after[i].Target {
			return true
		}
	}
	return false
}

func (r *domainRepo) RewriteAliasPrefix(ctx context.Context, userID, oldHome, newHome string) (int64, error) {
	var changed int64
	type domainRules struct {
		ID         string
		NginxRules models.NginxRules `gorm:"type:json"`
	}
	var dropped []domainRules
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var domains []domainRules
		if err := tx.Model(&models.Domain{}).Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id", "nginx_rules").Where("user_id = ? AND nginx_rules IS NOT NULL", userID).
			Find(&domains).Error; err != nil {
			return fmt.Errorf("read domain rules: %w", err)
		}
		for _, d := range domains {
			rules, removed := d.NginxRules.WithAliasesMoved(oldHome, newHome, newHome)
			if !ruleTargetsChanged(d.NginxRules, rules) {
				continue
			}
			if err := tx.Model(&models.Domain{}).Where("id = ?", d.ID).Update("nginx_rules", rules).Error; err != nil {
				return fmt.Errorf("rewrite aliases for %s: %w", d.ID, err)
			}
			changed++
			if len(removed) > 0 {
				d.NginxRules = removed
				dropped = append(dropped, d)
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for _, d := range dropped {
		for _, rule := range d.NginxRules {
			slog.Warn("alias removed on user rename", "domain_id", d.ID, "type", rule.Type, "path", rule.Path, "target", rule.Target)
		}
	}
	return changed, nil
}

// shortcut: Public server IPs and names resolving to loopback can reach ports published on all interfaces but count as remote here. Revisit when the panel tracks server IPs.
func loopbackProxyPort(rule models.NginxRule) int {
	if rule.Type != "proxy_pass" {
		return 0
	}
	u, err := url.Parse(rule.Target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Port() == "" {
		return 0
	}
	host := u.Hostname()
	if !models.IsLocalhostName(host) && !net.ParseIP(host).IsLoopback() {
		return 0
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		return 0
	}
	return port
}

// A port can appear in several registries, including on a public bind.
// A single different owner takes precedence over any matching entries.
func dropOtherOwnersProxies(tx *gorm.DB, rules models.NginxRules, domainID, newUserID string) (models.NginxRules, models.NginxRules, error) {
	var ports []int
	for _, r := range rules {
		if p := loopbackProxyPort(r); p != 0 {
			ports = append(ports, p)
		}
	}
	if len(ports) == 0 {
		return rules, nil, nil
	}
	var conflicts []int
	err := tx.Raw(`
SELECT a.port FROM port_allocations a
 LEFT JOIN domains d ON a.owner_kind = ? AND d.id = a.owner_id
 LEFT JOIN docker_apps da ON a.owner_kind = ? AND da.id = a.owner_id
 LEFT JOIN python_apps pa ON a.owner_kind = ? AND pa.id = a.owner_id
 WHERE a.protocol = 'tcp' AND a.port IN ?
 AND CASE
   WHEN d.id IS NOT NULL THEN d.id <> ? AND d.user_id <> ?
   WHEN da.id IS NOT NULL THEN da.user_id IS NOT NULL AND da.user_id <> ?
   WHEN pa.id IS NOT NULL THEN pa.user_id <> ?
   ELSE TRUE
 END
UNION ALL
SELECT pp.host_port FROM docker_app_published_ports pp
 JOIN docker_apps da ON da.id = pp.app_id
 WHERE pp.protocol = 'tcp' AND pp.host_port IN ? AND da.user_id <> ?
UNION ALL
SELECT loopback_port FROM python_apps
 WHERE loopback_port IN ? AND user_id <> ?`,
		models.PortOwnerReverseProxy, models.PortOwnerDockerApp, models.PortOwnerPythonApp,
		ports, domainID, newUserID, newUserID, newUserID, ports, newUserID, ports, newUserID).Scan(&conflicts).Error
	if err != nil {
		return nil, nil, fmt.Errorf("check loopback port owners: %w", err)
	}
	if len(conflicts) == 0 {
		return rules, nil, nil
	}
	blocked := make(map[int]bool, len(conflicts))
	for _, p := range conflicts {
		blocked[p] = true
	}
	var kept, removed models.NginxRules
	for _, r := range rules {
		if blocked[loopbackProxyPort(r)] {
			removed = append(removed, r)
		} else {
			kept = append(kept, r)
		}
	}
	return kept, removed, nil
}
