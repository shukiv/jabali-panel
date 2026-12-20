package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate/cpanel"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func makeVirtualminArchive(t *testing.T, root, user string, entries map[string]string) {
	t.Helper()
	p := filepath.Join(root, "cpmove-"+user+".tar.gz")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, body := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestVirtualminParsed(t *testing.T) {
	stage := t.TempDir()
	extract := filepath.Join(stage, "extracted")
	makeVirtualminArchive(t, stage, "shop", map[string]string{
		"cpmove-shop/cp/shop":           "CONTACTEMAIL=owner@example.test\n",
		"cpmove-shop/domains-paths.txt": "EXAMPLE.test\t/home/shop/domains/example.test/public_html\ninvalid\t/x\n",
		"cpmove-shop/notes.txt":         "ssl_skipped\tbad\x01detail\nunknown\tignored\nhome_unexpected\t" + strings.Repeat("x", 205) + "\n",
		"cpmove-shop/aliases.txt":       "alias.test\tmain.test\nbad/name\tmain.test\n",
	})
	job := &models.MigrationJob{ID: filepath.Base(stage), SourceUser: "shop"}
	oldParse := parseVirtualminTarball
	parseVirtualminTarball = func(_ string, dir string) (*cpanel.ParsedTarball, error) {
		return cpanel.ParseTarball(filepath.Join(stage, "cpmove-shop.tar.gz"), dir)
	}
	t.Cleanup(func() { parseVirtualminTarball = oldParse })
	p, err := virtualminParsed(extract, job, "target")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.DomainNames) != 1 || p.DomainNames[0] != "example.test" || p.DocRoots["example.test"] != "/home/target/domains/example.test/public_html" {
		t.Fatalf("domain parse: %+v %+v", p.DomainNames, p.DocRoots)
	}
	if !slices.Equal(p.ServiceHostnames, []string{"admin"}) {
		t.Errorf("ServiceHostnames = %q, want [admin]", p.ServiceHostnames)
	}
	if len(p.Skipped) != 3 || p.Skipped[0] != "virtualmin_ssl_skipped:baddetail" || len(strings.TrimPrefix(p.Skipped[1], "virtualmin_home_unexpected:")) != 200 || p.Skipped[2] != "virtualmin_alias_not_imported:alias.test->main.test" {
		t.Fatalf("Skipped = %#v", p.Skipped)
	}
	job.SourceUser = "other"
	if _, err := virtualminParsed(extract, job, "target"); err == nil {
		t.Fatal("source mismatch accepted")
	}
}

func TestVirtualminParsedTruncatesNoteAtRuneBoundary(t *testing.T) {
	stage := t.TempDir()
	prefix := strings.Repeat("x", 199)
	makeVirtualminArchive(t, stage, "shop", map[string]string{
		"cpmove-shop/cp/shop":   "USER=shop\n",
		"cpmove-shop/notes.txt": "ssl_skipped\t" + prefix + "é\n",
	})
	oldParse := parseVirtualminTarball
	parseVirtualminTarball = func(_ string, dir string) (*cpanel.ParsedTarball, error) {
		return cpanel.ParseTarball(filepath.Join(stage, "cpmove-shop.tar.gz"), dir)
	}
	t.Cleanup(func() { parseVirtualminTarball = oldParse })

	p, err := virtualminParsed(filepath.Join(stage, "extracted"), &models.MigrationJob{SourceUser: "shop"}, "target")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Skipped) != 1 {
		t.Fatalf("Skipped = %#v", p.Skipped)
	}
	detail, ok := strings.CutPrefix(p.Skipped[0], "virtualmin_ssl_skipped:")
	if !ok || !utf8.ValidString(detail) || len(detail) > 200 || detail != prefix {
		t.Fatalf("unexpected truncated note: %q", p.Skipped[0])
	}
}

func TestVirtualminParsedRejectsInvalidSourceUser(t *testing.T) {
	oldParse := parseVirtualminTarball
	parseCalls := 0
	parseVirtualminTarball = func(string, string) (*cpanel.ParsedTarball, error) {
		parseCalls++
		return nil, nil
	}
	t.Cleanup(func() { parseVirtualminTarball = oldParse })
	for _, sourceUser := range []string{"../x", "a/b", ".", ".."} {
		t.Run(sourceUser, func(t *testing.T) {
			if _, err := virtualminParsed(t.TempDir(), &models.MigrationJob{ID: "job", SourceUser: sourceUser}, "target"); err == nil {
				t.Fatalf("source account %q accepted", sourceUser)
			}
		})
	}
	if parseCalls != 0 {
		t.Fatalf("archive parser called %d times for invalid account names", parseCalls)
	}
}

