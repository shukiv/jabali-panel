package commands

import (
	"bytes"
	"reflect"
	"sort"
	"strings"
	"testing"
	"text/template"
	"text/template/parse"
)

// Every location that serves files from a path a tenant can write into must
// check link owners, at the location itself or in its server block. The sweep
// renders each template in the modes its own branches select and checks every
// location whose root/alias is not a root-owned path.

// rootOwnedServePaths are the roots/aliases a tenant cannot plant a link in.
// Prefix match; each entry says where it is created and who owns it.
var rootOwnedServePaths = []string{
	// install.sh (default vhost): install -d -m 0755, root.
	"/var/www/jabali-disabled",
	// install.sh: install -d -m 0755, root.
	"/var/www/jabali-errors",
	// domain_create.go (defaultPagesDir): created by the agent, root:www-data 0750.
	"/var/www/jabali-default-pages",
	// install.sh (mail webroot): install -d -m 0750 -o root -g www-data.
	"/var/www/jabali-acme",
	// install.sh (panel webroot): install -d -m 0750 -o root -g www-data.
	"/var/www/jabali-panel-acme",
	// mail_mtasts.go: created 0755 root:root on first apply.
	"/var/www/jabali-mta-sts/",
	// webmail branding assets, written by the agent as root.
	"/var/lib/jabali-panel/webmail-branding/",
}

type nginxLocation struct {
	name   string
	dirs   map[string][]string // directive -> args, location scope only
	server map[string][]string // directive -> args, enclosing server scope
}

// parseNginxLocations is a small brace/semicolon scanner: enough for these
// templates, which carry no braces inside quoted strings except `if (...)`
// and lua blocks, neither of which holds a root or alias.
func parseNginxLocations(conf string) []nginxLocation {
	var lines []string
	for _, l := range strings.Split(conf, "\n") {
		if i := strings.Index(l, "#"); i >= 0 {
			l = l[:i]
		}
		lines = append(lines, l)
	}
	src := strings.Join(lines, " ")

	type block struct {
		kind string
		loc  *nginxLocation
		dirs map[string][]string
	}
	var stack []*block
	var locs []*nginxLocation
	serverOf := map[*nginxLocation]*block{}
	var cur strings.Builder
	flushDirective := func() {
		f := strings.Fields(cur.String())
		cur.Reset()
		if len(f) == 0 || len(stack) == 0 {
			return
		}
		stack[len(stack)-1].dirs[f[0]] = f[1:]
	}
	for _, r := range src {
		switch r {
		case ';':
			flushDirective()
		case '{':
			head := strings.Fields(cur.String())
			cur.Reset()
			b := &block{dirs: map[string][]string{}}
			switch {
			case len(head) > 0 && head[0] == "server":
				b.kind = "server"
			case len(head) > 0 && head[0] == "location":
				b.kind = "location"
				b.loc = &nginxLocation{name: strings.Join(head[1:], " ")}
				locs = append(locs, b.loc)
				for i := len(stack) - 1; i >= 0; i-- {
					if stack[i].kind == "server" {
						serverOf[b.loc] = stack[i]
						break
					}
				}
			default:
				b.kind = "other"
			}
			stack = append(stack, b)
		case '}':
			flushDirective()
			if len(stack) > 0 {
				b := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if b.loc != nil {
					b.loc.dirs = b.dirs
				}
			}
		default:
			cur.WriteRune(r)
		}
	}
	var out []nginxLocation
	for _, l := range locs {
		if sb := serverOf[l]; sb != nil {
			l.server = sb.dirs
		}
		out = append(out, *l)
	}
	return out
}

func isRootOwnedServePath(p string) bool {
	for _, ok := range rootOwnedServePaths {
		if strings.HasPrefix(p, ok) {
			return true
		}
	}
	return false
}

// checkLocationsCheckLinks fails for every location serving a non-root-owned
// path without a disable_symlinks at location or server scope.
func checkLocationsCheckLinks(t *testing.T, mode, conf string) {
	t.Helper()
	for _, loc := range parseNginxLocations(conf) {
		for _, d := range []string{"root", "alias"} {
			args, ok := loc.dirs[d]
			if !ok || len(args) == 0 || isRootOwnedServePath(args[0]) {
				continue
			}
			_, atLoc := loc.dirs["disable_symlinks"]
			_, atServer := loc.server["disable_symlinks"]
			if !atLoc && !atServer {
				t.Errorf("%s: location %q serves %s %s with no disable_symlinks at location or server level", mode, loc.name, d, args[0])
			}
		}
	}
}

