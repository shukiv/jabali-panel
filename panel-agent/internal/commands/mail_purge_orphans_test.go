package commands

import (
	"context"
	"encoding/json"
	"errors"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"testing"
)

// Mailbox sharing: Mailbox/query and Mailbox/set are mail-capability methods.
// Without urn:ietf:params:jmap:mail in "using", Stalwart answers unknownMethod
// (verified on 0.16.15), so every share failed.
func TestMailboxShareSet_SendsMailCapability(t *testing.T) {
	f := newMGFake()
	owner := f.addAccount("alice@example.com", "User")
	target := f.addAccount("bob@example.com", "User")
	wireJMAP(t, f.server(t))

	if _, err := mailboxShareSetHandler(context.Background(), json.RawMessage(
		`{"owner_email":"alice@example.com","shares":{"bob@example.com":{"mayRead":true,"mayAdmin":true}}}`)); err != nil {
		t.Fatalf("share_set: %v", err)
	}
	sw := f.shares[owner+"/inbox-"+owner]
	rights, _ := sw[target].(map[string]any)
	if rights["mayReadItems"] != true || rights["mayShare"] != true {
		t.Fatalf("shareWith not written for %s: %#v", target, sw)
	}
}

// A Group account is linked by its members, so Stalwart refuses to destroy it
// (objectIsLinked) while a member still exists. The purge must retry it after
// the members are gone instead of leaving it behind.
func TestMailDomainPurge_DestroysGroupListedBeforeItsMembers(t *testing.T) {
	f := newMGFake()
	group := f.addAccount("team@example.com", "Group") // acct1: listed first
	member := f.addAccount("alice@example.com", "User")
	f.accounts[member].memberGroupIDs[group] = true
	wireJMAP(t, f.server(t))

	out, err := mailDomainPurgeHandler(context.Background(), json.RawMessage(`{"domain":"example.com"}`))
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if _, ok := f.accounts[group]; ok {
		t.Fatalf("group account survived the purge (objectIsLinked on the first pass)")
	}
	if _, ok := f.accounts[member]; ok {
		t.Fatalf("member account survived the purge")
	}
	if got := out.(mailDomainPurgeResult).Destroyed; got != 2 {
		t.Fatalf("destroyed = %d, want 2", got)
	}
}

// Deleting a domain (remove_domain) must also remove the Stalwart domain and
// the DKIM signatures that link to it — otherwise the domain survives with the
// old owner's settings (catch-all, DKIM key) for whoever adds it next.
func TestMailDomainPurge_RemoveDomainDestroysDkimAndDomain(t *testing.T) {
	f := newMGFake()
	f.domains["other.com"] = "dom2"
	f.addAccount("alice@example.com", "User")
	f.addList("sales@example.com", "alice@example.com")
	f.dkim["sig1"] = "dom1"
	f.dkim["sig2"] = "dom1"
	f.dkim["sig3"] = "dom2"
	wireJMAP(t, f.server(t))

	out, err := mailDomainPurgeHandler(context.Background(), json.RawMessage(`{"domain":"example.com","remove_domain":true}`))
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if _, ok := f.domains["example.com"]; ok {
		t.Fatalf("Stalwart domain survived a domain removal")
	}
	if _, ok := f.dkim["sig1"]; ok {
		t.Fatalf("DKIM signature of the removed domain survived")
	}
	if _, ok := f.dkim["sig3"]; !ok {
		t.Fatalf("DKIM signature of another domain was removed")
	}
	if _, ok := f.domains["other.com"]; !ok {
		t.Fatalf("another domain was removed")
	}
	res := out.(mailDomainPurgeResult)
	if !res.DomainRemoved || res.DestroyedDkim != 2 {
		t.Fatalf("result = %+v, want domain_removed and 2 DKIM signatures", res)
	}
}