func TestVirtualminReportNotes(t *testing.T) {
	if got := virtualminReportNotes(nil); got != nil {
		t.Fatalf("virtualminReportNotes(nil) = %#v, want nil", got)
	}
	original := []string{
		"parse_x:a",
		"virtualmin_ssl_skipped:shop.test",
		"other:b",
		"virtualmin_alias_not_imported:a.test->b.test",
	}
	p := &cpanel.ParsedTarball{Skipped: slices.Clone(original)}
	out := virtualminReportNotes(p)
	if want := []string{original[1], original[3]}; !slices.Equal(out, want) {
		t.Fatalf("virtualminReportNotes = %q, want %q", out, want)
	}
	out[0] = "x"
	out = append(out, "y")
	if !slices.Equal(p.Skipped, original) {
		t.Fatalf("modifying report notes %q changed Skipped to %q, want %q", out, p.Skipped, original)
	}
}

type virtualminMailRecorder struct{ calls []map[string]any }

func (r *virtualminMailRecorder) Call(_ context.Context, _ string, p any) (json.RawMessage, error) {
	r.calls = append(r.calls, p.(map[string]any))
	return json.RawMessage(`{}`), nil
}

func TestVirtualminMailStagePathsAndShadow(t *testing.T) {
	base := t.TempDir()
	shadow := filepath.Join(base, "cpmove-shop", "mail-shadow")
	if err := os.MkdirAll(shadow, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := strings.Join([]string{
		"ok@example.test\t/home/shop/Maildir", "info@example.test\t/home/shop/homes/info/Maildir",
		"a@example.test\t/home/shop/homes/./Maildir", "a@example.test\t/home/shop/homes/../Maildir", "a@example.test\t/home/shop/homes/.x/Maildir", "a@example.test\t/home/shop/../x/Maildir", "a@example.test\t/home/other/Maildir", "a@example.test\t/home/shop/homes/a/b/Maildir", "a@example.test\t/home/shop/homes/a@b/Maildir", "a@example.test\t/home/shop/homes/a b/Maildir", ".x@example.test\t/home/shop/Maildir", "..@example.test\t/home/shop/Maildir", "a@other.test\t/home/shop/Maildir",
	}, "\n")
	if err := os.WriteFile(filepath.Join(base, "cpmove-shop", "mail-paths.txt"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	p := &cpanelRunPayload{parsed: &cpanel.ParsedTarball{ExtractDir: base, SourceUser: "shop", DomainNames: []string{"example.test"}}, targetUsername: "target"}
	rec := &virtualminMailRecorder{}
	var warnings []string
	if !virtualminMailStage(context.Background(), p, &models.MigrationJob{ID: "j", SourceUser: "shop", SourceHost: "host"}, true, true, rec, &warnings) {
		t.Fatal("shadow not set")
	}
	if p.parsed.MailShadowDir != shadow {
		t.Fatalf("shadow path=%q", p.parsed.MailShadowDir)
	}
	if len(rec.calls) != 2 {
		t.Fatalf("calls=%d: %+v", len(rec.calls), rec.calls)
	}
	if _, ok := rec.calls[0]["src_root"]; ok {
		t.Fatalf("owner Maildir unexpectedly set src_root: %+v", rec.calls[0])
	}
	if rec.calls[1]["src_root"] != "/home/shop/homes" {
		t.Fatalf("nested call=%+v", rec.calls[1])
	}
	if len(p.criticals) != 11 {
		t.Fatalf("refused rows = %d criticals, want 11: %v", len(p.criticals), p.criticals)
	}
	p.parsed.MailShadowDir = ""
	if virtualminMailStage(context.Background(), p, &models.MigrationJob{ID: "j"}, false, false, rec, &warnings) {
		t.Fatal("shadow kept")
	}
	if _, err := os.Lstat(shadow); !os.IsNotExist(err) {
		t.Fatalf("shadow remains: %v", err)
	}
	if err := os.Mkdir(shadow, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(shadow, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(shadow); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(link, shadow); err != nil {
		t.Fatal(err)
	}
	virtualminMailStage(context.Background(), p, &models.MigrationJob{ID: "j"}, true, true, rec, &warnings)
	if _, err := os.Lstat(shadow); !os.IsNotExist(err) {
		t.Fatalf("symlink remains: %v", err)
	}
}

func TestVirtualminMigrationGateAndSSHUser(t *testing.T) {
	if got := migrationSSHUser(&models.MigrationJob{SourceKind: models.MigrationSourceVirtualmin, SourceUser: "site"}); got != "root" {
		t.Fatalf("ssh user=%q", got)
	}
	body, err := os.ReadFile("migrate_run_cmd.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "models.MigrationSourcePlesk,\n\t\t\t\tmodels.MigrationSourceVirtualmin:") {
		t.Fatal("Virtualmin missing from supported-kinds gate")
	}
}
