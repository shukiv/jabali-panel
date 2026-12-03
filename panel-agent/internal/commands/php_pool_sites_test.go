package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"text/template"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// Two real-format ULIDs (26 chars, Crockford base32).
const (
	testSiteIDA = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	testSiteIDB = "01BX5ZZKBKACTAV9WEVGEMMVRY"
)

func loadRepoPoolTemplate(t *testing.T) *template.Template {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "install", "php", "jabali-php-pool.conf.tmpl"))
	if err != nil {
		t.Fatalf("read repo pool template: %v", err)
	}
	tmpl, err := template.New("pool").Parse(string(b))
	if err != nil {
		t.Fatalf("parse repo pool template: %v", err)
	}
	return tmpl
}

// testAccountSpec is a dynamic account pool, as the panel sends it.
func testAccountSpec() phpPoolSpecTemplate {
	return phpPoolSpecTemplate{
		PoolName:                       "jabali-alice",
		User:                           "alice",
		Group:                          "alice",
		SocketPath:                     "/run/php/jabali-alice/fpm.sock",
		PmMode:                         "dynamic",
		PmMaxChildren:                  20,
		ProcessIdleTimeoutSeconds:      60,
		PmStartServers:                 4,
		PmMinSpareServers:              2,
		PmMaxSpareServers:              6,
		RequestTerminateTimeoutSeconds: 330,
		DisableFunctions:               defaultDisableFunctions,
	}
}

// sectionOf returns the text of the [name] section, up to the next header.
func sectionOf(t *testing.T, conf, name string) string {
	t.Helper()
	head := "[" + name + "]\n"
	i := strings.Index(conf, head)
	if i < 0 {
		t.Fatalf("no section [%s] in:\n%s", name, conf)
	}
	rest := conf[i:]
	if j := strings.Index(rest[len(head):], "\n["); j >= 0 {
		rest = rest[:len(head)+j+1]
	}
	return rest
}

func TestRenderPoolSectionsNoSitesUnchanged(t *testing.T) {
	tmpl := loadRepoPoolTemplate(t)
	spec := testAccountSpec()

	var want strings.Builder
	if err := tmpl.Execute(&want, spec); err != nil {
		t.Fatal(err)
	}
	got, kept, err := renderPoolSections(tmpl, spec, nil)
	if err != nil {
		t.Fatalf("renderPoolSections: %v", err)
	}
	if got != want.String() {
		t.Errorf("no sites must render the account section exactly as before")
	}
	if len(kept) != 0 {
		t.Errorf("kept sockets = %v, want none", kept)
	}
}

func TestRenderPoolSectionsAddsSiteSections(t *testing.T) {
	tmpl := loadRepoPoolTemplate(t)
	spec := testAccountSpec()
	sites := []poolSite{
		{ID: testSiteIDA, Name: "example.com", MaxChildren: 4},
		{ID: testSiteIDB, Name: "blog.example.net", MaxChildren: 4},
	}

	conf, kept, err := renderPoolSections(tmpl, spec, sites)
	if err != nil {
		t.Fatalf("renderPoolSections: %v", err)
	}

	account := sectionOf(t, conf, "jabali-alice")
	for _, want := range []string{"pm = ondemand", "pm.max_children = 20", "pm.process_idle_timeout = 60s"} {
		if !strings.Contains(account, want) {
			t.Errorf("account section missing %q:\n%s", want, account)
		}
	}
	if strings.Contains(account, "pm.start_servers") {
		t.Errorf("account section must drop start_servers once it is ondemand:\n%s", account)
	}

	site := sectionOf(t, conf, "example.com")
	for _, want := range []string{
		"listen = /run/php/jabali-alice/s-01arz3ndektsv4rrffq69g5fav.sock",
		"listen.owner = alice",
		"pm = ondemand",
		"pm.max_children = 4",
		"user = alice",
		"php_admin_value[open_basedir] = /home/alice:/run/mysqld/mysqld.sock:/tmp:/var/tmp:/run/jabali-wp-purge",
		"php_admin_value[disable_functions] = " + defaultDisableFunctions,
	} {
		if !strings.Contains(site, want) {
			t.Errorf("site section missing %q:\n%s", want, site)
		}
	}
	if strings.Contains(site, "pm.start_servers") {
		t.Errorf("site section must not carry start_servers:\n%s", site)
	}

	sectionOf(t, conf, "blog.example.net")

	wantKept := []string{
		"/run/php/jabali-alice/s-01arz3ndektsv4rrffq69g5fav.sock",
		"/run/php/jabali-alice/s-01bx5zzkbkactav9wevgemmvry.sock",
	}
	if strings.Join(kept, "\n") != strings.Join(wantKept, "\n") {
		t.Errorf("kept sockets = %v, want %v", kept, wantKept)
	}
}

func TestRenderPoolSectionsNameCollisionUsesID(t *testing.T) {
	tmpl := loadRepoPoolTemplate(t)
	sites := []poolSite{
		{ID: testSiteIDA, Name: "example.com", MaxChildren: 4},
		{ID: testSiteIDB, Name: "example.com", MaxChildren: 4},
	}
	conf, _, err := renderPoolSections(tmpl, testAccountSpec(), sites)
	if err != nil {
		t.Fatalf("renderPoolSections: %v", err)
	}
	sectionOf(t, conf, "example.com")
	sectionOf(t, conf, "s-01bx5zzkbkactav9wevgemmvry")
}

