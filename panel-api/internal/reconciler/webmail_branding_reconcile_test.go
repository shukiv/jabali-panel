package reconciler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/webmailbranding"
)

type fakeWebmailBrandingRepo struct {
	repository.DomainWebmailBrandingRepository
	rows []repository.WebmailBrandingRow
}

func (f *fakeWebmailBrandingRepo) ListAll(context.Context) ([]repository.WebmailBrandingRow, error) {
	return f.rows, nil
}

func countAgentCalls(ag *fakeAgent, method string) int {
	ag.mu.Lock()
	defer ag.mu.Unlock()
	n := 0
	for _, c := range ag.calls {
		if c.method == method {
			n++
		}
	}
	return n
}

// The agent gets the brand text and the branding of every domain whose
// branding applies; an owner's branding whose package lost the switch is
// left out. An unchanged branding is not sent again; a change is, on the
// next pass at least webmailBrandingMinInterval after the last send. The
// pictures of a domain whose row is gone are removed.
func TestReconcileWebmailBranding_SendsWhatApplies(t *testing.T) {
	r, ag, _, _ := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, cfEdgeAddrs, true)
	s, _ := r.serverSettings.Get(context.Background())
	s.PanelBrandText = "Acme Hosting"

	const kept, off, deleted = "01HZZZZZZZZZZZZZZZZZZZZZZZ", "01HXXXXXXXXXXXXXXXXXXXXXXX", "01HYYYYYYYYYYYYYYYYYYYYYYY"
	dir := t.TempDir()
	r.webmailBrandingDir = dir
	for _, id := range []string{kept, off, deleted} {
		if err := webmailbranding.Write(dir, id, webmailbranding.LogoLight, []byte("png")); err != nil {
			t.Fatal(err)
		}
	}
	repo := &fakeWebmailBrandingRepo{rows: []repository.WebmailBrandingRow{
		{DomainWebmailBranding: models.DomainWebmailBranding{DomainID: kept, AppName: "A Mail", LogoLight: "aaaaaaaaaaaa"}, DomainName: "a.com", Applies: true},
		{DomainWebmailBranding: models.DomainWebmailBranding{DomainID: off, AppName: "B Mail"}, DomainName: "b.com", Applies: false},
	}}
	r.WithWebmailBranding(repo)

	run := func() {
		ctx, rr := ensureRun(context.Background(), RunNormal)
		r.reconcileWebmailBranding(ctx)
		rr.finish()
	}
	run()
	call, ok := findAgentCall(ag, "webmail.branding.apply")
	if !ok {
		t.Fatal("webmail.branding.apply was not called")
	}
	p := call.params.(map[string]any)
	if p["brand_text"] != "Acme Hosting" {
		t.Fatalf("brand_text = %v", p["brand_text"])
	}
	domains := p["domains"].([]webmailbranding.AgentDomain)
	if len(domains) != 1 || domains[0].Host != "mail.a.com" || domains[0].AppName != "A Mail" {
		t.Fatalf("domains = %+v, want only mail.a.com", domains)
	}
	if _, err := os.Stat(filepath.Join(dir, deleted)); !os.IsNotExist(err) {
		t.Fatal("the pictures of a domain with no branding row stayed")
	}
	for _, id := range []string{kept, off} {
		if _, err := os.Stat(filepath.Join(dir, id)); err != nil {
			t.Fatalf("pictures of %s were removed: its row is there", id)
		}
	}

	run()
	if n := countAgentCalls(ag, "webmail.branding.apply"); n != 1 {
		t.Fatalf("an unchanged branding was sent again (%d calls)", n)
	}

	repo.rows[1].Applies = true // the owner's package got the switch
	run()
	if n := countAgentCalls(ag, "webmail.branding.apply"); n != 1 {
		t.Fatalf("a change was sent %d times within webmailBrandingMinInterval of the last send; each restarts webmail", n)
	}
	r.webmailBrandingSent.Add(-int64(webmailBrandingMinInterval))
	run()
	if n := countAgentCalls(ag, "webmail.branding.apply"); n != 2 {
		t.Fatalf("a change was not sent once the interval passed (%d calls)", n)
	}
}

