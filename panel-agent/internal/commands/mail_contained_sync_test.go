package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

type fakeContainedStalwart struct {
	keys       map[string]*containedKeyRow
	events     []string
	reloadFail bool
	nextID     int
}

func newFakeContained() *fakeContainedStalwart {
	return &fakeContainedStalwart{
		keys: map[string]*containedKeyRow{},
	}
}

func (f *fakeContainedStalwart) addKey(ns, key string) {
	f.nextID++
	id := fmt.Sprintf("k%d", f.nextID)
	f.keys[id] = &containedKeyRow{ID: id, Namespace: ns, Key: key}
}

func (f *fakeContainedStalwart) keyNames(ns string) []string {
	var out []string
	for _, k := range f.keys {
		if k.Namespace == ns {
			out = append(out, k.Key)
		}
	}
	sort.Strings(out)
	return out
}

func (f *fakeContainedStalwart) routes() map[string]jmapHandler {
	return map[string]jmapHandler{
		"x:MemoryLookupKey/query": func(args json.RawMessage) (any, *jmapFakeError) {
			var p struct {
				Filter struct {
					Namespace string `json:"namespace"`
				} `json:"filter"`
			}
			_ = json.Unmarshal(args, &p)
			ids := []string{}
			for id, k := range f.keys {
				if strings.Contains(k.Namespace, p.Filter.Namespace) {
					ids = append(ids, id)
				}
			}
			return map[string]any{"ids": ids, "total": len(ids)}, nil
		},
		"x:MemoryLookupKey/get": func(args json.RawMessage) (any, *jmapFakeError) {
			var p struct {
				IDs []string `json:"ids"`
			}
			_ = json.Unmarshal(args, &p)
			list := []any{}
			for _, id := range p.IDs {
				list = append(list, *f.keys[id])
			}
			return map[string]any{"list": list}, nil
		},
		"x:MemoryLookupKey/set": func(args json.RawMessage) (any, *jmapFakeError) {
			var p struct {
				Create  map[string]containedKeyRow `json:"create"`
				Destroy []string                   `json:"destroy"`
			}
			_ = json.Unmarshal(args, &p)
			created := map[string]any{}
			for cid, k := range p.Create {
				f.addKey(k.Namespace, k.Key)
				f.events = append(f.events, "key+:"+k.Key)
				created[cid] = map[string]any{"id": "x"}
			}
			for _, id := range p.Destroy {
				f.events = append(f.events, "key-:"+f.keys[id].Key)
				delete(f.keys, id)
			}
			return map[string]any{"created": created, "destroyed": p.Destroy}, nil
		},
		"x:Action/set": func(args json.RawMessage) (any, *jmapFakeError) {
			if !strings.Contains(string(args), `"ReloadLookupStores"`) {
				return nil, &jmapFakeError{Type: "invalidArguments", Description: "unexpected action " + string(args)}
			}
			if f.reloadFail {
				return nil, &jmapFakeError{Type: "serverFail", Description: "reload failed"}
			}
			f.events = append(f.events, "reload")
			return map[string]any{"created": map[string]any{"reload": map[string]any{"id": "a"}}}, nil
		},
	}
}

func runContainedSync(t *testing.T, f *fakeContainedStalwart, domains ...string) (mailContainedSyncResponse, error) {
	t.Helper()
	wireJMAP(t, newJMAPServer(t, f.routes()))
	if domains == nil {
		domains = []string{}
	}
	params, _ := json.Marshal(map[string]any{"domains": domains})
	out, err := mailContainedSyncHandler(context.Background(), params)
	if err != nil {
		return mailContainedSyncResponse{}, err
	}
	return out.(mailContainedSyncResponse), nil
}

func resetContainedReload(t *testing.T) {
	t.Helper()
	containedReloadPending = false
	t.Cleanup(func() { containedReloadPending = false })
}

func TestMailContainedSync_CreatesKeys(t *testing.T) {
	resetContainedReload(t)
	f := newFakeContained()

	resp, err := runContainedSync(t, f, "Moved.Example", "other.example")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.keyNames(containedNamespace); strings.Join(got, ",") != "moved.example,other.example" {
		t.Errorf("keys = %v", got)
	}
	if resp.KeysAdded != 2 || resp.KeysRemoved != 0 || resp.Total != 2 {
		t.Errorf("resp = %+v", resp)
	}
}

func TestMailContainedSync_SteadyStateNoWrites(t *testing.T) {
	resetContainedReload(t)
	f := newFakeContained()
	f.addKey(containedNamespace, "kept.example")

	if _, err := runContainedSync(t, f, "kept.example"); err != nil {
		t.Fatal(err)
	}
	if len(f.events) != 0 {
		t.Errorf("steady state wrote: %v", f.events)
	}
}

