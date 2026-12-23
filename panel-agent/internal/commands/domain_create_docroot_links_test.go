package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type fakeLink struct {
	uid       uint32
	target    string
	targetUID uint32
	err       error
}

// fakeLinks replaces pathLinkInfo with a map; a path not in it is a plain
// directory owned by uid 1000. The caller must not run in parallel: it swaps
// package state and the log output.
func fakeLinks(t *testing.T, links map[string]fakeLink) *bytes.Buffer {
	t.Helper()
	oldInfo, oldOut := pathLinkInfo, log.Writer()
	linkMismatchMu.Lock()
	linkMismatchSeen = map[string]struct{}{}
	linkMismatchMu.Unlock()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	pathLinkInfo = func(p string) (bool, uint32, string, uint32, error) {
		l, ok := links[p]
		if !ok {
			return false, 1000, "", 0, nil
		}
		if l.err != nil {
			return false, 0, "", 0, l.err
		}
		return true, l.uid, l.target, l.targetUID, nil
	}
	t.Cleanup(func() { pathLinkInfo = oldInfo; log.SetOutput(oldOut) })
	return &buf
}

func TestLogDocrootLinkOwners(t *testing.T) {
	const doc = "/home/u/domains/example.com/public_html"
	cases := []struct {
		name  string
		links map[string]fakeLink
		want  []string
	}{
		{"no links", nil, nil},
		{"same-owner link", map[string]fakeLink{doc: {1000, "/home/u/x", 1000, nil}}, nil},
		{"root to root link", map[string]fakeLink{"/home": {0, "/data/home", 0, nil}}, nil},
		{"cross-owner link at the docroot", map[string]fakeLink{doc: {1000, "/home/v/site", 1001, nil}},
			[]string{"domain.create: example.com: docroot path component \"" + doc + "\" is a link (uid 1000) to \"/home/v/site\" (uid 1001); nginx will not serve through it"}},
		{"cross-owner link above the docroot", map[string]fakeLink{"/home/u/domains": {1000, "/home/v", 1001, nil}},
			[]string{"domain.create: example.com: docroot path component \"/home/u/domains\" is a link (uid 1000) to \"/home/v\" (uid 1001); nginx will not serve through it"}},
		{"target holding a newline", map[string]fakeLink{doc: {1000, "/home/v/a\nb", 1001, nil}},
			[]string{"domain.create: example.com: docroot path component \"" + doc + "\" is a link (uid 1000) to \"/home/v/a\\nb\" (uid 1001); nginx will not serve through it"}},
		{"target stat error (dangling link)", map[string]fakeLink{doc: {err: syscall.ENOENT}}, nil},
		{"target stat error (link loop)", map[string]fakeLink{"/home/u/domains": {err: syscall.ELOOP}}, nil},
		{"target stat error (no access)", map[string]fakeLink{doc: {err: syscall.EACCES}}, nil},
		{"lstat error", map[string]fakeLink{"/home/u": {err: errors.New("boom")}}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			buf := fakeLinks(t, c.links)
			logDocrootLinkOwners("example.com", doc)
			var got []string
			for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
				if l != "" {
					got = append(got, l[strings.Index(l, "domain.create"):])
				}
			}
			if strings.Join(got, "\n") != strings.Join(c.want, "\n") {
				t.Errorf("log lines = %q, want %q", got, c.want)
			}
		})
	}
}

// The walk only logs: with a mismatch on the path the handler still carries on
// to the docroot step (which fails here only because the tenant home is
// missing), and the walk's line is logged.
func TestDomainCreateHandler_LinkMismatchOnlyLogs(t *testing.T) {
	username := "lktest" + strconv.FormatInt(time.Now().UnixNano()%1_000_000_000, 10)
	doc := "/home/" + username + "/domains/example.test/public_html"
	buf := fakeLinks(t, map[string]fakeLink{"/home/" + username: {1000, "/home/other", 1001, nil}})
	params, err := json.Marshal(domainCreateParams{Username: username, Domain: "example.test", DocRoot: doc, PHPVersion: "8.3"})
	if err != nil {
		t.Fatal(err)
	}
	_, herr := domainCreateHandler(context.Background(), params)
	if herr == nil || !strings.Contains(herr.Error(), "mkdir failed") {
		t.Fatalf("handler error = %v, want the docroot step's own error", herr)
	}
	if !strings.Contains(buf.String(), "docroot path component \"/home/"+username+"\" is a link") {
		t.Errorf("walk line not logged: %q", buf.String())
	}
}

// The real lookup reports a dangling link as an error, which the walk skips.
func TestPathLinkInfo_DanglingAndLoopLinksError(t *testing.T) {
	dir := t.TempDir()
	for name, target := range map[string]string{"dangling": filepath.Join(dir, "nope"), "loop": filepath.Join(dir, "loop")} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
		if _, _, _, _, err := pathLinkInfo(filepath.Join(dir, name)); err == nil {
			t.Errorf("%s: want an error from the target stat", name)
		}
	}
}