// brandingFixture is a reconciler with one domain whose branding applies,
// and a recorder for the retries it schedules.
func brandingFixture(t *testing.T) (*Reconciler, *fakeAgent, *fakeWebmailBrandingRepo, *[]time.Duration, *[]func()) {
	t.Helper()
	r, ag, _, _ := frontedVhostFixture(t, selfSignedCertPath, selfSignedKeyPath, cfEdgeAddrs, true)
	r.webmailBrandingDir = t.TempDir()
	repo := &fakeWebmailBrandingRepo{rows: []repository.WebmailBrandingRow{
		{DomainWebmailBranding: models.DomainWebmailBranding{DomainID: "01HZZZZZZZZZZZZZZZZZZZZZZZ", AppName: "A Mail"}, DomainName: "a.com", Applies: true},
	}}
	r.WithWebmailBranding(repo)
	var waits []time.Duration
	var fires []func()
	r.webmailBrandingAfterFunc = func(d time.Duration, f func()) {
		waits = append(waits, d)
		fires = append(fires, f)
	}
	return r, ag, repo, &waits, &fires
}

func brandingQueued(r *Reconciler) bool {
	r.dirtyMu.Lock()
	defer r.dirtyMu.Unlock()
	_, ok := r.dirty[ResourceKey{Kind: KindWebmailBranding}]
	return ok
}

// GH #2502: a save sends the branding at once, out of band, instead of on the
// next pass, and says webmail shows it now.
func TestWebmailBrandingSoon_SendsAtOnce(t *testing.T) {
	r, ag, _, _, _ := brandingFixture(t)

	at := r.WebmailBrandingSoon()
	if d := time.Until(at); d > time.Second || d < -time.Second {
		t.Errorf("webmail shows it at %v, want now", at)
	}
	if !brandingQueued(r) {
		t.Fatal("the branding was not queued for the reconcile loop")
	}
	if !r.drainOne(context.Background()) {
		t.Fatal("the loop found nothing to do")
	}
	if n := countAgentCalls(ag, "webmail.branding.apply"); n != 1 {
		t.Fatalf("webmail.branding.apply called %d times, want 1", n)
	}
}

// A save within webmailBrandingMinInterval of the last send is held back, says
// when it shows, and goes out then: one retry, at the end of the interval.
func TestWebmailBrandingSoon_HeldBackChangeGoesOutWhenTheIntervalEnds(t *testing.T) {
	r, ag, repo, waits, fires := brandingFixture(t)
	r.WebmailBrandingSoon()
	r.drainOne(context.Background())

	repo.rows[0].AppName = "A Mail 2"
	at := r.WebmailBrandingSoon()
	if d := time.Until(at); d < webmailBrandingMinInterval-time.Minute || d > webmailBrandingMinInterval {
		t.Errorf("webmail shows it in %v, want about %v", d, webmailBrandingMinInterval)
	}
	r.drainOne(context.Background())
	if n := countAgentCalls(ag, "webmail.branding.apply"); n != 1 {
		t.Fatalf("a change was sent within the interval (%d calls); each restarts webmail", n)
	}
	if len(*waits) != 1 {
		t.Fatalf("%d retries scheduled, want 1", len(*waits))
	}
	if d := (*waits)[0]; d < time.Until(at) || d > time.Until(at)+2*time.Second {
		t.Errorf("the retry waits %v, want just past %v", d, time.Until(at))
	}

	// Another save in the same interval: still one retry.
	repo.rows[0].AppName = "A Mail 3"
	r.WebmailBrandingSoon()
	r.drainOne(context.Background())
	if len(*waits) != 1 {
		t.Fatalf("%d retries scheduled for one interval, want 1", len(*waits))
	}

	// The interval passes and the retry fires: the change goes out.
	r.webmailBrandingSent.Add(-int64(webmailBrandingMinInterval))
	(*fires)[0]()
	if !brandingQueued(r) {
		t.Fatal("the retry did not queue the branding")
	}
	r.drainOne(context.Background())
	if n := countAgentCalls(ag, "webmail.branding.apply"); n != 2 {
		t.Fatalf("the held-back change was not sent when the interval ended (%d calls)", n)
	}
}

// A pass inside the interval with nothing new schedules no retry.
func TestWebmailBranding_NoChangeNoRetry(t *testing.T) {
	r, _, _, waits, _ := brandingFixture(t)
	r.WebmailBrandingSoon()
	r.drainOne(context.Background())
	r.WebmailBrandingSoon()
	r.drainOne(context.Background())
	if len(*waits) != 0 {
		t.Fatalf("a retry was scheduled with nothing to send (%v)", *waits)
	}
}