// A mail-only purge (no remove_domain) keeps the Stalwart domain and its DKIM
// signatures: re-enabling mail reuses them (domain.email_disable design).
func TestMailDomainPurge_KeepsDomainWithoutRemoveFlag(t *testing.T) {
	f := newMGFake()
	account := f.addAccount("alice@example.com", "User")
	list := f.addList("sales@example.com", "alice@example.com")
	f.dkim["sig1"] = "dom1"
	wireJMAP(t, f.server(t))

	if _, err := mailDomainPurgeHandler(context.Background(), json.RawMessage(`{"domain":"example.com"}`)); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if f.accounts[account] != nil || f.lists[list] != nil {
		t.Fatal("mail-only purge left an account or mailing list")
	}
	if _, ok := f.domains["example.com"]; !ok {
		t.Fatalf("a mail-only purge removed the Stalwart domain")
	}
	if _, ok := f.dkim["sig1"]; !ok {
		t.Fatalf("a mail-only purge removed the DKIM signature")
	}
}

func TestMailDomainPurge_ReportsRemainingAccounts(t *testing.T) {
	for _, mode := range []struct {
		name         string
		removeDomain bool
		want         string
	}{
		{"remove domain", true, "purge incomplete: 1 account, 0 mailing lists, 0 DKIM signatures, registry domain kept (objectIsLinked)"},
		{"mail only", false, "purge incomplete: 1 account, 0 mailing lists"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			wireDKIMDir(t)
			f := newMGFake()
			f.domains["other.com"] = "dom2"
			group := f.addAccount("team@example.com", "Group")
			member := f.addAccount("bob@other.com", "User")
			f.accounts[member].memberGroupIDs[group] = true
			account := f.addAccount("alice@example.com", "User")
			list := f.addList("sales@example.com", "alice@example.com")
			wireJMAP(t, f.server(t))

			params, _ := json.Marshal(mailDomainPurgeParams{Domain: "example.com", RemoveDomain: mode.removeDomain})
			_, err := mailDomainPurgeHandler(context.Background(), params)
			if f.accounts[account] != nil || f.accounts[group] == nil || f.accounts[member] == nil {
				t.Fatal("only the unlinked account in the target domain should be removed")
			}
			if f.lists[list] != nil {
				t.Fatal("the mailing list should be removed")
			}
			requireIncompletePurge(t, err, mode.want)
		})
	}
}

func TestMailDomainPurge_ReportsUnreadableAccounts(t *testing.T) {
	for _, read := range []string{"malformed", "missing"} {
		t.Run(read, func(t *testing.T) {
			f := newMGFake()
			id := f.addAccount("alice@example.com", "User")
			if read == "malformed" {
				f.malformedAccount = id
			} else {
				f.unreadableAccount = id
			}
			other := f.addAccount("bob@example.com", "User")
			wireJMAP(t, f.server(t))

			_, err := mailDomainPurgeHandler(context.Background(), json.RawMessage(`{"domain":"example.com"}`))
			if f.accounts[other] != nil {
				t.Fatal("the readable account should be removed")
			}
			requireIncompletePurge(t, err, "purge incomplete: 1 account, 0 mailing lists")
		})
	}
}

func TestMailDomainPurge_ReportsRemainingMailingLists(t *testing.T) {
	for _, mode := range []struct {
		name         string
		removeDomain bool
		want         string
	}{
		{"remove domain", true, "purge incomplete: 0 accounts, 1 mailing list, 0 DKIM signatures, registry domain kept (objectIsLinked)"},
		{"mail only", false, "purge incomplete: 0 accounts, 1 mailing list"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			wireDKIMDir(t)
			f := newMGFake()
			f.refusedList = f.addList("sales@example.com", "alice@example.com")
			other := f.addList("news@example.com", "alice@example.com")
			wireJMAP(t, f.server(t))

			params, _ := json.Marshal(mailDomainPurgeParams{Domain: "example.com", RemoveDomain: mode.removeDomain})
			_, err := mailDomainPurgeHandler(context.Background(), params)
			if f.lists[other] != nil {
				t.Fatal("the second mailing list should be removed")
			}
			requireIncompletePurge(t, err, mode.want)
		})
	}
}

func requireIncompletePurge(t *testing.T, err error, want string) {
	t.Helper()
	var ae *agentwire.AgentError
	if !errors.As(err, &ae) || ae.Code != agentwire.CodeInternal || ae.Message != want {
		t.Fatalf("purge error = %v, want internal error with message %q", err, want)
	}
}
