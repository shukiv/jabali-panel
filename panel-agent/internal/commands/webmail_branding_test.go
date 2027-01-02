package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// systemdUnquote reads a double-quoted EnvironmentFile value the way systemd
// does: a backslash before ", \, ` or $ gives that character, any other
// backslash stays.
func systemdUnquote(t *testing.T, v string) string {
	t.Helper()
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		t.Fatalf("value %q is not double-quoted", v)
	}
	v = v[1 : len(v)-1]
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] == '\\' && i+1 < len(v) && strings.ContainsRune("\"\\`$", rune(v[i+1])) {
			i++
		} else if v[i] == '"' {
			t.Fatalf("unescaped double quote in %q", v)
		}
		b.WriteByte(v[i])
	}
	return b.String()
}

func envValues(t *testing.T, body string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("line %q is not KEY=value", line)
		}
		out[k] = systemdUnquote(t, v)
	}
	return out
}

const testPicture = "/jabali-webmail-branding/01HZZZZZZZZZZZZZZZZZZZZZZZ/logo-light.png?v=0123456789ab"

func testBrandingDomain() webmailDomainBranding {
	return webmailDomainBranding{
		Host:         "mail.customer-a.com",
		AppName:      `Bob's "Mail" $HOME \n`,
		CompanyName:  "חברה בע\"מ",
		WebsiteURL:   "https://customer-a.com/?a=1&b=$x",
		LogoLightURL: testPicture,
		LogoDarkURL:  testPicture,
	}
}

// What bulwark-branding.env says is what Bulwark reads: every value survives
// systemd's quoting, DOMAIN_BRANDING is Bulwark's JSON with its own names.
func TestRenderWebmailBrandingEnv(t *testing.T) {
	body, err := renderWebmailBrandingEnv(`Acme "Hosting"`, "Acme's", "/branding/jabali-mail-light.svg", "", []webmailDomainBranding{testBrandingDomain()})
	if err != nil {
		t.Fatal(err)
	}
	v := envValues(t, body)
	if v["APP_NAME"] != `Acme "Hosting"` || v["LOGIN_COMPANY_NAME"] != "Acme's" {
		t.Fatalf("server-wide = %q / %q", v["APP_NAME"], v["LOGIN_COMPANY_NAME"])
	}
	if v["APP_LOGO_LIGHT_URL"] != "/branding/jabali-mail-light.svg" {
		t.Fatalf("APP_LOGO_LIGHT_URL = %q", v["APP_LOGO_LIGHT_URL"])
	}
	if _, ok := v["APP_LOGO_DARK_URL"]; ok {
		t.Fatal("an empty logo URL was written, which would hide bulwark.env's default")
	}
	var entries []map[string]string
	if err := json.Unmarshal([]byte(v["DOMAIN_BRANDING"]), &entries); err != nil {
		t.Fatalf("DOMAIN_BRANDING %q: %v", v["DOMAIN_BRANDING"], err)
	}
	d := testBrandingDomain()
	want := map[string]string{
		"host": d.Host, "loginServerId": "jabali", "appName": d.AppName, "loginCompanyName": d.CompanyName, "loginWebsiteUrl": d.WebsiteURL,
		"loginLogoLightUrl": testPicture, "loginLogoDarkUrl": testPicture, "appLogoLightUrl": testPicture, "appLogoDarkUrl": testPicture,
	}
	// The wildcard, the domain's host, and its alias for /api/config.
	if len(entries) != 3 || len(entries[1]) != len(want) {
		t.Fatalf("entries = %v, want the second to be %v", entries, want)
	}
	for k, w := range want {
		if entries[1][k] != w {
			t.Errorf("%s = %q, want %q", k, entries[1][k], w)
		}
	}

	empty, _ := renderWebmailBrandingEnv("Jabali Mail", "host", "", "", nil)
	if got, want := envValues(t, empty)["DOMAIN_BRANDING"], `[{"host":"*.jabali.invalid","loginServerId":"jabali"}]`; got != want {
		t.Fatalf("no domains: DOMAIN_BRANDING = %q, want %q", got, want)
	}
}