// A DR standby serves nothing: a queued branding sends nothing either.
func TestWebmailBranding_StandbySendsNothing(t *testing.T) {
	r, ag := buildGateReconciler(t, models.ServerRoleStandby)
	r.WithWebmailBranding(&fakeWebmailBrandingRepo{rows: []repository.WebmailBrandingRow{
		{DomainWebmailBranding: models.DomainWebmailBranding{DomainID: "01HZZZZZZZZZZZZZZZZZZZZZZZ", AppName: "A Mail"}, DomainName: "a.com", Applies: true},
	}})
	r.webmailBrandingDir = t.TempDir()
	r.WebmailBrandingSoon()
	r.drainOne(context.Background())
	if n := countAgentCalls(ag, "webmail.branding.apply"); n != 0 {
		t.Fatalf("a DR standby sent webmail its branding (%d calls)", n)
	}
}

// brandingRows is n rows of one owner with a lot of branding each (about 1.7
// KiB per entry once rendered), for the domains <prefix>0.com … .
func brandingRows(owner, prefix string, n int) []repository.WebmailBrandingRow {
	link := "https://customer.example/" + strings.Repeat("p", 480)
	var rows []repository.WebmailBrandingRow
	for i := 0; i < n; i++ {
		rows = append(rows, repository.WebmailBrandingRow{
			DomainWebmailBranding: models.DomainWebmailBranding{
				DomainID: fmt.Sprintf("%s-%d", prefix, i), AppName: "A Mail", CompanyName: strings.Repeat("c", 128),
				WebsiteURL: link, PrivacyURL: link, ImprintURL: link,
			},
			DomainName: fmt.Sprintf("%s%d.com", prefix, i), UserID: owner, Applies: true,
		})
	}
	return rows
}

type brandingNotices struct {
	mu   sync.Mutex
	sent []notifications.Envelope
}

func (b *brandingNotices) publish(_ context.Context, e notifications.Envelope) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sent = append(b.sent, e)
	return nil
}

// count is the notices sent so far to userID ("" is the administrator).
func (b *brandingNotices) count(userID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, e := range b.sent {
		if e.EventKind == webmailBrandingNoticeKind && e.UserID == userID {
			n++
		}
	}
	return n
}

func sentBrandingHosts(t *testing.T, ag *fakeAgent) map[string]bool {
	t.Helper()
	ag.mu.Lock()
	defer ag.mu.Unlock()
	var last []webmailbranding.AgentDomain
	for _, c := range ag.calls {
		if c.method == "webmail.branding.apply" {
			last = c.params.(map[string]any)["domains"].([]webmailbranding.AgentDomain)
		}
	}
	out := map[string]bool{}
	for _, d := range last {
		out[d.Host] = true
	}
	return out
}

type brandingPass struct {
	r *Reconciler
}

func (p brandingPass) run() {
	ctx, rr := ensureRun(context.Background(), RunNormal)
	p.r.reconcileWebmailBranding(ctx)
	rr.finish()
}

// runAfterInterval is a pass once the least time between sends has passed.
func (p brandingPass) runAfterInterval() {
	p.r.webmailBrandingSent.Add(-int64(webmailBrandingMinInterval))
	p.run()
}

// Webmail's environment has room for only so much branding. When the
// entries are over it, one account's entries are left out whole, the largest
// account first, and everyone else's branding, changes included, still goes
// out. That account's owner and the administrator are told once each, and
// passes that change nothing tell no one again.
func TestReconcileWebmailBranding_OversizeAccountLeftOutOthersSent(t *testing.T) {
	r, ag, repo, _, _ := brandingFixture(t)
	notes := &brandingNotices{}
	r.webmailBrandingPublish = notes.publish
	// 90 entries of ~1.7 KiB are over the budget by themselves.
	repo.rows = append(brandingRows("big-owner", "big", 90), repository.WebmailBrandingRow{
		DomainWebmailBranding: models.DomainWebmailBranding{DomainID: "small-1", AppName: "B Mail"},
		DomainName:            "small.com", UserID: "small-owner", Applies: true,
	})
	pass := brandingPass{r}

	pass.run()
	hosts := sentBrandingHosts(t, ag)
	if len(hosts) != 1 || !hosts["mail.small.com"] {
		t.Fatalf("sent %d hosts %v, want only mail.small.com", len(hosts), hosts)
	}
	if notes.count("big-owner") != 1 || notes.count("") != 1 || notes.count("small-owner") != 0 || len(notes.sent) != 2 {
		t.Fatalf("notices = %+v, want one to the dropped account's owner and one to the administrator", notes.sent)
	}
	for _, e := range notes.sent {
		for _, banned := range []string{"big-owner", "small-owner", "big0.com"} {
			if strings.Contains(e.Title+e.Body, banned) {
				t.Fatalf("notice %q names %q", e.Title+" / "+e.Body, banned)
			}
		}
	}

	// The account that fits changes its branding: that goes out.
	repo.rows[len(repo.rows)-1].AppName = "B Mail 2"
	pass.runAfterInterval()
	if n := countAgentCalls(ag, "webmail.branding.apply"); n != 2 {
		t.Fatalf("the other account's change was not sent (%d calls)", n)
	}
	// A pass with nothing changed sends nothing and tells no one again.
	pass.runAfterInterval()
	pass.runAfterInterval()
	if n := countAgentCalls(ag, "webmail.branding.apply"); n != 2 {
		t.Fatalf("an unchanged pass sent again (%d calls)", n)
	}
	if notes.count("big-owner") != 1 || notes.count("") != 1 || len(notes.sent) != 2 {
		t.Fatalf("notices repeated: %+v", notes.sent)
	}
}

