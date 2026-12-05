package main

import (
	"testing"
)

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
