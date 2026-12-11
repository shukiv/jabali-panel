package eventsources

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// GH: 57 false service.down alarms fired during an AppArmor enforce-flip when
// `systemctl is-active` transiently returned EMPTY for every monitored unit.
// An empty (undeterminable) state must NOT be treated as an outage.
func TestServiceStateNotDown(t *testing.T) {
	notDown := []string{"", "active", "activating", "deactivating", "reloading"}
	for _, s := range notDown {
		if !serviceStateNotDown(s) {
			t.Errorf("state %q should be treated as not-down (skip), but was flagged as down", s)
		}
	}
	down := []string{"inactive", "failed", "not-found"}
	for _, s := range down {
		if serviceStateNotDown(s) {
			t.Errorf("state %q is a real outage signal and must not be skipped", s)
		}
	}
}

// TestEnabledStateSkips guards GH #726: a Custom install without mail/DNS/
// PostgreSQL leaves those units absent, so `systemctl is-enabled` returns
// "not-found". The monitor must SKIP them (not flood the inbox with
// service.down for modules the operator never installed), while still firing
// for a genuinely enabled unit that's down.
func TestEnabledStateSkips(t *testing.T) {
	// uninstalled / operator-off / transient-check-fail -> skip (no alert)
	for _, s := range []string{
		"", "not-found", "disabled", "static", "masked",
		"indirect", "alias", "linked-runtime", "transient",
	} {
		if !enabledStateSkips(s) {
			t.Errorf("enabledStateSkips(%q) = false, want true (uninstalled/disabled must not alert)", s)
		}
	}
	// genuinely enabled (should be running) -> DO fire on inactive
	for _, s := range []string{"enabled", "enabled-runtime", "generated"} {
		if enabledStateSkips(s) {
			t.Errorf("enabledStateSkips(%q) = true, want false (an enabled-but-down unit must alert)", s)
		}
	}
}

// serviceDownSettingsRepo serves one settings row (or an error) to the
// service_down pass; the embedded nil interface supplies the rest.
type serviceDownSettingsRepo struct {
	repository.ServerSettingsRepository
	s   *models.ServerSettings
	err error
}

func (f *serviceDownSettingsRepo) Get(context.Context) (*models.ServerSettings, error) {
	return f.s, f.err
}

// allFeaturesOn is a settings row with every module a monitored unit
// belongs to turned on.
func allFeaturesOn() *models.ServerSettings {
	return &models.ServerSettings{MailEnabled: true, WebmailEnabled: true, DNSEnabled: true}
}

// fakeSystemctl answers is-active from states (units not listed are active)
// and is-enabled with "enabled". It restores the probes and clears the
// per-unit state the pass keeps when the test ends.
func fakeSystemctl(t *testing.T, states map[string]string) {
	t.Helper()
	prevState, prevEnabled := unitState, unitEnabled
	t.Cleanup(func() {
		unitState, unitEnabled = prevState, prevEnabled
		resetServiceDownState()
	})
	resetServiceDownState()
	unitState = func(_ context.Context, unit string) (string, error) {
		if s, ok := states[unit]; ok {
			return s, nil
		}
		return "active", nil
	}
	unitEnabled = func(context.Context, string) (string, error) { return "enabled", nil }
}

func resetServiceDownState() {
	serviceDownInactiveSince = map[string]time.Time{}
	serviceDownAlerted = map[string]serviceDownAlert{}
}

// fires counts the service.down envelopes published for unit.
func fires(pub *capturingPublisher, unit string) int {
	pub.mu.Lock()
	defer pub.mu.Unlock()
	n := 0
	for _, e := range pub.envelopes {
		if strings.HasPrefix(e.Title, unit+" is ") {
			n++
		}
	}
	return n
}

// A failed unit whose feature an administrator turned off raises no
// service.down: turning webmail or DNS off left a crashed unit alerting every
// five minutes, and the unit was no longer on the Services page to clear.
// pdns-recursor is the host's own resolver and stays monitored with DNS off.
// Settings that can't be read keep the alert (fail open).
func TestServiceDownPass_SkipsUnitsOfFeaturesTurnedOff(t *testing.T) {
	cases := []struct {
		name     string
		unit     string
		settings *serviceDownSettingsRepo
		want     int
	}{
		{"webmail failed, mail off", "jabali-webmail.service",
			&serviceDownSettingsRepo{s: &models.ServerSettings{MailEnabled: false, WebmailEnabled: true, DNSEnabled: true}}, 0},
		{"webmail failed, webmail off", "jabali-webmail.service",
			&serviceDownSettingsRepo{s: &models.ServerSettings{MailEnabled: true, WebmailEnabled: false, DNSEnabled: true}}, 0},
		{"webmail failed, both on", "jabali-webmail.service",
			&serviceDownSettingsRepo{s: allFeaturesOn()}, 1},
		{"stalwart failed, mail off", "jabali-stalwart.service",
			&serviceDownSettingsRepo{s: &models.ServerSettings{MailEnabled: false, WebmailEnabled: true, DNSEnabled: true}}, 0},
		{"pdns failed, dns off", "pdns.service",
			&serviceDownSettingsRepo{s: &models.ServerSettings{MailEnabled: true, WebmailEnabled: true, DNSEnabled: false}}, 0},
		{"pdns-recursor failed, dns off", "pdns-recursor.service",
			&serviceDownSettingsRepo{s: &models.ServerSettings{MailEnabled: true, WebmailEnabled: true, DNSEnabled: false}}, 1},
		{"webmail failed, settings unreadable", "jabali-webmail.service",
			&serviceDownSettingsRepo{err: errors.New("db down")}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeSystemctl(t, map[string]string{tc.unit: "failed"})
			pub := &capturingPublisher{}
			d := Deps{
				Queue:          pub,
				Log:            slog.Default(),
				Now:            func() time.Time { return time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC) },
				ServerSettings: tc.settings,
			}
			serviceDownPass(context.Background(), d)
			if got := fires(pub, tc.unit); got != tc.want {
				t.Errorf("%s: %d service.down events, want %d", tc.unit, got, tc.want)
			}
			if got := pub.Count(); got != tc.want {
				t.Errorf("%d service.down events in all, want %d (only %s is down)", got, tc.want, tc.unit)
			}
		})
	}
}

