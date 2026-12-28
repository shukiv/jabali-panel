package reconciler

import "testing"

// `jabali update` installs the new agent, restarts it, then restarts the panel.
// The ledger is process-local, so the restarted panel sends every domain vhost
// and every mail vhost to the new agent once, whatever the fingerprints say:
// that is what carries a changed vhost template to existing hosts.
func TestRestart_ResendsEveryDomainAndMailVhost(t *testing.T) {
	r, ag := steadyStateFixture(t, true)
	tickCalls(t, r, ag)

	calls, _ := tickCalls(t, r, ag)
	if countOf(calls, "domain.create")+countOf(calls, "webmail.vhost_apply") != 0 {
		t.Fatal("an unchanged steady-state tick must not resend vhosts")
	}

	r.ledger = applyLedger{} // a new panel process
	calls, _ = tickCalls(t, r, ag)
	if len(indexesOf(calls, "domain.create", "domain", "example.com")) != 1 {
		t.Fatal("the first pass of a restarted panel must send the domain vhost")
	}
	if len(indexesOf(calls, "webmail.vhost_apply", "domain_name", "example.com")) != 1 {
		t.Fatal("the first pass of a restarted panel must send the mail vhost")
	}
}