func TestMailContainedSync_RemovesKeys(t *testing.T) {
	resetContainedReload(t)
	f := newFakeContained()
	f.addKey(containedNamespace, "old.example")
	f.addKey(containedNamespace, "stay.example")

	resp, err := runContainedSync(t, f, "stay.example")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.keyNames(containedNamespace); strings.Join(got, ",") != "stay.example" {
		t.Errorf("keys = %v", got)
	}
	if resp.KeysAdded != 0 || resp.KeysRemoved != 1 || resp.Total != 1 {
		t.Errorf("resp = %+v", resp)
	}
}

func TestMailContainedSync_EmptyListRemovesAll(t *testing.T) {
	resetContainedReload(t)
	f := newFakeContained()
	f.addKey(containedNamespace, "a.example")
	f.addKey(containedNamespace, "b.example")

	resp, err := runContainedSync(t, f)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.keyNames(containedNamespace)) != 0 {
		t.Errorf("keys left = %v", f.keyNames(containedNamespace))
	}
	if resp.KeysAdded != 0 || resp.KeysRemoved != 2 || resp.Total != 0 {
		t.Errorf("resp = %+v", resp)
	}
}

func TestMailContainedSync_OtherNamespaceNotTouched(t *testing.T) {
	resetContainedReload(t)
	f := newFakeContained()
	f.addKey(containedNamespace+"-old", "keep.example")
	f.addKey("jabali-mail-elsewhere", "other.example")
	f.addKey("spam-block", "gmail.com")

	if _, err := runContainedSync(t, f, "new.example"); err != nil {
		t.Fatal(err)
	}
	if got := f.keyNames(containedNamespace + "-old"); len(got) != 1 {
		t.Errorf("contained-old key was removed: %v", got)
	}
	if got := f.keyNames("jabali-mail-elsewhere"); len(got) != 1 {
		t.Errorf("mail-elsewhere key was removed: %v", got)
	}
	if got := f.keyNames("spam-block"); len(got) != 1 {
		t.Errorf("spam-block key was removed: %v", got)
	}
	if got := f.keyNames(containedNamespace); len(got) != 1 {
		t.Errorf("our key missing: %v", got)
	}
}

func TestMailContainedSync_FailedReloadRetried(t *testing.T) {
	resetContainedReload(t)
	f := newFakeContained()
	f.reloadFail = true

	if _, err := runContainedSync(t, f, "moved.example"); err == nil {
		t.Fatal("want an error when the reload fails")
	}
	if eventIndex(f.events, "reload") >= 0 {
		t.Fatal("reload must not have succeeded")
	}
	f.reloadFail = false
	f.events = nil
	if _, err := runContainedSync(t, f, "moved.example"); err != nil {
		t.Fatal(err)
	}
	if eventIndex(f.events, "reload") < 0 {
		t.Errorf("second call must reload: events %v", f.events)
	}
}

func TestMailContainedSync_RejectsBadInput(t *testing.T) {
	for _, params := range []string{
		``,
		`{"domains":["bad domain"]}`,
		`{"domains":["nodot"]}`,
		`{"domains":["a.example\n"]}`,
		`{"domains":["x'); drop"]}`,
		`{"domains":["dup.example","Dup.Example"]}`,
		`{"domains":[""]}`,
		`{"domains":["."]}`,
		`{"domains":["contained.example."]}`,
	} {
		_, err := mailContainedSyncHandler(context.Background(), json.RawMessage(params))
		requireAgentErrorCode(t, err, agentwire.CodeInvalidArgument)
	}
}

func TestMailContainedSync_RejectsExcessiveDomainCount(t *testing.T) {
	domains := make([]string, containedMaxDomains+1)
	for i := range domains {
		domains[i] = fmt.Sprintf("dom%d.example", i)
	}
	params, _ := json.Marshal(map[string]any{"domains": domains})
	_, err := mailContainedSyncHandler(context.Background(), params)
	requireAgentErrorCode(t, err, agentwire.CodeInvalidArgument)
}

func TestMailContainedSync_StalwartUnavailableIsError(t *testing.T) {
	resetContainedReload(t)
	origURL, origTok, origClient := stalwartAdminURLFunc, stalwartAdminTokenFunc, stalwartHTTPClientFunc
	stalwartAdminURLFunc = func() string { return "http://127.0.0.1:1" }
	stalwartAdminTokenFunc = func() (string, error) { return "t", nil }
	t.Cleanup(func() {
		stalwartAdminURLFunc, stalwartAdminTokenFunc, stalwartHTTPClientFunc = origURL, origTok, origClient
	})
	_, err := mailContainedSyncHandler(context.Background(), json.RawMessage(`{"domains":["moved.example"]}`))
	requireAgentErrorCode(t, err, agentwire.CodeUnavailable)
}