// serviceDownClock runs one service_down pass per minute from t0, the way
// the ticker does, with the clock the pass reads set to that minute.
type serviceDownClock struct {
	d    Deps
	pub  *capturingPublisher
	t0   time.Time
	now  time.Time
	next int // the next minute to run
}

func newServiceDownClock() *serviceDownClock {
	c := &serviceDownClock{pub: &capturingPublisher{}}
	c.t0 = time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	c.d = Deps{
		Queue:          c.pub,
		Log:            slog.Default(),
		Now:            func() time.Time { return c.now },
		ServerSettings: &serviceDownSettingsRepo{s: allFeaturesOn()},
	}
	return c
}

// runTo runs the pass at every minute not run yet, up to and including m.
func (c *serviceDownClock) runTo(m int) {
	for ; c.next <= m; c.next++ {
		c.now = c.t0.Add(time.Duration(c.next) * time.Minute)
		serviceDownPass(context.Background(), c.d)
	}
}

// A unit that stays down is reminded about at growing intervals: at once,
// then 5 minutes later, then 30 minutes, 2 hours, and every 6 hours after
// that (t = 0, 5m, 35m, 2h35m, 8h35m, 14h35m, ...).
func TestServiceDownPass_RemindersBackOff(t *testing.T) {
	const unit = "jabali-webmail.service"
	fakeSystemctl(t, map[string]string{unit: "failed"})
	c := newServiceDownClock()
	checkpoints := []struct {
		minute int
		want   int
	}{
		{0, 1},
		{4, 1}, {5, 2},
		{34, 2}, {35, 3},
		{2*60 + 34, 3}, {2*60 + 35, 4},
		{7 * 60, 4},
		{8*60 + 34, 4}, {8*60 + 35, 5},
		{14*60 + 34, 5}, {14*60 + 35, 6},
	}
	for _, cp := range checkpoints {
		c.runTo(cp.minute)
		if got := fires(c.pub, unit); got != cp.want {
			t.Fatalf("after %v down: %d service.down events, want %d", time.Duration(cp.minute)*time.Minute, got, cp.want)
		}
	}
}

// The unit coming back up resets the schedule: its next failure alerts at
// once. A tick whose state can't be read (empty) is not "up" and resets
// nothing.
func TestServiceDownPass_RecoveryResetsBackoff(t *testing.T) {
	const unit = "jabali-stalwart.service"
	states := map[string]string{unit: "failed"}
	fakeSystemctl(t, states)
	c := newServiceDownClock()

	c.runTo(0)
	states[unit] = "active"
	c.runTo(1)
	states[unit] = "failed"
	c.runTo(2)
	if got := fires(c.pub, unit); got != 2 {
		t.Fatalf("failed again 1m after recovering: %d events, want 2 (at once)", got)
	}
	states[unit] = ""
	c.runTo(3)
	states[unit] = "failed"
	c.runTo(4)
	if got := fires(c.pub, unit); got != 2 {
		t.Fatalf("an unreadable state reset the reminders: %d events, want 2", got)
	}
}

// An enabled unit that stays inactive keeps the restart grace: no alert until
// it has been inactive for two minutes, then the same growing reminders.
func TestServiceDownPass_InactiveGraceThenBackoff(t *testing.T) {
	const unit = "mariadb.service"
	fakeSystemctl(t, map[string]string{unit: "inactive"})
	c := newServiceDownClock()
	checkpoints := []struct {
		minute int
		want   int
	}{
		{1, 0}, {2, 1}, {6, 1}, {7, 2}, {36, 2}, {37, 3},
	}
	for _, cp := range checkpoints {
		c.runTo(cp.minute)
		if got := fires(c.pub, unit); got != cp.want {
			t.Fatalf("inactive for %v: %d service.down events, want %d", time.Duration(cp.minute)*time.Minute, got, cp.want)
		}
	}
}
