package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type tombCall struct {
	method string
	params json.RawMessage
}

// tombAgent answers the containment verbs the way the real agent does: a JSON
// body for each, user.inspect from the inspect map (missing = not found).
type tombAgent struct {
	mu           sync.Mutex
	calls        []tombCall
	inspect      map[string]uint32
	inspectErr   error
	resolverBody json.RawMessage // nil = {"users":0,"warnings":[]}
}

func (a *tombAgent) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	b, _ := json.Marshal(params)
	a.mu.Lock()
	a.calls = append(a.calls, tombCall{method, b})
	a.mu.Unlock()
	switch method {
	case "user.inspect":
		if a.inspectErr != nil {
			return nil, a.inspectErr
		}
		name := params.(map[string]string)["username"]
		uid, ok := a.inspect[name]
		if !ok {
			return nil, &agentwire.AgentError{Code: agentwire.CodeNotFound, Message: "user does not exist"}
		}
		return json.RawMessage(`{"uid":` + itoa(uid) + `,"home":"/home/` + name + `"}`), nil
	case "contain.resolver.sync":
		if a.resolverBody != nil {
			return a.resolverBody, nil
		}
		return json.RawMessage(`{"users":0,"warnings":[]}`), nil
	case "user.egress.read_counters":
		return json.RawMessage(`{"counters":[]}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func itoa(u uint32) string {
	b, _ := json.Marshal(u)
	return string(b)
}

func (a *tombAgent) last(method string) (json.RawMessage, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	var out json.RawMessage
	for _, c := range a.calls {
		if c.method == method {
			n++
			out = c.params
		}
	}
	return out, n
}

func (a *tombAgent) reset() { a.mu.Lock(); a.calls = nil; a.mu.Unlock() }

type tombPolicies struct {
	repository.UserEgressPolicyRepository
	live []repository.PolicyForReconcile
}

func (p *tombPolicies) SeedMissing(context.Context, string, time.Time) (int64, error) { return 0, nil }
func (p *tombPolicies) ListAllForReconcile(context.Context) ([]repository.PolicyForReconcile, error) {
	return p.live, nil
}
func (p *tombPolicies) ListLoopbackAppPorts(context.Context) ([]repository.LoopbackAppPort, error) {
	return nil, nil
}

// tombDomains: live domain rows by name for the owner check, plus the lookup
// error to return.
type tombDomains struct {
	testDomains
	byName  map[string]bool
	findErr error
}

func (d *tombDomains) FindByName(_ context.Context, name string) (*models.Domain, error) {
	if d.findErr != nil {
		return nil, d.findErr
	}
	if d.byName[name] {
		return &models.Domain{ID: "live-" + name, Name: name, UserID: "other"}, nil
	}
	return nil, repository.ErrNotFound
}

type tombFixture struct {
	r     *Reconciler
	agent *tombAgent
	tombs *userTeardownRepoFake
	cont  *memContainmentRepo
	users *containTestUserRepo
}

func newTombFixture(t *testing.T, rows []models.UserTeardown, live []repository.PolicyForReconcile) *tombFixture {
	t.Helper()
	f := &tombFixture{
		agent: &tombAgent{inspect: map[string]uint32{}},
		tombs: &userTeardownRepoFake{rows: rows},
		cont:  newMemCont(),
		users: newContainTestUserRepo(),
	}
	f.r = &Reconciler{
		accountContainments: f.cont,
		users:               f.users,
		agent:               f.agent,
		userTeardowns:       f.tombs,
		userEgressPolicies:  &tombPolicies{live: live},
		serverSettings:      &testServerSettings{mailEnabled: true},
		domains:             &tombDomains{testDomains: testDomains{byUser: map[string][]models.Domain{}}, byName: map[string]bool{}},
	}
	f.r.log = discardLogger()
	return f
}

type egressPayload struct {
	Users []struct {
		Username string `json:"username"`
		State    string `json:"state"`
	} `json:"users"`
}

func (f *tombFixture) egressUsers(t *testing.T) map[string]string {
	t.Helper()
	raw, n := f.agent.last("user.egress.apply")
	if n == 0 {
		t.Fatal("no user.egress.apply call")
	}
	var p egressPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, u := range p.Users {
		out[u.Username] = u.State
	}
	return out
}

func (f *tombFixture) resolverUsers(t *testing.T) map[string]uint32 {
	t.Helper()
	raw, n := f.agent.last("contain.resolver.sync")
	if n == 0 {
		t.Fatal("no contain.resolver.sync call")
	}
	var p struct {
		Users []struct {
			UID      uint32 `json:"uid"`
			Username string `json:"username"`
		} `json:"users"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	out := map[string]uint32{}
	for _, u := range p.Users {
		out[u.Username] = u.UID
	}
	return out
}

func (f *tombFixture) mailDomains(t *testing.T) []string {
	t.Helper()
	raw, n := f.agent.last("mail.contained.sync")
	if n == 0 {
		t.Fatal("no mail.contained.sync call")
	}
	var p struct {
		Domains []string `json:"domains"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	return p.Domains
}

func aliceTombstone() models.UserTeardown {
	return models.UserTeardown{Username: "alice", LinuxUID: 1001, ContainEgress: true, ContainMailDomains: []string{"a.example"}}
}

func hasWarning(ws []string, sub string) bool {
	for _, w := range ws {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

func TestContainmentTombstone_TeardownFailureKeepsAccountInAllThreeLists(t *testing.T) {
	f := newTombFixture(t, []models.UserTeardown{aliceTombstone()}, nil)
	f.agent.inspect["alice"] = 1001

	warns := f.r.ApplyContainment(context.Background())

	if st := f.egressUsers(t)["alice"]; st != "contained" {
		t.Fatalf("egress state for the tombstone account = %q, want contained", st)
	}
	if uid := f.resolverUsers(t)["alice"]; uid != 1001 {
		t.Fatalf("resolver uid = %d, want 1001", uid)
	}
	if got := f.mailDomains(t); len(got) != 1 || got[0] != "a.example" {
		t.Fatalf("mail list = %v, want [a.example]", got)
	}
	if hasWarning(warns, "egress_not_applied") {
		t.Fatalf("a tombstone must not trip the missing-policy check: %v", warns)
	}
}

func TestContainmentTombstone_TeardownSuccessDropsItFromTheNextPass(t *testing.T) {
	row := aliceTombstone()
	f := newTombFixture(t, []models.UserTeardown{row}, nil)
	f.agent.inspect["alice"] = 1001
	f.r.ApplyContainment(context.Background()) // fail state: still listed
	f.agent.reset()

	// The account is removed; runUserTeardown deletes the tombstone, then
	// applies once.
	delete(f.agent.inspect, "alice")
	f.r.runUserTeardown(row)

	if len(f.tombs.deleted) != 1 {
		t.Fatalf("tombstone not deleted: %v", f.tombs.deleted)
	}
	if _, n := f.agent.last("user.egress.apply"); n != 1 {
		t.Fatalf("expected one apply after the teardown, got %d", n)
	}
	if st, ok := f.egressUsers(t)["alice"]; ok {
		t.Fatalf("egress still lists the removed account (%q)", st)
	}
	if got := f.resolverUsers(t); len(got) != 0 {
		t.Fatalf("resolver still lists %v", got)
	}
	if got := f.mailDomains(t); len(got) != 0 {
		t.Fatalf("mail list still holds %v", got)
	}
}

func TestContainmentTombstone_TeardownWithoutContainmentDoesNotApply(t *testing.T) {
	row := models.UserTeardown{Username: "bob", LinuxUID: 1002}
	f := newTombFixture(t, []models.UserTeardown{row}, nil)
	f.r.runUserTeardown(row)
	if _, n := f.agent.last("user.egress.apply"); n != 0 {
		t.Fatalf("an uncontained teardown must not re-apply containment, got %d applies", n)
	}
}

func TestContainmentTombstone_LiveUserWinsByUsernameAndUID(t *testing.T) {
	rows := []models.UserTeardown{
		{Username: "alice", LinuxUID: 1001, ContainEgress: true},
		{Username: "carol", LinuxUID: 1005, ContainEgress: true}, // another name, same uid as live dave
	}
	uid1001, uid1005 := uint(1001), uint(1005)
	live := []repository.PolicyForReconcile{
		{UserID: "u9", Username: "alice", UID: &uid1001, State: models.UserEgressStateEnforced},
		{UserID: "u8", Username: "dave", UID: &uid1005, State: models.UserEgressStateEnforced},
	}
	f := newTombFixture(t, rows, live)
	f.agent.inspect["alice"], f.agent.inspect["carol"] = 1001, 1005
	// A live contained row for alice puts her in the resolver list too.
	un := "alice"
	f.users.put(&models.User{ID: "u9", Username: &un, LinuxUID: uint32p(1001)})
	f.cont.rows["u9"] = &models.AccountContainment{UserID: "u9", Egress: true}

	f.r.ApplyContainment(context.Background())

	eg := f.egressUsers(t)
	if eg["alice"] != models.UserEgressStateEnforced {
		t.Fatalf("live alice must keep her own policy, got %q", eg["alice"])
	}
	if _, ok := eg["carol"]; ok {
		t.Fatal("a tombstone with a live uid owner must not be sent")
	}
	// The agent refuses a duplicate name or uid in the resolver list, so the
	// live alice must appear once and the tombstone not at all.
	raw, _ := f.agent.last("contain.resolver.sync")
	if n := strings.Count(string(raw), `"alice"`); n != 1 {
		t.Fatalf("resolver payload names alice %d times: %s", n, raw)
	}
	f.agent.mu.Lock()
	for _, c := range f.agent.calls {
		if c.method == "user.inspect" && strings.Contains(string(c.params), "alice") {
			t.Error("a tombstone with a live owner must not be inspected")
		}
	}
	f.agent.mu.Unlock()
}

func TestContainmentTombstone_ListErrorSendsNoList(t *testing.T) {
	f := newTombFixture(t, nil, nil)
	f.tombs.listErr = errors.New("db down")
	un := "bob"
	f.users.put(&models.User{ID: "u2", Username: &un, LinuxUID: uint32p(1002)})
	f.cont.rows["u2"] = &models.AccountContainment{UserID: "u2", Egress: true, Mail: true}

	warns := f.r.ApplyContainment(context.Background())

	for _, m := range []string{"user.egress.apply", "contain.resolver.sync", "mail.contained.sync"} {
		if _, n := f.agent.last(m); n != 0 {
			t.Errorf("%s was sent although the tombstone list is unreadable", m)
		}
	}
	if !hasWarning(warns, "containment_tombstones_unreadable: db down") {
		t.Fatalf("missing warning: %v", warns)
	}
}

func TestContainmentTombstone_InspectNotFoundLeavesAccountOut(t *testing.T) {
	f := newTombFixture(t, []models.UserTeardown{aliceTombstone()}, nil)
	un := "bob"
	f.users.put(&models.User{ID: "u2", Username: &un, LinuxUID: uint32p(1002)})
	f.cont.rows["u2"] = &models.AccountContainment{UserID: "u2", Egress: true}
	// alice is not known to the agent: one stale tombstone must not stop bob.

	warns := f.r.ApplyContainment(context.Background())

	got := f.resolverUsers(t)
	if _, ok := got["alice"]; ok || got["bob"] != 1002 {
		t.Fatalf("resolver = %v, want only bob", got)
	}
	if hasWarning(warns, "uid_mismatch") {
		t.Fatalf("a missing account is not a uid mismatch: %v", warns)
	}
}

func TestContainmentTombstone_InspectUIDMismatchLeavesAccountOutWithWarning(t *testing.T) {
	f := newTombFixture(t, []models.UserTeardown{aliceTombstone()}, nil)
	f.agent.inspect["alice"] = 2222

	warns := f.r.ApplyContainment(context.Background())

	if got := f.resolverUsers(t); len(got) != 0 {
		t.Fatalf("resolver = %v, want empty", got)
	}
	if !hasWarning(warns, "containment_tombstone_uid_mismatch: alice") {
		t.Fatalf("missing warning: %v", warns)
	}
}

func TestContainmentTombstone_InspectErrorSendsNoResolverList(t *testing.T) {
	f := newTombFixture(t, []models.UserTeardown{aliceTombstone()}, nil)
	f.agent.inspectErr = errors.New("agent timeout")

	warns := f.r.ApplyContainment(context.Background())

	if _, n := f.agent.last("contain.resolver.sync"); n != 0 {
		t.Fatal("resolver sync sent although a tombstone could not be checked")
	}
	if !hasWarning(warns, "resolver_block_not_applied") {
		t.Fatalf("missing warning: %v", warns)
	}
}

func TestContainmentTombstone_MailDomainReRegisteredByAnotherTenantIsNotHeld(t *testing.T) {
	row := models.UserTeardown{Username: "alice", LinuxUID: 1001, ContainMailDomains: []string{"a.example", "b.example", "Bad_Name"}}
	f := newTombFixture(t, []models.UserTeardown{row}, nil)
	f.r.domains.(*tombDomains).byName["b.example"] = true // tenant B owns it now

	warns := f.r.ApplyContainment(context.Background())

	got := f.mailDomains(t)
	if len(got) != 1 || got[0] != "a.example" {
		t.Fatalf("mail list = %v, want only the unowned a.example", got)
	}
	if !hasWarning(warns, "mail_hold_not_applied: bad_name refused by name check") {
		t.Fatalf("a refused name keeps today's warning: %v", warns)
	}
}

func TestContainmentTombstone_MailDomainLookupErrorSendsNoMailList(t *testing.T) {
	row := models.UserTeardown{Username: "alice", LinuxUID: 1001, ContainMailDomains: []string{"a.example"}}
	f := newTombFixture(t, []models.UserTeardown{row}, nil)
	f.r.domains.(*tombDomains).findErr = errors.New("db down")

	warns := f.r.ApplyContainment(context.Background())

	if _, n := f.agent.last("mail.contained.sync"); n != 0 {
		t.Fatal("mail list sent although a tombstone domain could not be checked")
	}
	if !hasWarning(warns, "mail_hold_not_applied") {
		t.Fatalf("missing warning: %v", warns)
	}
}

func TestContainmentTombstone_MailListMergesLiveAndTombstoneSorted(t *testing.T) {
	row := models.UserTeardown{Username: "alice", LinuxUID: 1001, ContainMailDomains: []string{"z.example", "m.example"}}
	f := newTombFixture(t, []models.UserTeardown{row}, nil)
	f.cont.rows["u2"] = &models.AccountContainment{UserID: "u2", Mail: true}
	f.r.domains.(*tombDomains).byUser["u2"] = []models.Domain{{ID: "d2", Name: "m.example"}, {ID: "d3", Name: "c.example"}}
	f.r.domains.(*tombDomains).byName["m.example"] = true // the live contained owner

	f.r.ApplyContainment(context.Background())

	if got := strings.Join(f.mailDomains(t), ","); got != "c.example,m.example,z.example" {
		t.Fatalf("mail list = %s", got)
	}
}

func TestContainmentResolver_EmptyAgentBodyIsUnreadableAndNotStored(t *testing.T) {
	f := newTombFixture(t, nil, nil)
	un := "bob"
	f.users.put(&models.User{ID: "u2", Username: &un, LinuxUID: uint32p(1002)})
	f.cont.rows["u2"] = &models.AccountContainment{UserID: "u2", Egress: true}
	f.agent.resolverBody = json.RawMessage{}

	warns := f.r.ApplyContainment(context.Background())
	if !hasWarning(warns, "resolver_block_not_applied: unreadable agent response") {
		t.Fatalf("missing warning: %v", warns)
	}
	f.agent.reset()
	f.r.ApplyContainment(context.Background())
	if _, n := f.agent.last("contain.resolver.sync"); n != 1 {
		t.Fatalf("the unreadable answer must not store the sum; the next pass sends again (got %d calls)", n)
	}
}

type tombAliasRepo struct {
	repository.WebDomainAliasRepository
	byHost map[string]bool
	err    error
}

func (a *tombAliasRepo) FindByHostname(_ context.Context, host string) (*models.WebDomainAlias, error) {
	if a.err != nil {
		return nil, a.err
	}
	if a.byHost[host] {
		return &models.WebDomainAlias{Hostname: host}, nil
	}
	return nil, repository.ErrNotFound
}

func TestContainmentTombstone_MailNameHeldAsAnotherTenantsAliasIsNotHeld(t *testing.T) {
	row := models.UserTeardown{Username: "alice", LinuxUID: 1001, ContainMailDomains: []string{"a.example", "www.b.example"}}
	f := newTombFixture(t, []models.UserTeardown{row}, nil)
	f.r.webDomainAliases = &tombAliasRepo{byHost: map[string]bool{"www.b.example": true}}

	f.r.ApplyContainment(context.Background())

	if got := f.mailDomains(t); len(got) != 1 || got[0] != "a.example" {
		t.Fatalf("mail list = %v, want only a.example", got)
	}
}

func TestContainmentTombstone_AliasLookupErrorSendsNoMailList(t *testing.T) {
	row := models.UserTeardown{Username: "alice", LinuxUID: 1001, ContainMailDomains: []string{"a.example"}}
	f := newTombFixture(t, []models.UserTeardown{row}, nil)
	f.r.webDomainAliases = &tombAliasRepo{err: errors.New("db down")}

	warns := f.r.ApplyContainment(context.Background())

	if _, n := f.agent.last("mail.contained.sync"); n != 0 || !hasWarning(warns, "mail_hold_not_applied") {
		t.Fatalf("calls=%d warns=%v", n, warns)
	}
}

func (f *tombFixture) inspected(name string) bool {
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	for _, c := range f.agent.calls {
		if c.method == "user.inspect" && strings.Contains(string(c.params), name) {
			return true
		}
	}
	return false
}

func TestContainmentTombstone_ResolverSkipsUsernameLiveAgain(t *testing.T) {
	f := newTombFixture(t, []models.UserTeardown{aliceTombstone()}, nil)
	f.agent.inspect["alice"] = 1001 // the new account would pass the uid check
	f.users.liveNames = map[string]bool{"alice": true}

	f.r.ApplyContainment(context.Background())

	if f.inspected("alice") {
		t.Fatal("a tombstone whose username is live again must not be inspected")
	}
	if got := f.resolverUsers(t); len(got) != 0 {
		t.Fatalf("resolver = %v, want empty", got)
	}
}

func TestContainmentTombstone_ResolverUsernameLookupErrorSendsNoResolverList(t *testing.T) {
	f := newTombFixture(t, []models.UserTeardown{aliceTombstone()}, nil)
	f.agent.inspect["alice"] = 1001
	f.users.usernameErr = errors.New("db down")

	warns := f.r.ApplyContainment(context.Background())

	if _, n := f.agent.last("contain.resolver.sync"); n != 0 {
		t.Fatal("resolver sync sent although the live-user check failed")
	}
	if !hasWarning(warns, "resolver_block_not_applied") {
		t.Fatalf("missing warning: %v", warns)
	}
}

func TestContainmentTombstone_MailSkipsUsernameLiveAgain(t *testing.T) {
	rows := []models.UserTeardown{
		{Username: "alice", LinuxUID: 1001, ContainMailDomains: []string{"a.example"}},
		{Username: "carol", LinuxUID: 1003, ContainMailDomains: []string{"c.example"}},
	}
	f := newTombFixture(t, rows, nil)
	f.users.liveNames = map[string]bool{"alice": true}

	f.r.ApplyContainment(context.Background())

	if got := f.mailDomains(t); len(got) != 1 || got[0] != "c.example" {
		t.Fatalf("mail list = %v, want only carol's c.example", got)
	}
}

func TestProcessUserTeardowns_LiveUsernameDropAppliesContainment(t *testing.T) {
	f := newTombFixture(t, []models.UserTeardown{aliceTombstone()}, nil)
	f.users.liveNames = map[string]bool{"alice": true}

	f.r.processUserTeardowns(context.Background())

	if len(f.tombs.deleted) != 1 {
		t.Fatalf("stale tombstone not dropped: %v", f.tombs.deleted)
	}
	if _, n := f.agent.last("user.egress.apply"); n != 1 {
		t.Fatalf("expected one containment apply after the drop, got %d", n)
	}
	if _, ok := f.egressUsers(t)["alice"]; ok {
		t.Fatal("the dropped tombstone is still in the egress list")
	}
}

func TestProcessUserTeardowns_LiveUsernameDropWithoutContainmentDoesNotApply(t *testing.T) {
	f := newTombFixture(t, []models.UserTeardown{{Username: "bob", LinuxUID: 1002}}, nil)
	f.users.liveNames = map[string]bool{"bob": true}

	f.r.processUserTeardowns(context.Background())

	if _, n := f.agent.last("user.egress.apply"); n != 0 {
		t.Fatalf("got %d applies for an uncontained tombstone", n)
	}
}