// What is left out is worked out on every pass, nothing is remembered: an
// account that shrinks under the budget is sent again and its notices are
// cleared (the administrator's too once nothing is left out); if it grows
// again, it is left out and told again.
func TestReconcileWebmailBranding_DroppedAccountReturnsWhenItFits(t *testing.T) {
	r, ag, repo, _, _ := brandingFixture(t)
	notes := &brandingNotices{}
	r.webmailBrandingPublish = notes.publish
	small := repository.WebmailBrandingRow{
		DomainWebmailBranding: models.DomainWebmailBranding{DomainID: "small-1", AppName: "B Mail"},
		DomainName:            "small.com", UserID: "small-owner", Applies: true,
	}
	big := brandingRows("big-owner", "big", 90)
	repo.rows = append(append([]repository.WebmailBrandingRow{}, big...), small)
	pass := brandingPass{r}

	pass.run()
	if hosts := sentBrandingHosts(t, ag); len(hosts) != 1 {
		t.Fatalf("first pass sent %v, want only the small account", hosts)
	}
	if !r.webmailBrandingNoticed["user:big-owner"] || !r.webmailBrandingNoticed["admin"] {
		t.Fatalf("notice state = %v", r.webmailBrandingNoticed)
	}

	// The owner removes most of it: 10 entries fit next to the small one.
	repo.rows = append(append([]repository.WebmailBrandingRow{}, big[:10]...), small)
	pass.runAfterInterval()
	hosts := sentBrandingHosts(t, ag)
	if len(hosts) != 11 || !hosts["mail.big0.com"] || !hosts["mail.small.com"] {
		t.Fatalf("after shrinking, sent %d hosts, want the 10 entries back and the small one", len(hosts))
	}
	if len(r.webmailBrandingNoticed) != 0 {
		t.Fatalf("notices not cleared once everything fits: %v", r.webmailBrandingNoticed)
	}
	if len(notes.sent) != 2 {
		t.Fatalf("clearing sent notices: %+v", notes.sent)
	}

	// It grows again: left out again, told again.
	repo.rows = append(append([]repository.WebmailBrandingRow{}, big...), small)
	pass.runAfterInterval()
	if hosts := sentBrandingHosts(t, ag); len(hosts) != 1 || !hosts["mail.small.com"] {
		t.Fatalf("after growing, sent %v", hosts)
	}
	if notes.count("big-owner") != 2 || notes.count("") != 2 {
		t.Fatalf("notices = %+v, want the owner and the administrator told again", notes.sent)
	}
}

// When the agent refuses the branding as too large although the panel
// thought it fit (an older agent, another budget), the administrator is told
// once, however often the send is tried, and the notice is cleared when a
// send is taken again.
func TestReconcileWebmailBranding_AgentRefusalNoticedOnce(t *testing.T) {
	r, ag, _, _, _ := brandingFixture(t)
	notes := &brandingNotices{}
	r.webmailBrandingPublish = notes.publish
	ag.set(func(f *fakeAgent) {
		f.errByMethod = map[string]error{"webmail.branding.apply": &agentwire.AgentError{
			Code: agentwire.CodeFailedPrecondition, Message: "webmail branding is too large"}}
	})
	pass := brandingPass{r}
	for i := 0; i < 3; i++ {
		pass.runAfterInterval()
	}
	if notes.count("") != 1 || len(notes.sent) != 1 {
		t.Fatalf("notices = %+v, want one to the administrator", notes.sent)
	}
	ag.set(func(f *fakeAgent) { f.errByMethod = nil })
	for i := 0; i < 5 && len(r.webmailBrandingNoticed) != 0; i++ {
		pass.runAfterInterval()
	}
	if len(r.webmailBrandingNoticed) != 0 {
		t.Fatalf("the notice stayed after a send was taken: %v", r.webmailBrandingNoticed)
	}
}

