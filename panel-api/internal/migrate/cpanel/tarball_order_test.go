package cpanel

import (
	"path/filepath"
	"testing"
)

func TestParseTarball_WrapperDetectionIgnoresEntryOrder(t *testing.T) {
	base := []tarEntry{
		{"cpmove-u/dnszones/example.test.db", "zone"},
		{"cpmove-u/mysql/example.sql", "dump"},
		{"cpmove-u/homedir/public_html/index.html", "home"},
	}
	tests := []struct {
		name    string
		entries []tarEntry
	}{
		{
			name:    "account entry last",
			entries: append(append([]tarEntry{}, base...), tarEntry{"cpmove-u/cp/u", "USER=u\n"}),
		},
		{
			name: "deeper homedir cp before account",
			entries: append(append([]tarEntry{}, base[:2]...), append([]tarEntry{
				{"cpmove-u/homedir/public_html/x/cp/y.php", "<?php"},
			}, append(base[2:], tarEntry{"cpmove-u/cp/u", "USER=u\n"})...)...),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tarPath := filepath.Join(dir, "cpmove-u.tar.gz")
			writeGzTar(t, tarPath, tc.entries)
			p, err := ParseTarball(tarPath, filepath.Join(dir, "extract"))
			if err != nil {
				t.Fatalf("ParseTarball: %v", err)
			}
			if p.SourceUser != "u" {
				t.Errorf("SourceUser = %q, want u", p.SourceUser)
			}
			if len(p.ZoneFiles) != 1 {
				t.Errorf("ZoneFiles = %v, want one zone", p.ZoneFiles)
			}
			if len(p.MySQLDumps) != 1 {
				t.Errorf("MySQLDumps = %v, want one dump", p.MySQLDumps)
			}
			if p.HomeDir == "" {
				t.Error("HomeDir was not found")
			}
		})
	}
}

func TestParseTarball_CanonicalCPOrder(t *testing.T) {
	dir := t.TempDir()
	tarPath := filepath.Join(dir, "cpmove-u.tar.gz")
	writeGzTar(t, tarPath, []tarEntry{
		{"cp/u/dnszones/example.test.db", "zone"},
		{"cp/u/mysql/example.sql", "dump"},
		{"cp/u/homedir/public_html/index.html", "home"},
	})
	p, err := ParseTarball(tarPath, filepath.Join(dir, "extract"))
	if err != nil {
		t.Fatalf("ParseTarball: %v", err)
	}
	if p.SourceUser != "u" || len(p.ZoneFiles) != 1 || len(p.MySQLDumps) != 1 || p.HomeDir == "" {
		t.Fatalf("unexpected parse result: source=%q zones=%v dumps=%v home=%q", p.SourceUser, p.ZoneFiles, p.MySQLDumps, p.HomeDir)
	}
}