// templateConditionFields lists the fields the template branches on (if/with/
// range pipelines), from the parse tree, in every defined sub-template too.
func templateConditionFields(tmpl *template.Template) []string {
	seen := map[string]bool{}
	var walkPipe func(p *parse.PipeNode)
	var walkNode func(n parse.Node)
	var walkArg func(n parse.Node)
	walkArg = func(n parse.Node) {
		switch v := n.(type) {
		case *parse.FieldNode:
			if len(v.Ident) > 0 {
				seen[v.Ident[0]] = true
			}
		case *parse.PipeNode:
			walkPipe(v)
		case *parse.ChainNode:
			walkArg(v.Node)
		}
	}
	walkPipe = func(p *parse.PipeNode) {
		if p == nil {
			return
		}
		for _, c := range p.Cmds {
			for _, a := range c.Args {
				walkArg(a)
			}
		}
	}
	walkList := func(l *parse.ListNode) {
		if l != nil {
			for _, n := range l.Nodes {
				walkNode(n)
			}
		}
	}
	walkNode = func(n parse.Node) {
		switch v := n.(type) {
		case *parse.IfNode:
			walkPipe(v.Pipe)
			walkList(v.List)
			walkList(v.ElseList)
		case *parse.WithNode:
			walkPipe(v.Pipe)
			walkList(v.List)
			walkList(v.ElseList)
		case *parse.RangeNode:
			walkPipe(v.Pipe)
			walkList(v.List)
			walkList(v.ElseList)
		}
	}
	for _, tt := range tmpl.Templates() {
		if tt.Tree != nil {
			walkList(tt.Tree.Root)
		}
	}
	var out []string
	for f := range seen {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// templateModes returns the data values a template's own branches select:
// everything off, everything on, each branch field on alone, each off with the
// rest on, plus every combination of the named switches (with the other
// fields all off and all on).
func templateModes[T any](t *testing.T, base T, fields, switches []string) map[string]T {
	t.Helper()
	typ := reflect.TypeOf(base)
	settable := map[string]bool{}
	for _, f := range fields {
		if sf, ok := typ.FieldByName(f); ok && sf.IsExported() {
			settable[f] = true
		}
	}
	set := func(v *T, field string, on bool) {
		fv := reflect.ValueOf(v).Elem().FieldByName(field)
		switch fv.Kind() {
		case reflect.Bool:
			fv.SetBool(on)
		case reflect.String:
			if on {
				fv.SetString("x-" + strings.ToLower(field) + ".example.com")
			} else {
				fv.SetString("")
			}
		case reflect.Int:
			if on {
				fv.SetInt(1)
			} else {
				fv.SetInt(0)
			}
		case reflect.Slice:
			if on && fv.Type().Elem().Kind() == reflect.String {
				fv.Set(reflect.ValueOf([]string{"x.example.com"}))
			} else {
				fv.Set(reflect.Zero(fv.Type()))
			}
		}
	}
	names := make([]string, 0, len(settable))
	for f := range settable {
		names = append(names, f)
	}
	sort.Strings(names)
	modes := map[string]T{}
	build := func(name string, on func(string) bool) {
		v := base
		for _, f := range names {
			set(&v, f, on(f))
		}
		modes[name] = v
	}
	build("all-off", func(string) bool { return false })
	build("all-on", func(string) bool { return true })
	for _, f := range names {
		f := f
		build("only-"+f, func(g string) bool { return g == f })
		build("all-but-"+f, func(g string) bool { return g != f })
	}
	var sw []string
	for _, s := range switches {
		if settable[s] {
			sw = append(sw, s)
		}
	}
	for mask := 0; mask < 1<<len(sw); mask++ {
		for _, rest := range []bool{false, true} {
			on := map[string]bool{}
			name := "switch-"
			for i, s := range sw {
				on[s] = mask&(1<<i) != 0
				if on[s] {
					name += s + "+"
				}
			}
			if rest {
				name += "/rest-on"
			}
			rest := rest
			build(name, func(g string) bool {
				if v, ok := on[g]; ok {
					return v
				}
				return rest
			})
		}
	}
	return modes
}

func renderTemplateData(t *testing.T, tmpl *template.Template, data any) string {
	t.Helper()
	var b bytes.Buffer
	if err := tmpl.Execute(&b, data); err != nil {
		t.Fatalf("render: %v", err)
	}
	return b.String()
}

func sliceHas(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func TestVhostSweep_DomainLocationsCheckLinkOwners(t *testing.T) {
	tmpl := template.Must(template.New("vhost").Parse(vhostTemplate))
	fields := templateConditionFields(tmpl)
	for _, must := range []string{"IsEnabled", "RedirectHTTPS", "ServeHTTPS", "RootOverridden", "PreviewHost", "DefaultPage", "HasPHP"} {
		if !sliceHas(fields, must) {
			t.Fatalf("branch walker lost %s: got %v", must, fields)
		}
	}
	base := canonicalCacheVhostData()
	base.SSLCertPath, base.SSLKeyPath = "/etc/ssl/x/fullchain.pem", "/etc/ssl/x/privkey.pem"
	modes := templateModes(t, base, fields, []string{"IsEnabled", "RedirectHTTPS", "ServeHTTPS", "RootOverridden"})
	if len(modes) < 20 {
		t.Fatalf("only %d modes built", len(modes))
	}
	sawRedirectACME := false
	for name, vd := range modes {
		out := renderTemplateData(t, tmpl, vd)
		checkLocationsCheckLinks(t, "domain/"+name, out)
		if vd.IsEnabled && vd.RedirectHTTPS {
			sawRedirectACME = true
		}
	}
	if !sawRedirectACME {
		t.Fatal("no mode rendered the redirect branch")
	}
}

// The :80 ACME location and the mail @acme_docroot location serve a tenant
// docroot on their own, so each carries `disable_symlinks if_not_owner;`
// without from=: a later edit cannot put from= back silently.
func TestVhostSweep_ACMEDocrootLocationsCheckEveryComponent(t *testing.T) {
	assertNoFrom := func(mode string, loc nginxLocation) {
		t.Helper()
		args, ok := loc.dirs["disable_symlinks"]
		if !ok {
			t.Errorf("%s: location %q has no disable_symlinks", mode, loc.name)
			return
		}
		if strings.Join(args, " ") != "if_not_owner" {
			t.Errorf("%s: location %q has disable_symlinks %q, want exactly `if_not_owner` (no from=)", mode, loc.name, strings.Join(args, " "))
		}
	}
	tmpl := template.Must(template.New("vhost").Parse(vhostTemplate))
	for _, redirect := range []bool{true, false} {
		vd := canonicalCacheVhostData()
		vd.ServeHTTPS, vd.RedirectHTTPS = true, redirect
		vd.SSLCertPath, vd.SSLKeyPath = "/etc/ssl/x/fullchain.pem", "/etc/ssl/x/privkey.pem"
		found := false
		for _, loc := range parseNginxLocations(port80Block(renderTemplateData(t, tmpl, vd))) {
			if strings.Contains(loc.name, "acme-challenge") {
				found = true
				assertNoFrom("domain :80", loc)
			}
		}
		if !found {
			t.Fatalf("redirect=%v: no ACME location on :80", redirect)
		}
	}

	mt := template.Must(template.New("mailvhost").Parse(mailVhostTemplate))
	p := mailVhostParams("example.com")
	p.DocRoot = "/home/u/public_html/example.com"
	found := false
	for _, loc := range parseNginxLocations(renderTemplateData(t, mt, p)) {
		if loc.name == "@acme_docroot" {
			found = true
			assertNoFrom("mail", loc)
		}
	}
	if !found {
		t.Fatal("mail vhost with a docroot has no @acme_docroot location")
	}
}

func TestVhostSweep_MailLocationsCheckLinkOwners(t *testing.T) {
	tmpl := template.Must(template.New("mailvhost").Parse(mailVhostTemplate))
	fields := templateConditionFields(tmpl)
	for _, must := range []string{"DocRoot", "IsPanelPrimary", "ChallengeOnly", "NoWebmail", "Exchange"} {
		if !sliceHas(fields, must) {
			t.Fatalf("branch walker lost %s: got %v", must, fields)
		}
	}
	base := mailVhostParams("example.com")
	modes := templateModes(t, base, fields, []string{"DocRoot", "IsPanelPrimary", "ChallengeOnly", "NoWebmail"})
	sawDocroot := false
	for name, p := range modes {
		if p.DocRoot != "" {
			p.DocRoot = "/home/u/public_html/example.com"
			sawDocroot = true
		}
		checkLocationsCheckLinks(t, "mail/"+name, renderTemplateData(t, tmpl, p))
	}
	if !sawDocroot {
		t.Fatal("no mode rendered the docroot branch")
	}
}

func TestVhostSweep_DockerAppLocationsCheckLinkOwners(t *testing.T) {
	tmpl := template.Must(template.New("dockerappvhost").Parse(dockerAppVhostTemplate))
	fields := templateConditionFields(tmpl)
	modes := templateModes(t, dockerAppVhostApplyParams{DomainName: "app.example.com", Upstream: "http://127.0.0.1:9000"}, fields, []string{"Websocket"})
	for name, p := range modes {
		checkLocationsCheckLinks(t, "docker/"+name, renderTemplateData(t, tmpl, p))
	}
}

// The scanner itself: a location with a tenant root and no check is seen as
// such, and a server-level check is attributed to its locations.
func TestVhostSweep_ScannerSeesUncheckedAndServerLevel(t *testing.T) {
	locs := parseNginxLocations("server { location /a/ { root /home/u/x; } }")
	if len(locs) != 1 || locs[0].dirs["root"][0] != "/home/u/x" {
		t.Fatalf("scanner lost the location: %+v", locs)
	}
	if _, ok := locs[0].dirs["disable_symlinks"]; ok {
		t.Fatal("scanner invented a disable_symlinks")
	}
	for _, l := range parseNginxLocations("server { disable_symlinks if_not_owner; location /a/ { root /home/u/x; } }") {
		if _, ok := l.server["disable_symlinks"]; !ok {
			t.Fatalf("server-level disable_symlinks not seen for %q", l.name)
		}
	}
}

// assertNoFromArg fails for any disable_symlinks, at location or server level,
// that carries a from= argument: from= leaves the named path prefix, the
// docroot itself included, unchecked.
func assertNoFromArg(t *testing.T, mode, conf string) {
	t.Helper()
	for _, loc := range parseNginxLocations(conf) {
		for scope, dirs := range map[string]map[string][]string{"location": loc.dirs, "server": loc.server} {
			for _, a := range dirs["disable_symlinks"] {
				if strings.HasPrefix(a, "from=") {
					t.Errorf("%s: %s-level disable_symlinks for %q carries %s", mode, scope, loc.name, a)
				}
			}
		}
	}
}

// Every rendered mode of the domain, mail and docker app templates: no
// disable_symlinks, at location or server level, carries a from= argument.
func TestVhostSweep_NoDisableSymlinksCarriesFromArg(t *testing.T) {
	n := 0
	vt := template.Must(template.New("vhost").Parse(vhostTemplate))
	vbase := canonicalCacheVhostData()
	vbase.SSLCertPath, vbase.SSLKeyPath = "/etc/ssl/x/fullchain.pem", "/etc/ssl/x/privkey.pem"
	for name, vd := range templateModes(t, vbase, templateConditionFields(vt), []string{"IsEnabled", "RedirectHTTPS", "ServeHTTPS", "RootOverridden"}) {
		assertNoFromArg(t, "domain/"+name, renderTemplateData(t, vt, vd))
		n++
	}
	mt := template.Must(template.New("mailvhost").Parse(mailVhostTemplate))
	for name, p := range templateModes(t, mailVhostParams("example.com"), templateConditionFields(mt), []string{"DocRoot", "IsPanelPrimary", "ChallengeOnly", "NoWebmail"}) {
		if p.DocRoot != "" {
			p.DocRoot = "/home/u/public_html/example.com"
		}
		assertNoFromArg(t, "mail/"+name, renderTemplateData(t, mt, p))
		n++
	}
	dt := template.Must(template.New("dockerappvhost").Parse(dockerAppVhostTemplate))
	for name, p := range templateModes(t, dockerAppVhostApplyParams{DomainName: "app.example.com", Upstream: "http://127.0.0.1:9000"}, templateConditionFields(dt), []string{"Websocket"}) {
		assertNoFromArg(t, "docker/"+name, renderTemplateData(t, dt, p))
		n++
	}
	if n < 30 {
		t.Fatalf("only %d modes swept", n)
	}
}
