package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestMailDomainPurge_ForeignAliases(t *testing.T) {
	for _, tc := range []struct {
		name         string
		aliasDomains []string
		removeDomain bool
		refuse       bool
		noProgress   bool
		wantPatches  []string
		wantAliases  []string
		wantError    []string
	}{
		{
			name: "only the alias on the removed domain", aliasDomains: []string{"other", "target"},
			removeDomain: true, wantPatches: []string{"aliases/1"}, wantAliases: []string{"other"},
		},
		{
			name: "renumbered aliases are read again", aliasDomains: []string{"target", "target"},
			removeDomain: true, wantPatches: []string{"aliases/0", "aliases/0"},
		},
		{
			name: "refused alias patch", aliasDomains: []string{"target"},
			removeDomain: true, refuse: true, wantPatches: []string{"aliases/0"}, wantAliases: []string{"target"},
			wantError: []string{"1 account with remaining foreign aliases (postmaster-id)", "registry domain kept", "objectIsLinked", "Account postmaster-id"},
		},
		{
			name: "acknowledged patch without progress", aliasDomains: []string{"target"},
			removeDomain: true, noProgress: true, wantPatches: []string{"aliases/0"}, wantAliases: []string{"target"},
			wantError: []string{"1 account with remaining foreign aliases (postmaster-id)"},
		},
		{
			name: "mail only", aliasDomains: []string{"target"}, wantAliases: []string{"target"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPurgeAliasFixture(tc.aliasDomains...)
			f.refuse, f.noProgress = tc.refuse, tc.noProgress
			wireDKIMDir(t)
			wireJMAP(t, newJMAPServer(t, f.routes(t)))
			params, _ := json.Marshal(mailDomainPurgeParams{Domain: "example.com", RemoveDomain: tc.removeDomain})
			_, err := mailDomainPurgeHandler(context.Background(), params)
			requireAliasPurgeOutcome(t, err, tc.wantError)
			if !slices.Equal(f.patches, tc.wantPatches) || !slices.Equal(f.aliasDomains(), tc.wantAliases) {
				t.Errorf("patches = %v, remaining alias domains = %v, want %v and %v", f.patches, f.aliasDomains(), tc.wantPatches, tc.wantAliases)
			}
			wantDestroyed := tc.removeDomain && len(tc.wantError) == 0
			if f.destroyed["target"] != wantDestroyed {
				t.Errorf("domain destroyed = %v, want %v", f.destroyed["target"], wantDestroyed)
			}
			if !tc.removeDomain && f.aliasReads != 0 {
				t.Errorf("mail-only purge read aliases %d times", f.aliasReads)
			}
		})
	}
}

func TestMailDomainPurge_ReportsDomainDestroyLinks(t *testing.T) {
	f := newPurgeAliasFixture()
	f.keepDomain = true
	wireDKIMDir(t)
	wireJMAP(t, newJMAPServer(t, f.routes(t)))

	_, err := mailDomainPurgeHandler(context.Background(), json.RawMessage(`{"domain":"example.com","remove_domain":true}`))
	requireAliasPurgeOutcome(t, err, []string{"registry domain kept", "objectIsLinked", "SystemSettings settings-id"})
}

func TestMailDomainPurge_ReportsAliasLostAfterConcurrentShift(t *testing.T) {
	f := newPurgeAliasFixture("other", "target", "live")
	f.shiftBeforePatch = true
	var log bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(original) })
	wireDKIMDir(t)
	wireJMAP(t, newJMAPServer(t, f.routes(t)))

	_, err := mailDomainPurgeHandler(context.Background(), json.RawMessage(`{"domain":"example.com","remove_domain":true}`))
	requireAliasPurgeOutcome(t, err, []string{
		"account postmaster-id", "unexpected aliases missing after patch", "alias2@live.example",
	})
	for _, want := range []string{`"level":"ERROR"`, `"account":"postmaster-id"`, "alias2@live.example"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("log %q does not contain %q", log.String(), want)
		}
	}
	if !slices.Equal(f.patches, []string{"aliases/1"}) || !slices.Equal(f.aliasDomains(), []string{"target"}) {
		t.Errorf("patches = %v, remaining aliases = %v", f.patches, f.aliasDomains())
	}
}

