package reconciler

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// GH #1999: a domain's front_controller rule reaches the agent as the
// php_fallback param, never as a server-scope `location /` in rule_directives
// (which would make the agent drop its PHP locations).
func TestCreateDomainOnAgent_SendsFrontControllerFallback(t *testing.T) {
	for _, c := range []struct {
		name  string
		rules models.NginxRules
		want  string
	}{
		{"no rule", nil, ""},
		{"rule", models.NginxRules{{Type: "front_controller", Script: "/index.php", Query: "mod=$uri&$args"}}, "/index.php?mod=$uri&$args"},
		{"invalid stored rule", models.NginxRules{{Type: "front_controller", Script: "/index.php", Query: "a=1; deny all"}}, ""},
	} {
		r, ag, dom, _ := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, cfEdgeAddrs, true)
		dom.NginxRules = c.rules
		r.createDomainOnAgent(context.Background(), dom, true)
		call, ok := findAgentCall(ag, "domain.create")
		if !ok {
			t.Fatalf("%s: domain.create was not dispatched", c.name)
		}
		params := call.params.(map[string]any)
		if params["php_fallback"] != c.want {
			t.Errorf("%s: php_fallback = %v, want %q", c.name, params["php_fallback"], c.want)
		}
		if rd, _ := params["rule_directives"].(string); strings.Contains(rd, "location /") || strings.Contains(rd, "try_files") {
			t.Errorf("%s: front controller leaked into rule_directives: %q", c.name, rd)
		}
	}
}

// GH #2997: ip_access rules reach the agent as the ip_access param (a
// request-wide check the agent renders), never as nginx text. A domain without
// one sends no key, so its payload is unchanged. The JSON is pinned because the
// agent decodes exactly this shape (panel-agent ip_access contract test).
func TestCreateDomainOnAgent_SendsIPAccess(t *testing.T) {
	r, ag, dom, _ := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, cfEdgeAddrs, true)
	dom.NginxRules = models.NginxRules{{Type: "ip_access", Path: "/", Mode: "deny_list", IPs: []string{"203.0.113.0/24"}}}
	r.createDomainOnAgent(context.Background(), dom, true)
	call, ok := findAgentCall(ag, "domain.create")
	if !ok {
		t.Fatal("domain.create was not dispatched")
	}
	params := call.params.(map[string]any)
	b, err := json.Marshal(params["ip_access"])
	if err != nil {
		t.Fatal(err)
	}
	if want := `[{"path":"/","mode":"deny_list","ips":["203.0.113.0/24"]}]`; string(b) != want {
		t.Errorf("ip_access = %s, want %s", b, want)
	}
	if rd, _ := params["rule_directives"].(string); strings.Contains(rd, "location") {
		t.Errorf("ip_access leaked into rule_directives: %q", rd)
	}

	r, ag, dom, _ = frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, cfEdgeAddrs, true)
	r.createDomainOnAgent(context.Background(), dom, true)
	call, _ = findAgentCall(ag, "domain.create")
	if _, has := call.params.(map[string]any)["ip_access"]; has {
		t.Error("a domain without ip_access rules must send no ip_access key")
	}
}
