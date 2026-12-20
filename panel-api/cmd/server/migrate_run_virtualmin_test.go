package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate/cpanel"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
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
		"cpmove-shop/notes.txt":         "ssl_skipped\tbad\x01detail\nunknown\tignored\nhome_unexpected\t" + strings.Repeat("x", 205) + "\nalias_skipped\tother.test\n",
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
	if len(p.Skipped) != 3 || p.Skipped[0] != "virtualmin_ssl_skipped:baddetail" || len(strings.TrimPrefix(p.Skipped[1], "virtualmin_home_unexpected:")) != 200 || p.Skipped[2] != "virtualmin_alias_skipped:other.test" {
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
		"virtualmin_alias_skipped:a.test",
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

type virtualminAliasDomains struct {
	repository.DomainRepository
	domain *models.Domain
	err    error
}

func (r virtualminAliasDomains) FindByName(_ context.Context, name string) (*models.Domain, error) {
	if r.domain != nil && r.domain.Name != name {
		return nil, repository.ErrNotFound
	}
	return r.domain, r.err
}

type virtualminAliasRecorder struct {
	repository.WebDomainAliasRepository
	rows []*models.WebDomainAlias
	err  error
}

func (r *virtualminAliasRecorder) Create(_ context.Context, row *models.WebDomainAlias) error {
	r.rows = append(r.rows, row)
	return r.err
}

func virtualminAliasManifest(t *testing.T, body string) *cpanel.ParsedTarball {
	t.Helper()
	p := &cpanel.ParsedTarball{ExtractDir: t.TempDir(), SourceUser: "shop"}
	dir := filepath.Join(p.ExtractDir, "cpmove-shop")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "aliases.txt"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestVirtualminImportAliases(t *testing.T) {
	p := virtualminAliasManifest(t, "OLD-Shop.test\tSHOP.test\n")
	dom := &models.Domain{ID: "domain", Name: "shop.test", UserID: "owner"}
	aliases := &virtualminAliasRecorder{}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.FixedZone("local", 3600))
	var checkedHost string
	deps := virtualminAliasDeps{
		Domains: virtualminAliasDomains{domain: dom},
		Aliases: aliases,
		Check: func(_ context.Context, target *models.Domain, name string) (string, error) {
			if target != dom || name != "old-shop.test" {
				t.Fatalf("Check target = %p, name = %q", target, name)
			}
			return name, nil
		},
		Suffix: func(_ context.Context, host, ownerID string) (string, bool, error) {
			if ownerID != dom.UserID {
				t.Fatalf("Suffix owner = %q", ownerID)
			}
			checkedHost = host
			return "", false, nil
		},
		Now: func() time.Time { return now },
	}
	got := virtualminImportAliases(context.Background(), deps, p, dom.UserID)
	if want := []string{"virtualmin_aliases: created=1 (old-shop.test→shop.test) not_created=0"}; !slices.Equal(got, want) {
		t.Fatalf("notes = %q, want %q", got, want)
	}
	if len(aliases.rows) != 1 || checkedHost != "old-shop.test" {
		t.Fatalf("Create calls = %d, suffix checked for %q", len(aliases.rows), checkedHost)
	}
	row := aliases.rows[0]
	if row.ID == "" || row.DomainID != dom.ID || row.Hostname != checkedHost {
		t.Fatalf("unexpected alias: %+v", row)
	}
	if row.OwnershipStatus != models.OwnershipVerified || row.OwnershipMethod != models.OwnershipMethodMigration ||
		row.OwnershipVerifiedAt == nil || *row.OwnershipVerifiedAt != now.UTC() || row.OwnershipToken == "" {
		t.Fatalf("unexpected ownership: %+v", row.OwnershipState)
	}
}

func TestVirtualminImportAliasesFailures(t *testing.T) {
	p := virtualminAliasManifest(t, "old-shop.test\tshop.test\n")
	dom := &models.Domain{Name: "shop.test", UserID: "owner"}
	dbErr := errors.New("database unavailable")
	const missing = "target domain not imported for this account"
	detail := "reserved " + strings.Repeat("x", 190)
	for _, tc := range []struct {
		name      string
		domain    *models.Domain
		findErr   error
		checkErr  error
		clash     bool
		suffixErr error
		createErr error
		reason    string
	}{
		{name: "missing", findErr: repository.ErrNotFound, reason: missing},
		{name: "nil domain", reason: missing},
		{name: "other owner", domain: &models.Domain{Name: dom.Name, UserID: "other"}, reason: missing},
		{name: "lookup error even with row", domain: dom, findErr: dbErr, reason: missing},
		{name: "hostname", domain: dom, checkErr: errors.New("\n\x01" + detail + "é"), reason: detail},
		{name: "suffix clash", domain: dom, clash: true, reason: "under another account's domain"},
		{name: "suffix error", domain: dom, suffixErr: dbErr, reason: "ownership check failed"},
		{name: "insert error", domain: dom, createErr: dbErr, reason: "create failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			aliases := &virtualminAliasRecorder{err: tc.createErr}
			deps := virtualminAliasDeps{
				Domains: virtualminAliasDomains{domain: tc.domain, err: tc.findErr},
				Aliases: aliases,
				Check: func(_ context.Context, _ *models.Domain, name string) (string, error) {
					return name, tc.checkErr
				},
				Suffix: func(context.Context, string, string) (string, bool, error) {
					return "", tc.clash, tc.suffixErr
				},
				Now: time.Now,
			}
			got := virtualminImportAliases(context.Background(), deps, p, dom.UserID)
			want := []string{"virtualmin_alias_not_created:old-shop.test: " + tc.reason, "virtualmin_aliases: created=0 not_created=1"}
			if !slices.Equal(got, want) {
				t.Fatalf("notes = %q, want %q", got, want)
			}
			if tc.createErr == nil && len(aliases.rows) != 0 {
				t.Fatalf("unexpected Create calls: %d", len(aliases.rows))
			}
		})
	}
}

