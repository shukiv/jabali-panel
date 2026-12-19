package virtualmin

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestParseFixtures(t *testing.T) {
	files, err := filepath.Glob("testdata/*.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		rc, err := os.ReadFile(path + ".rc")
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(rc)) != "0" {
			continue
		}
		t.Run(filepath.Base(path), func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := parseText(string(data)); err != nil {
				t.Fatalf("parse fixture: %v", err)
			}
		})
	}
}

func TestParseBlocksPreservesEmptyAndColons(t *testing.T) {
	blocks, err := parseText("name.test\n    Empty: \n    Detail: scheme: with: colons\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 1 || blocks[0].Fields["Empty"] != "" || blocks[0].Fields["Detail"] != "scheme: with: colons" {
		t.Fatalf("parsed = %#v", blocks)
	}
}

func TestFixtureHygiene(t *testing.T) {
	bad := regexp.MustCompile(`(?i)password|\$y\$|\$6\$|\*[0-9A-F]{40}|182\.54\.|10\.0\.3\.`)
	files, err := filepath.Glob("testdata/*")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bad.Match(data) {
			t.Errorf("fixture %s contains a prohibited value", filepath.Base(path))
		}
	}
}