func TestRenderPoolSectionsSkipsLongSocketPath(t *testing.T) {
	tmpl := loadRepoPoolTemplate(t)
	spec := testAccountSpec()
	// 9 + 70 = 79 bytes of directory: the site socket would be 113 bytes (>= 108).
	spec.SocketPath = "/run/php/" + strings.Repeat("a", 70) + "/fpm.sock"
	sites := []poolSite{{ID: testSiteIDA, Name: "example.com", MaxChildren: 4}}

	conf, kept, err := renderPoolSections(tmpl, spec, sites)
	if err != nil {
		t.Fatalf("renderPoolSections: %v", err)
	}
	if strings.Contains(conf, "example.com") || strings.Contains(conf, "s-01arz3ndektsv4rrffq69g5fav") {
		t.Errorf("a site whose socket path is too long must get no section:\n%s", conf)
	}
	if len(kept) != 0 {
		t.Errorf("kept sockets = %v, want none", kept)
	}
}

func TestPoolApplyRejectsBadSiteID(t *testing.T) {
	tests := []struct {
		name    string
		sites   []poolSite
		wantMsg string
	}{
		{
			name:    "site id is not a ULID",
			sites:   []poolSite{{ID: "../../etc/passwd", Name: "example.com", MaxChildren: 4}},
			wantMsg: "site id",
		},
		{
			name:    "site max_children is zero",
			sites:   []poolSite{{ID: testSiteIDA, Name: "example.com", MaxChildren: 0}},
			wantMsg: "max_children",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params, _ := json.Marshal(phpPoolApplyParams{
				Username:                  "alice",
				PHPVersion:                "8.4",
				PmMode:                    "ondemand",
				PmMaxChildren:             20,
				ProcessIdleTimeoutSeconds: 60,
				Sites:                     tt.sites,
			})
			_, err := phpPoolApplyHandler(context.Background(), params)
			aerr, ok := err.(*agentwire.AgentError)
			if !ok || aerr.Code != agentwire.CodeInvalidArgument {
				t.Fatalf("want InvalidArgument, got %v", err)
			}
			if !strings.Contains(aerr.Message, tt.wantMsg) {
				t.Errorf("message %q does not name the bad site field (%q)", aerr.Message, tt.wantMsg)
			}
		})
	}
}

func TestPruneSiteSockets(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "s-01arz3ndektsv4rrffq69g5fav.sock")
	stale := filepath.Join(dir, "s-01bx5zzkbkactav9wevgemmvry.sock")
	account := filepath.Join(dir, "fpm.sock")
	for _, p := range []string{keep, stale, account} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	pruneSiteSockets(dir, []string{keep})

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale site socket must be removed, stat err=%v", err)
	}
	for _, p := range []string{keep, account} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s must survive pruning: %v", filepath.Base(p), err)
		}
	}
}