func TestWebmailBrandingValidate(t *testing.T) {
	ok := webmailBrandingApplyParams{BrandText: "Acme", Domains: []webmailDomainBranding{testBrandingDomain()}}
	if err := ok.validate(); err != nil {
		t.Fatalf("valid params refused: %v", err)
	}
	for name, change := range map[string]func(d *webmailDomainBranding){
		"host not mail.":       func(d *webmailDomainBranding) { d.Host = "customer-a.com" },
		"host upper case":      func(d *webmailDomainBranding) { d.Host = "mail.Customer-A.com" },
		"javascript link":      func(d *webmailDomainBranding) { d.PrivacyURL = "javascript:alert(1)" },
		"picture elsewhere":    func(d *webmailDomainBranding) { d.FaviconURL = "https://evil.example/x.png" },
		"picture path escapes": func(d *webmailDomainBranding) { d.LogoDarkURL = "/jabali-webmail-branding/../../etc/passwd" },
		"newline in a name":    func(d *webmailDomainBranding) { d.AppName = "A\nAPP_NAME=x" },
	} {
		d := testBrandingDomain()
		change(&d)
		p := webmailBrandingApplyParams{Domains: []webmailDomainBranding{d}}
		if err := p.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	dup := webmailBrandingApplyParams{Domains: []webmailDomainBranding{testBrandingDomain(), testBrandingDomain()}}
	if err := dup.validate(); err == nil {
		t.Error("the same host twice was accepted")
	}
}

// The file is written and webmail restarted (try-restart: a webmail that
// isn't running isn't started) only when the branding changed.
func TestWebmailBrandingApply_RestartsOnlyOnChange(t *testing.T) {
	tmp := t.TempDir()
	origPublic, origPanel, origEnv, origJMAP, origCtl := webmailPublicBranding, panelBrandingDir, webmailBrandingEnvFile, webmailJMAPEnvFile, runSystemctl
	t.Cleanup(func() {
		webmailPublicBranding, panelBrandingDir, webmailBrandingEnvFile, webmailJMAPEnvFile, runSystemctl = origPublic, origPanel, origEnv, origJMAP, origCtl
	})
	webmailJMAPEnvFile = filepath.Join(tmp, "bulwark.env")
	webmailPublicBranding = filepath.Join(tmp, "public")
	panelBrandingDir = filepath.Join(tmp, "panel")
	webmailBrandingEnvFile = filepath.Join(tmp, "bulwark-branding.env")
	var restarts [][]string
	runSystemctl = func(_ context.Context, args ...string) ([]byte, error) {
		restarts = append(restarts, args)
		return nil, nil
	}
	apply := func(p webmailBrandingApplyParams) {
		t.Helper()
		raw, _ := json.Marshal(p)
		if _, err := webmailBrandingApplyHandler(context.Background(), raw); err != nil {
			t.Fatal(err)
		}
	}
	p := webmailBrandingApplyParams{BrandText: "Acme", Domains: []webmailDomainBranding{testBrandingDomain()}}

	apply(p) // webmail not installed: nothing to do
	if _, err := os.Stat(webmailBrandingEnvFile); !os.IsNotExist(err) || len(restarts) != 0 {
		t.Fatalf("wrote or restarted with webmail not installed (%v, %d restarts)", err, len(restarts))
	}

	if err := os.MkdirAll(webmailPublicBranding, 0o755); err != nil {
		t.Fatal(err)
	}
	apply(p)
	// Only root reads it. One left readable by everyone is corrected even when
	// its content is current.
	if err := os.Chmod(webmailBrandingEnvFile, 0o644); err != nil {
		t.Fatal(err)
	}
	apply(p)
	if len(restarts) != 1 || strings.Join(restarts[0], " ") != "try-restart jabali-webmail.service" {
		t.Fatalf("restarts = %v, want one try-restart", restarts)
	}
	if fi, err := os.Stat(webmailBrandingEnvFile); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("env file = %v, %v", fi, err)
	}

	p.Domains = nil
	apply(p)
	if len(restarts) != 2 {
		t.Fatalf("removing a domain's branding did not restart webmail (%d)", len(restarts))
	}

	raw, _ := json.Marshal(webmailBrandingApplyParams{Domains: []webmailDomainBranding{{Host: "evil.com"}}})
	if _, err := webmailBrandingApplyHandler(context.Background(), raw); err == nil {
		t.Fatal("invalid params were applied")
	}
}

