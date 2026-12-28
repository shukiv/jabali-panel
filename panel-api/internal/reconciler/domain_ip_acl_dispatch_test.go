package reconciler

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// stubIPACLs answers ListByDomain only; the embedded nil interface panics on
// anything else, which the reconciler must not call here.
type stubIPACLs struct {
	repository.DomainIPACLRepository
	rows []models.DomainIPACL
	err  error
}

func (s *stubIPACLs) ListByDomain(context.Context, string) ([]models.DomainIPACL, error) {
	return s.rows, s.err
}

// A failed ACL lookup must skip the render: a vhost without ip_acls would
// drop every deny line until the next tick.
func TestCreateDomainOnAgent_IPACLLookupFailureSkipsRender(t *testing.T) {
	r, ag, dom, _ := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, cfEdgeAddrs, true)
	r.WithDomainIPACLs(&stubIPACLs{err: errors.New("db gone")})

	r.createDomainOnAgent(context.Background(), dom, true)
	if got := countDomainCreate(ag); got != 0 {
		t.Fatalf("a failed IP ACL lookup must not dispatch, got %d domain.create calls", got)
	}
}

// Control: a successful lookup carries the rule to the agent.
func TestCreateDomainOnAgent_IPACLsReachAgent(t *testing.T) {
	r, ag, dom, _ := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, cfEdgeAddrs, true)
	r.WithDomainIPACLs(&stubIPACLs{rows: []models.DomainIPACL{{CIDR: "192.0.2.0/24", Action: "deny"}}})

	r.createDomainOnAgent(context.Background(), dom, false)
	call, ok := findAgentCall(ag, "domain.create")
	if !ok {
		t.Fatal("domain.create was not dispatched")
	}
	want := []map[string]string{{"cidr": "192.0.2.0/24", "action": "deny"}}
	if got := call.params.(map[string]any)["ip_acls"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("ip_acls = %#v, want %#v", got, want)
	}
}
