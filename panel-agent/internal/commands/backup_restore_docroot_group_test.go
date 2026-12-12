package commands

import (
	"os"
	"path/filepath"
	"testing"
)

// SECURITY: restoreDocrootGroup runs as root over ~/domains, which the
// account owns. A domain, a docroot or domains/ itself that is a link, or is
// swapped for one while the pass runs, is never followed: nothing outside
// the home changes.

func setgidOf(t *testing.T, path string) bool {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode()&os.ModeSetgid != 0
}

func docrootFixture(t *testing.T) (home, outside string) {
	t.Helper()
	me := currentUsername(t)
	_, gid := accountIDs(t, me)
	asWWWData(t, gid) // the test user can chgrp only to its own groups; setgid shows the pass
	home = filepath.Join(homesFixture(t), me)
	mustWrite(t, filepath.Join(home, "domains", "a.test", "public_html", "index.php"), "<?php")
	outside = t.TempDir()
	mustWrite(t, filepath.Join(outside, "a.test", "public_html", "index.php"), "<?php")
	mustWrite(t, filepath.Join(outside, "b.test", "public_html", "index.php"), "<?php")
	return home, outside
}

func TestRestoreDocrootGroup_SkipsLinks(t *testing.T) {
	home, outside := docrootFixture(t)
	if err := os.Symlink(filepath.Join(outside, "b.test"), filepath.Join(home, "domains", "b.test")); err != nil {
		t.Fatal(err)
	}
	if err := restoreDocrootGroup(currentUsername(t)); err != nil {
		t.Fatal(err)
	}
	if !setgidOf(t, filepath.Join(home, "domains", "a.test", "public_html")) {
		t.Error("the real docroot did not get setgid")
	}
	if setgidOf(t, filepath.Join(outside, "b.test", "public_html")) {
		t.Error("a docroot reached through a linked domain was changed")
	}
}

func TestRestoreDocrootGroup_DomainsSwappedForALink(t *testing.T) {
	home, outside := docrootFixture(t)
	domains := filepath.Join(home, "domains")
	regroupRace = func(name string) {
		if name != "a.test" {
			return
		}
		if err := os.Rename(domains, domains+".old"); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(outside, domains); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { regroupRace = nil })

	if err := restoreDocrootGroup(currentUsername(t)); err != nil {
		t.Logf("restoreDocrootGroup: %v", err)
	}
	if setgidOf(t, filepath.Join(outside, "a.test", "public_html")) {
		t.Error("the pass followed domains/ swapped for a link and changed a docroot outside the home")
	}
}