// writeTestVhost writes a vhost that passes PHP to socket and points
// nginxSitesDir at it for the test.
func writeTestVhost(t *testing.T, domain, socket string) {
	t.Helper()
	dir := t.TempDir()
	old := nginxSitesDir
	nginxSitesDir = dir
	t.Cleanup(func() { nginxSitesDir = old })
	body := "location ~ \\.php$ {\n    fastcgi_pass unix:" + socket + ";\n}\n"
	if err := os.WriteFile(filepath.Join(dir, domain+".conf"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// GH #2680 step 2: a dedicated site keeps its section only while its vhost still
// passes PHP to that section. Once the vhost flips to the dedicated master the
// section is dropped, so a socket is removed only after nginx stopped using it.
func TestRenderPoolSectionsDedicatedDropsSectionAfterFlip(t *testing.T) {
	tmpl := loadRepoPoolTemplate(t)
	spec := testAccountSpec()
	section := siteSocketPath(spec.SocketPath, testSiteIDA)
	dedicated := "/run/php/jabali-alice-s01arz3ndektsv4rrffq69g5fav/fpm.sock"

	cases := []struct {
		name      string
		vhost     string // socket the vhost passes to; "" = no vhost
		dedicated bool
		wantKept  bool
	}{
		{"dedicated, vhost still on section: keep", section, true, true},
		{"dedicated, vhost flipped to master: drop", dedicated, true, false},
		{"dedicated, no vhost: drop", "", true, false},
		{"not dedicated, vhost elsewhere: unchanged", dedicated, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.vhost == "" {
				old := nginxSitesDir
				nginxSitesDir = t.TempDir()
				t.Cleanup(func() { nginxSitesDir = old })
			} else {
				writeTestVhost(t, "example.com", tc.vhost)
			}
			sites := []poolSite{{ID: testSiteIDA, Name: "example.com", MaxChildren: 4, Dedicated: tc.dedicated}}
			_, kept, err := renderPoolSections(tmpl, spec, sites)
			if err != nil {
				t.Fatalf("renderPoolSections: %v", err)
			}
			got := len(kept) == 1 && kept[0] == section
			if got != tc.wantKept {
				t.Errorf("section kept = %v (kept=%v), want %v", got, kept, tc.wantKept)
			}
		})
	}
}

// GH #2680 section 7: a dedicated master and the account section render from the
// same params, so only the [name], listen and pm lines may differ. Any other
// hardening line (open_basedir, disable_functions, user, sendmail_path, ini,
// ACL-relevant fields) drifting between them is a security regression.
func TestDedicatedPoolRendersSameHardeningAsSection(t *testing.T) {
	tmpl := loadRepoPoolTemplate(t)
	spec := testAccountSpec()
	section, _, err := renderPoolSections(tmpl, spec, []poolSite{{ID: testSiteIDA, Name: "example.com", MaxChildren: 4}})
	if err != nil {
		t.Fatal(err)
	}

	ded := spec
	ded.PoolName = "alice-s01m8vp1fn0hdymv0hq2j5p7bq0"
	ded.SocketPath = "/run/php/jabali-alice-s01m8vp1fn0hdymv0hq2j5p7bq0/fpm.sock"
	ded.PmMode = "ondemand"
	ded.PmMaxChildren = 4
	var dedBuf strings.Builder
	if err := tmpl.Execute(&dedBuf, ded); err != nil {
		t.Fatal(err)
	}

	// The site section is the account template with only name/socket/pm changed.
	sectionBody := sectionOf(t, section, "example.com")
	dedLines := normalizePoolLines(dedBuf.String())
	secLines := normalizePoolLines(sectionBody)
	if len(dedLines) == 0 || len(dedLines) != len(secLines) {
		t.Fatalf("line counts differ: dedicated %d, section %d", len(dedLines), len(secLines))
	}
	for i := range dedLines {
		if dedLines[i] != secLines[i] {
			t.Errorf("line %d differs:\n  dedicated: %s\n  section:   %s", i, dedLines[i], secLines[i])
		}
	}
}

// normalizePoolLines drops the lines that may legitimately differ between a
// dedicated master and a site section ([name], listen, pm*), keeps the rest.
func normalizePoolLines(body string) []string {
	var out []string
	for _, l := range strings.Split(body, "\n") {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, ";") || strings.HasPrefix(t, "[") ||
			strings.HasPrefix(t, "listen") || strings.HasPrefix(t, "pm") {
			continue
		}
		out = append(out, t)
	}
	return out
}

// GH #2680 phase 2 (decision 2, agent owns timing): a kept dedicated section's
// cap is added back onto the account's process.max, so the account shrinks only
// after the vhost flipped. Table over kept/dropped combinations.
func TestRenderPoolSectionsKeptDedicatedCapAddedBack(t *testing.T) {
	tmpl := loadRepoPoolTemplate(t)
	spec := testAccountSpec()
	secA := siteSocketPath(spec.SocketPath, testSiteIDA)
	dedA := "/run/php/jabali-alice-s01arz3ndektsv4rrffq69g5fav/fpm.sock"
	secB := siteSocketPath(spec.SocketPath, testSiteIDB)
	dedB := "/run/php/jabali-alice-s01bx5zzkbkactav9wevgemmvry/fpm.sock"

	cases := []struct {
		name     string
		vhostA   string // "" = no vhost for A
		vhostB   string
		dedA     bool
		dedB     bool
		wantAdd  uint32 // sum of kept dedicated caps (A cap 6, B cap 4)
	}{
		{"none dedicated", secA, secB, false, false, 0},
		{"A kept on section", secA, secB, true, false, 6},
		{"A flipped, dropped", dedA, secB, true, false, 0},
		{"A and B kept", secA, secB, true, true, 10},
		{"A flipped, B kept", dedA, secB, true, true, 4},
		{"B flipped, A kept", secA, dedB, true, true, 6},
		{"both flipped", dedA, dedB, true, true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			old := nginxSitesDir
			dir := t.TempDir()
			nginxSitesDir = dir
			t.Cleanup(func() { nginxSitesDir = old })
			body := func(sock string) string {
				return "location ~ \\.php$ {\n    fastcgi_pass unix:" + sock + ";\n}\n"
			}
			if tc.vhostA != "" {
				os.WriteFile(filepath.Join(dir, "a.example.com.conf"), []byte(body(tc.vhostA)), 0o644)
			}
			if tc.vhostB != "" {
				os.WriteFile(filepath.Join(dir, "b.example.net.conf"), []byte(body(tc.vhostB)), 0o644)
			}
			sites := []poolSite{
				{ID: testSiteIDA, Name: "a.example.com", MaxChildren: 6, Dedicated: tc.dedA},
				{ID: testSiteIDB, Name: "b.example.net", MaxChildren: 4, Dedicated: tc.dedB},
			}
			_, _, added, err := renderPoolSectionsEx(tmpl, spec, sites)
			if err != nil {
				t.Fatal(err)
			}
			if added != tc.wantAdd {
				t.Errorf("added = %d, want %d", added, tc.wantAdd)
			}
		})
	}
}