func TestVirtualminImportAliasesSummaryAndLimit(t *testing.T) {
	p := virtualminAliasManifest(t, strings.Repeat("invalid\n", 497)+
		"first.test\tshop.test\nother.test\tmissing.test\nsecond.test\tshop.test\nlast.test\tshop.test\n")
	aliases := &virtualminAliasRecorder{}
	var checked []string
	deps := virtualminAliasDeps{
		Domains: virtualminAliasDomains{domain: &models.Domain{Name: "shop.test", UserID: "owner"}},
		Aliases: aliases,
		Check: func(_ context.Context, _ *models.Domain, name string) (string, error) {
			return "checked." + name, nil
		},
		Suffix: func(_ context.Context, name, _ string) (string, bool, error) {
			checked = append(checked, name)
			return "", false, nil
		},
		Now: time.Now,
	}
	got := virtualminImportAliases(context.Background(), deps, p, "owner")
	want := []string{
		"virtualmin_alias_not_created:other.test: target domain not imported for this account",
		"virtualmin_aliases: created=2 (checked.first.test→shop.test, checked.second.test→shop.test) not_created=1",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("notes = %q, want %q", got, want)
	}
	if len(aliases.rows) != 2 || !slices.Equal(checked, []string{"checked.first.test", "checked.second.test"}) ||
		aliases.rows[0].Hostname != checked[0] || aliases.rows[1].Hostname != checked[1] {
		t.Fatalf("suffix checks = %q, created = %v", checked, aliases.rows)
	}
}

func TestVirtualminImportAliasesNoValidInput(t *testing.T) {
	invalidUser := virtualminAliasManifest(t, "old-shop.test\tshop.test\n")
	invalidUser.SourceUser = "bad/../cpmove-shop"
	for name, parsed := range map[string]*cpanel.ParsedTarball{
		"nil":          nil,
		"invalid user": invalidUser,
		"missing file": {ExtractDir: t.TempDir(), SourceUser: "shop"},
		"bad lines":    virtualminAliasManifest(t, "old.test\nbad/name\tshop.test\nold.test\tbad/name\nSHOP.test\tshop.test\na.test\tb.test\tc.test\n"),
	} {
		t.Run(name, func(t *testing.T) {
			if got := virtualminImportAliases(context.Background(), virtualminAliasDeps{}, parsed, "owner"); got != nil {
				t.Fatalf("notes = %q, want nil", got)
			}
		})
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
