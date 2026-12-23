package commands

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// sameOwnerSeams fakes the link lookup (via fakeLinks), the tenant uid (1000),
// the resolved real path and the owner of that folder. Not for parallel tests.
func sameOwnerSeams(t *testing.T, links map[string]fakeLink, real string, realUID uint32) {
	t.Helper()
	sameOwnerSeamsOwners(t, links, real, map[string]uint32{"": realUID})
}

// owners maps a folder to its uid; "" is the default for any other folder.
func sameOwnerSeamsOwners(t *testing.T, links map[string]fakeLink, real string, owners map[string]uint32) {
	t.Helper()
	fakeLinks(t, links)
	oe, oo, ot := docrootEvalSymlinks, docrootDirOwner, docrootTenantUID
	docrootEvalSymlinks = func(string) (string, error) { return real, nil }
	docrootDirOwner = func(p string) (uint32, bool, error) {
		if u, ok := owners[p]; ok {
			return u, true, nil
		}
		return owners[""], true, nil
	}
	docrootTenantUID = func(string) (uint32, error) { return 1000, nil }
	t.Cleanup(func() { docrootEvalSymlinks, docrootDirOwner, docrootTenantUID = oe, oo, ot })
}

const sodDoc = "/home/u/public_html"

func TestResolveDocroot(t *testing.T) {
	cases := []struct {
		name    string
		links   map[string]fakeLink
		real    string
		realUID uint32
		want    string
		wantErr string
	}{
		{"no link", nil, "", 0, sodDoc, ""},
		{"same-owner link into the home", map[string]fakeLink{sodDoc: {1000, "/home/u/app/public", 1000, nil}},
			"/home/u/app/public", 1000, "/home/u/app/public", ""},
		{"link owned by another uid", map[string]fakeLink{sodDoc: {1001, "/home/u/app/public", 1000, nil}},
			"/home/u/app/public", 1000, "",
			`docroot "/home/u/public_html" is a link nginx will not serve through (owner uid 1001, target "/home/u/app/public" owned by uid 1000): replace it with a folder or a link the account owns`},
		{"target owned by another uid", map[string]fakeLink{sodDoc: {1000, "/home/u/app/public", 1001, nil}},
			"/home/u/app/public", 1001, "",
			`docroot "/home/u/public_html" is a link nginx will not serve through (owner uid 1000, target "/home/u/app/public" owned by uid 1001): replace it with a folder or a link the account owns`},
		{"real folder owned by another uid", map[string]fakeLink{sodDoc: {1000, "/home/u/app/public", 1000, nil}},
			"/home/u/app/public", 0, "",
			`docroot "/home/u/public_html" points to "/home/u/app/public", outside the account's own folders ("/home/u/app/public" is owned by uid 0): replace it with a folder or a link to a folder the account owns`},
		{"target outside the home", map[string]fakeLink{sodDoc: {1000, "/tmp/site", 1000, nil}},
			"/tmp/site", 1000, "",
			`docroot "/home/u/public_html" points to "/tmp/site", outside the account's own folders ("/tmp/site" is owned by uid 1000): replace it with a folder or a link to a folder the account owns`},
		{"/home/u2 is not /home/u", map[string]fakeLink{sodDoc: {1000, "/home/u2/x", 1000, nil}},
			"/home/u2/x", 1000, "",
			`docroot "/home/u/public_html" points to "/home/u2/x", outside the account's own folders ("/home/u2/x" is owned by uid 1000): replace it with a folder or a link to a folder the account owns`},
		{"tenant folder under a root-owned parent", map[string]fakeLink{sodDoc: {1000, "/home/u/.jabali/public", 1000, nil}},
			"/home/u/.jabali/public", 1000, "",
			`docroot "/home/u/public_html" points to "/home/u/.jabali/public", outside the account's own folders ("/home/u/.jabali" is owned by uid 0): replace it with a folder or a link to a folder the account owns`},
		{"missing path", map[string]fakeLink{sodDoc: {1000, "", 0, os.ErrNotExist}}, "", 0, sodDoc, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			owners := map[string]uint32{"": c.realUID}
			if c.name == "tenant folder under a root-owned parent" {
				owners = map[string]uint32{"": 1000, "/home/u/.jabali": 0}
			}
			sameOwnerSeamsOwners(t, c.links, c.real, owners)
			got, err := resolveDocroot("u", sodDoc)
			if c.wantErr == "" {
				if err != nil || got != c.want {
					t.Fatalf("got %q, %v; want %q", got, err, c.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, c.wantErr)
			}
			if got != "" {
				t.Errorf("got path %q with an error", got)
			}
		})
	}
}

// A real dangling link: pathLinkInfo reports isLink=true together with the
// os.Stat error. fakeLinks cannot express that pair, so override it directly.
func TestResolveDocroot_DanglingLink(t *testing.T) {
	sameOwnerSeams(t, nil, "", 1000)
	old := pathLinkInfo
	pathLinkInfo = func(p string) (bool, uint32, string, uint32, error) {
		if p == sodDoc {
			return true, 1000, "", 0, os.ErrNotExist
		}
		return false, 1000, "", 0, nil
	}
	t.Cleanup(func() { pathLinkInfo = old })
	got, err := resolveDocroot("u", sodDoc)
	if err == nil || !strings.Contains(err.Error(), "is a link nginx will not serve through") {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if got != "" {
		t.Errorf("got path %q with an error", got)
	}
}

func runCreate(t *testing.T, user, doc string) error {
	t.Helper()
	params, _ := json.Marshal(domainCreateParams{Username: user, Domain: "example.test", DocRoot: doc, PHPVersion: "8.3"})
	_, err := domainCreateHandler(context.Background(), params)
	return err
}

// A refused link fails the create before anything is made or written.
func TestDomainCreateHandler_RefusedDocrootLink(t *testing.T) {
	sameOwnerSeams(t, map[string]fakeLink{sodDoc: {1001, "/home/u/x", 1000, nil}}, "/home/u/x", 1000)
	err := runCreate(t, "u", sodDoc)
	ae, ok := err.(*agentwire.AgentError)
	if !ok || ae.Code != agentwire.CodeInternal || !strings.Contains(ae.Message, "is a link nginx will not serve through") {
		t.Fatalf("err = %#v", err)
	}
	if strings.Contains(ae.Message, "mkdir failed") {
		t.Errorf("provisioning ran: %v", ae.Message)
	}
}

// An accepted link gets past the link check and reaches provisioning (which
// fails at the mkdir here only because the tenant home does not exist). The
// path it provisions is the one resolveDocroot returns, covered above.
func TestDomainCreateHandler_SameOwnerDocrootLinkReachesProvisioning(t *testing.T) {
	sameOwnerSeams(t, map[string]fakeLink{sodDoc: {1000, "/home/u/app/public", 1000, nil}}, "/home/u/app/public", 1000)
	err := runCreate(t, "u", sodDoc)
	if err == nil || !strings.Contains(err.Error(), "mkdir failed") || strings.Contains(err.Error(), "will not serve through") {
		t.Fatalf("err = %v, want the provisioning mkdir error", err)
	}
}

// The fd guard refuses a folder whose fstat owner is not the account, so the
// chown that follows never runs on it.
func TestRequireFdOwner(t *testing.T) {
	f, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := requireFdOwner(f, os.Getuid()); err != nil {
		t.Errorf("own folder refused: %v", err)
	}
	if err := requireFdOwner(f, os.Getuid()+1); err == nil {
		t.Error("folder of another uid accepted")
	}
}