func TestBrandingLogoURL_DescriptorHandoffs(t *testing.T) {
	t.Run("source link falls back to default", func(t *testing.T) {
		tmp := t.TempDir()
		panelDir, publicDir := filepath.Join(tmp, "panel"), filepath.Join(tmp, "public")
		if err := os.MkdirAll(panelDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(publicDir, 0o755); err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(tmp, "outside.svg")
		if err := os.WriteFile(outside, []byte("SECRET"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(panelDir, "light.svg")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(publicDir, "jabali-mail-light.svg"), []byte("default"), 0o644); err != nil {
			t.Fatal(err)
		}
		origPanel, origPublic := panelBrandingDir, webmailPublicBranding
		panelBrandingDir, webmailPublicBranding = panelDir, publicDir
		t.Cleanup(func() { panelBrandingDir, webmailPublicBranding = origPanel, origPublic })
		if got := brandingLogoURL(context.Background(), "light"); got != "/branding/jabali-mail-light.svg" {
			t.Fatalf("URL = %q", got)
		}
		entries, err := os.ReadDir(publicDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			b, err := os.ReadFile(filepath.Join(publicDir, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(b), "SECRET") {
				t.Fatalf("destination %q contains source link contents", entry.Name())
			}
		}
	})

	t.Run("destination link is replaced and copied file has mode 0644", func(t *testing.T) {
		tmp := t.TempDir()
		panelDir, publicDir := filepath.Join(tmp, "panel"), filepath.Join(tmp, "public")
		if err := os.MkdirAll(panelDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(publicDir, 0o755); err != nil {
			t.Fatal(err)
		}
		logo := []byte("<svg>logo</svg>")
		if err := os.WriteFile(filepath.Join(panelDir, "light.svg"), logo, 0o600); err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(tmp, "outside.svg")
		if err := os.WriteFile(outside, []byte("KEEP"), 0o600); err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(publicDir, "jabali-brand-light.svg")
		if err := os.Symlink(outside, dst); err != nil {
			t.Fatal(err)
		}
		origPanel, origPublic, origLookup := panelBrandingDir, webmailPublicBranding, webmailBrandingLookupUser
		panelBrandingDir, webmailPublicBranding = panelDir, publicDir
		webmailBrandingLookupUser = func() (*user.User, error) { return nil, errors.New("no account") }
		t.Cleanup(func() {
			panelBrandingDir, webmailPublicBranding, webmailBrandingLookupUser = origPanel, origPublic, origLookup
		})
		if got := brandingLogoURL(context.Background(), "light"); got != "/branding/jabali-brand-light.svg" {
			t.Fatalf("URL = %q", got)
		}
		outsideBytes, err := os.ReadFile(outside)
		if err != nil {
			t.Fatal(err)
		}
		if string(outsideBytes) != "KEEP" {
			t.Fatalf("outside contents = %q", outsideBytes)
		}
		info, err := os.Lstat(dst)
		if err != nil {
			t.Fatal(err)
		}
		if !info.Mode().IsRegular() {
			t.Fatalf("destination mode = %v, want regular file", info.Mode())
		}
		if info.Mode().Perm() != 0o644 {
			t.Fatalf("destination mode = %o", info.Mode().Perm())
		}
		copied, err := os.ReadFile(dst)
		if err != nil {
			t.Fatal(err)
		}
		if string(copied) != string(logo) {
			t.Fatalf("destination contents = %q", copied)
		}
	})
}

func TestBrandingLogoURL_SkipsFIFO(t *testing.T) {
	tmp := t.TempDir()
	panelDir, publicDir := filepath.Join(tmp, "panel"), filepath.Join(tmp, "public")
	if err := os.MkdirAll(panelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(publicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(panelDir, "light.svg"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(publicDir, "jabali-mail-light.svg"), []byte("default"), 0o644); err != nil {
		t.Fatal(err)
	}
	origPanel, origPublic := panelBrandingDir, webmailPublicBranding
	panelBrandingDir, webmailPublicBranding = panelDir, publicDir
	t.Cleanup(func() { panelBrandingDir, webmailPublicBranding = origPanel, origPublic })

	result := make(chan string, 1)
	go func() { result <- brandingLogoURL(context.Background(), "light") }()
	select {
	case got := <-result:
		if got != "/branding/jabali-mail-light.svg" {
			t.Fatalf("URL = %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("brandingLogoURL blocked opening FIFO")
	}
	if _, err := os.Lstat(filepath.Join(publicDir, "jabali-brand-light.svg")); !os.IsNotExist(err) {
		t.Fatalf("operator logo was written; Lstat error = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(publicDir, "jabali-brand-light.png")); !os.IsNotExist(err) {
		t.Fatalf("operator logo was written; Lstat error = %v", err)
	}
}

// brandingDomainsOfSize returns valid entries whose DOMAIN_BRANDING line is
// exactly size bytes long.
func brandingDomainsOfSize(t *testing.T, size int) []webmailDomainBranding {
	t.Helper()
	big := func(i int) webmailDomainBranding {
		link := "https://customer.example/" + strings.Repeat("p", 180)
		return webmailDomainBranding{
			Host:        "mail.d" + strconv.Itoa(i) + ".example.com",
			AppName:     strings.Repeat("n", 100),
			CompanyName: strings.Repeat("c", 100),
			WebsiteURL:  link,
			PrivacyURL:  link,
			ImprintURL:  link,
		}
	}
	var ds []webmailDomainBranding
	for i := 0; agentwire.WebmailBrandingLineSize(append(ds, big(i))) <= size; i++ {
		ds = append(ds, big(i))
	}
	// One more entry, padded one byte at a time up to the size.
	// Its alias is over the longest host name, so it is rendered once and a
	// byte of padding is a byte of the line.
	label := strings.Repeat("h", 59)
	pad := webmailDomainBranding{
		Host: "mail." + label + "." + label + "." + label + "." + label, AppName: "a", CompanyName: "a",
		WebsiteURL: "https://p.example/a", PrivacyURL: "https://p.example/a", ImprintURL: "https://p.example/a",
	}
	fields := []*string{&pad.AppName, &pad.CompanyName, &pad.WebsiteURL, &pad.PrivacyURL, &pad.ImprintURL}
	caps := []int{agentwire.WebmailBrandingMaxText, agentwire.WebmailBrandingMaxText,
		agentwire.WebmailBrandingMaxLink, agentwire.WebmailBrandingMaxLink, agentwire.WebmailBrandingMaxLink}
	for i := 0; ; {
		got := agentwire.WebmailBrandingLineSize(append(ds, pad))
		if got == size {
			break
		}
		if got > size {
			t.Fatalf("padded past %d (%d)", size, got)
		}
		for i < len(fields) && len(*fields[i]) >= caps[i] {
			i++
		}
		if i == len(fields) {
			t.Fatalf("cannot pad to %d (at %d)", size, got)
		}
		*fields[i] += "a"
	}
	ds = append(ds, pad)
	p := webmailBrandingApplyParams{Domains: ds}
	if err := p.validate(); err != nil {
		t.Fatalf("test entries are not valid: %v", err)
	}
	return ds
}

// Webmail cannot start once one environment string is over 128 KiB, so a
// DOMAIN_BRANDING line over the budget is refused: the file stays as it was
// and webmail is not restarted. A line at the budget, or one byte under it,
// is written, and is well under the kernel's limit.
func TestWebmailBrandingApply_OverBudgetKeepsFileAndWebmail(t *testing.T) {
	tmp := t.TempDir()
	origPublic, origPanel, origEnv, origJMAP, origCtl := webmailPublicBranding, panelBrandingDir, webmailBrandingEnvFile, webmailJMAPEnvFile, runSystemctl
	t.Cleanup(func() {
		webmailPublicBranding, panelBrandingDir, webmailBrandingEnvFile, webmailJMAPEnvFile, runSystemctl = origPublic, origPanel, origEnv, origJMAP, origCtl
	})
	webmailJMAPEnvFile = filepath.Join(tmp, "bulwark.env")
	webmailPublicBranding = filepath.Join(tmp, "public")
	panelBrandingDir = filepath.Join(tmp, "panel")
	webmailBrandingEnvFile = filepath.Join(tmp, "bulwark-branding.env")
	if err := os.MkdirAll(webmailPublicBranding, 0o755); err != nil {
		t.Fatal(err)
	}
	restarts := 0
	runSystemctl = func(context.Context, ...string) ([]byte, error) { restarts++; return nil, nil }
	apply := func(ds []webmailDomainBranding) error {
		raw, _ := json.Marshal(webmailBrandingApplyParams{BrandText: "Acme", Domains: ds})
		_, err := webmailBrandingApplyHandler(context.Background(), raw)
		return err
	}

	if err := apply([]webmailDomainBranding{testBrandingDomain()}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(webmailBrandingEnvFile)
	if err != nil || restarts != 1 {
		t.Fatalf("setup: %v, %d restarts", err, restarts)
	}

	err = apply(brandingDomainsOfSize(t, agentwire.WebmailBrandingEnvBudget+1))
	var ae *agentwire.AgentError
	if !errors.As(err, &ae) || ae.Code != agentwire.CodeFailedPrecondition {
		t.Fatalf("over the budget: err = %v, want a failed_precondition error", err)
	}
	want := strconv.Itoa(agentwire.WebmailBrandingEnvBudget+1) + " bytes, over the budget of " + strconv.Itoa(agentwire.WebmailBrandingEnvBudget)
	if !strings.Contains(ae.Message, want) {
		t.Fatalf("message %q does not name the size and the budget (%q)", ae.Message, want)
	}
	after, _ := os.ReadFile(webmailBrandingEnvFile)
	if !bytes.Equal(before, after) {
		t.Fatal("the env file changed although the branding was refused")
	}
	if restarts != 1 {
		t.Fatalf("webmail was restarted for a refused branding (%d restarts)", restarts)
	}
	if _, err := os.Stat(webmailBrandingEnvFile + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("a temporary file was left behind")
	}

	for _, size := range []int{agentwire.WebmailBrandingEnvBudget - 1, agentwire.WebmailBrandingEnvBudget} {
		prev := restarts
		ds := brandingDomainsOfSize(t, size)
		if err := apply(ds); err != nil {
			t.Fatalf("size %d: %v", size, err)
		}
		body, _ := os.ReadFile(webmailBrandingEnvFile)
		if restarts != prev+1 {
			t.Fatalf("size %d: %d restarts, want one more", size, restarts-prev)
		}
		var line string
		for _, l := range strings.Split(string(body), "\n") {
			if strings.HasPrefix(l, "DOMAIN_BRANDING=") {
				line = l
			}
		}
		if len(line) != size || len(line) >= 131072 {
			t.Fatalf("size %d: written line is %d bytes (kernel limit 131072)", size, len(line))
		}
	}
}

// The size the panel budgets with is what renderWebmailBrandingEnv writes.
func TestRenderWebmailBrandingEnv_LineMatchesSharedSize(t *testing.T) {
	odd := testBrandingDomain()
	odd.CompanyName = "a\"b$c\\d`e ✉ בדיקה"
	for _, ds := range [][]webmailDomainBranding{nil, {testBrandingDomain()}, {odd, {Host: "mail.z.example.com"}}} {
		body, err := renderWebmailBrandingEnv("A", "B", "/l.svg", "", ds)
		if err != nil {
			t.Fatal(err)
		}
		var line string
		for _, l := range strings.Split(body, "\n") {
			if strings.HasPrefix(l, "DOMAIN_BRANDING=") {
				line = l
			}
		}
		if got := agentwire.WebmailBrandingLineSize(ds); got != len(line) {
			t.Errorf("shared size %d, rendered line %d bytes", got, len(line))
		}
	}
}
