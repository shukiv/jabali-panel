package commands

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// No unit the agent writes or install.sh installs may run in, or gain, the
// shared web server group (#430).
var unitWebGroupRe = regexp.MustCompile("(?:^|[\\s\"`]|\\\\n)(?:Group=\\s*www-data\\b|SupplementaryGroups=[^\\n\"`\\\\]*\\bwww-data\\b)")

func TestUnitTemplates_NoWebServerGroup(t *testing.T) {
	var files []string
	sys, err := filepath.Glob("../../../install/systemd/*")
	if err != nil || len(sys) == 0 {
		t.Fatalf("install/systemd/* not found: %v", err)
	}
	files = append(files, sys...)
	gos, _ := filepath.Glob("*.go")
	for _, f := range gos {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "[Service]") {
			files = append(files, f)
		}
	}
	if len(files) < 5 {
		t.Fatalf("only %d unit sources found", len(files))
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if tl := strings.TrimSpace(line); strings.HasPrefix(tl, "#") || strings.HasPrefix(tl, ";") || strings.HasPrefix(tl, "//") {
				continue
			}
			if unitWebGroupRe.MatchString(line) {
				t.Errorf("%s:%d sets the web server group: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}