func TestMailDomainPurge_ConcurrentForeignAliasCleanup(t *testing.T) {
	f := newPurgeAliasFixture("target", "second", "live")
	wireDKIMDir(t)
	wireJMAP(t, newJMAPServer(t, f.routes(t)))

	start := make(chan struct{})
	result := make(chan error, 2)
	for _, domain := range []string{"example.com", "second.example"} {
		go func() {
			<-start
			params, _ := json.Marshal(mailDomainPurgeParams{Domain: domain, RemoveDomain: true})
			_, err := mailDomainPurgeHandler(context.Background(), params)
			result <- err
		}()
	}
	close(start)
	for range 2 {
		if err := <-result; err != nil {
			t.Errorf("concurrent purge: %v", err)
		}
	}
	if !slices.Equal(f.aliasDomains(), []string{"live"}) || !f.destroyed["target"] || !f.destroyed["second"] {
		t.Errorf("remaining aliases = %v, destroyed domains = %v", f.aliasDomains(), f.destroyed)
	}
}

func TestMailDomainPurge_ReportsUnreadableForeignAliasInventory(t *testing.T) {
	f := newPurgeAliasFixture()
	f.unreadable = "unrelated-id"
	wireDKIMDir(t)
	wireJMAP(t, newJMAPServer(t, f.routes(t)))

	_, err := mailDomainPurgeHandler(context.Background(), json.RawMessage(`{"domain":"example.com","remove_domain":true}`))
	requireAliasPurgeOutcome(t, err, []string{"could not check 1 account for foreign aliases"})
	if !f.destroyed["target"] {
		t.Fatal("domain destroy should still be attempted")
	}
}

func requireAliasPurgeOutcome(t *testing.T, err error, want []string) {
	t.Helper()
	if len(want) == 0 {
		if err != nil {
			t.Errorf("purge: %v", err)
		}
		return
	}
	if err == nil {
		t.Fatalf("purge succeeded, want error containing %v", want)
	}
	for _, part := range want {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("purge error %q does not contain %q", err, part)
		}
	}
}

type purgeAliasFixture struct {
	unreadable       string
	mu               sync.Mutex
	aliases          []map[string]string
	patches          []string
	aliasReads       int
	lastAliasGet     bool
	refuse           bool
	noProgress       bool
	keepDomain       bool
	shiftBeforePatch bool
	destroyed        map[string]bool
}

func newPurgeAliasFixture(domains ...string) *purgeAliasFixture {
	f := &purgeAliasFixture{destroyed: make(map[string]bool)}
	for i, domain := range domains {
		f.aliases = append(f.aliases, map[string]string{"name": "alias" + strconv.Itoa(i), "domainId": domain})
	}
	return f
}

func (f *purgeAliasFixture) aliasDomains() []string {
	var domains []string
	for _, alias := range f.aliases {
		domains = append(domains, alias["domainId"])
	}
	return domains
}

