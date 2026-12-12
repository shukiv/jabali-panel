package main

import (
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
)

// The move report lists the INI overrides a merged pool brought along under
// its "merged" line, and ends with the note when there was nothing to move.
func TestWriteDefaultMoveReport(t *testing.T) {
	var b strings.Builder
	moved := []phppoolops.MovedAccount{
		{UserID: "u1", Username: "one", PoolID: "p1"},
		{UserID: "u2", Username: "two", PoolID: "p2", MergedPoolID: "p2x",
			CarriedIniOverrides:  []string{"memory_limit", "opcache.memory_consumption", "upload_max_filesize", "zend.assertions"},
			ReplacedIniOverrides: []string{"opcache.memory_consumption"}},
		{UserID: "u3", Username: "three", PoolID: "p3", MergedPoolID: "p3x"},
	}
	skipped := []phppoolops.SkippedAccount{{UserID: "u4", Username: "four", Reason: "suspended"}}
	writeDefaultMoveReport(&b, "8.6", moved, skipped, "")
	want := "Moved 3 account(s) to PHP 8.6.\n" +
		"  two: merged its separate PHP 8.6 pool\n" +
		"    carried 4 INI override(s) from the PHP 8.6 pool; replaced: opcache.memory_consumption\n" +
		"  three: merged its separate PHP 8.6 pool\n" +
		"Skipped four (u4): suspended\n"
	if b.String() != want {
		t.Fatalf("report:\n%s\nwant:\n%s", b.String(), want)
	}

	b.Reset()
	writeDefaultMoveReport(&b, "8.6", nil, nil, "8.6 was already the default.")
	if want := "Moved 0 account(s) to PHP 8.6.\n8.6 was already the default.\n"; b.String() != want {
		t.Fatalf("report:\n%s\nwant:\n%s", b.String(), want)
	}
}

// `jabali php version default` is wired under the version group with the
// --move-existing opt-in (GH #2698). Unsupported versions are refused before
// any DB or agent use.
func TestPHPVersionDefaultCmdWiring(t *testing.T) {
	var found bool
	for _, sub := range newPHPVersionCmd().Commands() {
		if sub.Name() != "default" {
			continue
		}
		found = true
		if f := sub.Flags().Lookup("move-existing"); f == nil || f.DefValue != "false" {
			t.Fatalf("--move-existing missing or not defaulting to false: %+v", f)
		}
		if err := sub.Args(sub, []string{}); err == nil {
			t.Fatal("default must require a version argument")
		}
		if err := sub.RunE(sub, []string{"8.7"}); err == nil {
			t.Fatal("unsupported version 8.7 must be refused")
		}
	}
	if !found {
		t.Fatal("php version default subcommand not registered")
	}
}