// mailHostsFixture is brandingFixture with webmail on, a panel hostname and
// two domains besides the ones a case adds.
func mailHostsFixture(t *testing.T) (*Reconciler, *fakeAgent, *fakeDomainRepo, *models.ServerSettings) {
	t.Helper()
	r, ag, _, _, _ := brandingFixture(t)
	s := r.serverSettings.(*fakeServerSettingsRepo).settings
	s.WebmailEnabled, s.Hostname = true, "panel.example"
	dr := newFakeDomainRepo()
	for _, name := range []string{"b.example", "A.example"} {
		dr.domains[name] = webmailDomain(name)
	}
	r.domains = dr
	return r, ag, dr, s
}

func webmailDomain(name string) *models.Domain {
	return &models.Domain{ID: name, Name: name, UserID: "u1", OwnershipState: verifiedOwnership, EmailEnabled: true, WebmailEnabled: true}
}

func sentMailHosts(t *testing.T, ag *fakeAgent) []string {
	t.Helper()
	ag.mu.Lock()
	defer ag.mu.Unlock()
	for i := len(ag.calls) - 1; i >= 0; i-- {
		if ag.calls[i].method == "webmail.branding.apply" {
			return ag.calls[i].params.(map[string]any)["mail_hosts"].([]string)
		}
	}
	t.Fatal("webmail.branding.apply was not called")
	return nil
}

// The agent gets the webmail address of every domain whose mail vhost serves
// webmail, and of no other.
func TestReconcileWebmailBranding_SendsTheWebmailHosts(t *testing.T) {
	r, ag, dr, s := mailHostsFixture(t)
	pkg := "off"
	r.users.(*fakeUserRepo).users["u2"] = &models.User{ID: "u2", PackageID: &pkg}
	r.packages = &webmailGatePkgRepo{pkgs: []models.HostingPackage{{ID: pkg, WebmailEnabled: false}}}
	for name, change := range map[string]func(d *models.Domain){
		"no-mail.example":    func(d *models.Domain) { d.EmailEnabled = false },
		"no-webmail.example": func(d *models.Domain) { d.WebmailEnabled = false },
		"unproven.example": func(d *models.Domain) {
			d.OwnershipState = models.OwnershipState{OwnershipStatus: models.OwnershipPending}
		},
		"package.example":    func(d *models.Domain) { d.UserID = "u2" },
		"old_import.example": func(*models.Domain) {}, // the agent would refuse the whole call
	} {
		dr.domains[name] = webmailDomain(name)
		change(dr.domains[name])
	}
	pass := brandingPass{r}
	pass.run()
	if got, want := sentMailHosts(t, ag), []string{"mail.a.example", "mail.b.example"}; !slices.Equal(got, want) {
		t.Fatalf("mail_hosts = %v, want %v", got, want)
	}

	s.WebmailEnabled = false
	pass.runAfterInterval()
	if got := sentMailHosts(t, ag); len(got) != 0 {
		t.Fatalf("webmail off server-wide: mail_hosts = %v, want none", got)
	}
}

// A domain added or removed, or another mail hostname, sends the branding
// again; a pass with nothing changed doesn't, and neither does a failed
// lookup, which would take hosts out or put them in for one pass.
func TestReconcileWebmailBranding_MailHostChangesAreSent(t *testing.T) {
	r, ag, dr, s := mailHostsFixture(t)
	pass := brandingPass{r}
	sends := func(what string, want int) {
		t.Helper()
		before := countAgentCalls(ag, "webmail.branding.apply")
		pass.runAfterInterval()
		if n := countAgentCalls(ag, "webmail.branding.apply") - before; n != want {
			t.Errorf("%s: sent %d times, want %d", what, n, want)
		}
	}
	sends("first pass", 1)
	sends("nothing changed", 0)
	dr.domains["c.example"] = webmailDomain("c.example")
	sends("domain added", 1)
	delete(dr.domains, "c.example")
	sends("domain removed", 1)
	moved := "mx.example.net"
	s.MailHostname = &moved
	sends("mail hostname changed", 1)
	sends("nothing changed again", 0)
	r.packages = &webmailGatePkgRepo{listErr: errors.New("db gone")}
	dr.domains["d.example"] = webmailDomain("d.example")
	sends("failed lookup", 0)
}