func (f *purgeAliasFixture) routes(t *testing.T) map[string]jmapHandler {
	const accountID = "postmaster-id"
	return map[string]jmapHandler{
		"x:Domain/query": func(raw json.RawMessage) (any, *jmapFakeError) {
			var args struct {
				Filter map[string]string `json:"filter"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				t.Errorf("decode domain query: %v", err)
				return nil, &jmapFakeError{Type: "invalidArguments"}
			}
			names := map[string]string{"example.com": "target", "second.example": "second"}
			return jmapQueryResult{IDs: []string{names[args.Filter["name"]]}}, nil
		},
		"x:Domain/get": jmapHandlerReturning(jmapGetResult{List: []json.RawMessage{
			json.RawMessage(`{"id":"live","name":"live.example"}`),
		}}),
		"x:Account/query":     jmapHandlerReturning(jmapQueryResult{IDs: []string{accountID, "unrelated-id"}, Total: 2}),
		"x:MailingList/query": jmapHandlerReturning(jmapQueryResult{IDs: []string{}}),
		"x:DkimSignature/get": jmapHandlerReturning(jmapGetResult{List: []json.RawMessage{}}),
		"x:Account/get": func(raw json.RawMessage) (any, *jmapFakeError) {
			f.mu.Lock()
			defer f.mu.Unlock()
			var args struct {
				IDs        []string `json:"ids"`
				Properties []string `json:"properties"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				t.Errorf("decode get: %v", err)
				return nil, &jmapFakeError{Type: "invalidArguments"}
			}
			wantAliases := slices.Contains(args.Properties, "aliases")
			if wantAliases {
				f.aliasReads++
				if slices.Equal(args.IDs, []string{accountID}) {
					f.lastAliasGet = true
				}
			}
			got := jmapGetResult{}
			for _, id := range args.IDs {
				entry := map[string]any{"id": id, "domainId": "other"}
				if wantAliases && id != f.unreadable {
					aliases := map[string]map[string]string{}
					if id == accountID {
						for i, alias := range f.aliases {
							aliases[strconv.Itoa(i)] = alias
						}
					}
					entry["aliases"] = aliases
				}
				row, _ := json.Marshal(entry)
				got.List = append(got.List, row)
			}
			return got, nil
		},
		"x:Account/set": func(raw json.RawMessage) (any, *jmapFakeError) {
			f.mu.Lock()
			defer f.mu.Unlock()
			var args map[string]map[string]map[string]json.RawMessage
			if err := json.Unmarshal(raw, &args); err != nil || len(args) != 1 || len(args["update"]) != 1 || len(args["update"][accountID]) != 1 {
				t.Errorf("expected one alias patch on %s, got %s", accountID, raw)
				return nil, &jmapFakeError{Type: "invalidArguments"}
			}
			if !f.lastAliasGet {
				t.Error("patch must immediately follow a fresh get of the account")
			}
			f.lastAliasGet = false
			if f.shiftBeforePatch {
				f.shiftBeforePatch = false
				f.aliases = slices.Delete(f.aliases, 0, 1)
			}
			for path, value := range args["update"][accountID] {
				f.patches = append(f.patches, path)
				index, err := strconv.Atoi(strings.TrimPrefix(path, "aliases/"))
				if !strings.HasPrefix(path, "aliases/") || err != nil || index < 0 || index >= len(f.aliases) || string(value) != "null" {
					t.Errorf("invalid alias patch %s = %s for %v", path, value, f.aliases)
					return nil, &jmapFakeError{Type: "invalidArguments"}
				}
				if f.refuse || (f.noProgress && len(f.patches) > 1) {
					return jmapSetResult{NotUpdated: map[string]json.RawMessage{accountID: json.RawMessage(`{"type":"forbidden"}`)}}, nil
				}
				if !f.noProgress {
					f.aliases = slices.Delete(f.aliases, index, index+1)
				}
			}
			return jmapSetResult{Updated: map[string]json.RawMessage{accountID: json.RawMessage("null")}}, nil
		},
		"x:Domain/set": func(raw json.RawMessage) (any, *jmapFakeError) {
			f.mu.Lock()
			defer f.mu.Unlock()
			var args struct {
				Destroy []string `json:"destroy"`
			}
			if err := json.Unmarshal(raw, &args); err != nil || len(args.Destroy) != 1 {
				t.Errorf("expected one domain destroy, got %s", raw)
				return nil, &jmapFakeError{Type: "invalidArguments"}
			}
			domain := args.Destroy[0]
			var reason json.RawMessage
			switch {
			case f.keepDomain:
				reason = json.RawMessage(`{"type":"objectIsLinked","linkedObjects":[{"object":"SystemSettings","id":"settings-id"}]}`)
			case slices.Contains(f.aliasDomains(), domain):
				reason = json.RawMessage(`{"type":"objectIsLinked","linkedObjects":[{"object":"Account","id":"postmaster-id"}]}`)
			default:
				f.destroyed[domain] = true
				return jmapSetResult{Destroyed: []string{domain}}, nil
			}
			return jmapSetResult{NotDestroyed: map[string]json.RawMessage{domain: reason}}, nil
		},
	}
}
