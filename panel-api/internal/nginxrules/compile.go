// Package nginxrules compiles the structured NginxRule entries on a
// Domain into nginx directive strings that sit inside the server {}
// block. See the validator in internal/api for input constraints.
//
// Unknown rule types are silently skipped so an older panel build
// against a newer DB row never hard-fails nginx -t; the tradeoff is
// you won't see an error, just a missing directive.
package nginxrules

import (
	"fmt"
	"log/slog"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/frontcontroller"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// namesPanelVariable reports whether s refers to a variable the panel defines
// itself ($jabali_..., also written ${jabali_...}). A variable lives for the
// whole nginx config, so a rule of one domain naming it breaks nginx -t once
// the site that defines it is gone. Rows do not record who wrote them, so the
// check applies to every row; built-ins such as $request_uri and $1 are fine.
func namesPanelVariable(s string) bool {
	s = strings.ToLower(s)
	return strings.Contains(s, "$jabali_") || strings.Contains(s, "${jabali_")
}

// aliasPaths keeps the prefix location and its target consistent when either ends in a slash.
func aliasPaths(location, target string) (string, string) {
	locSlash, targetSlash := strings.HasSuffix(location, "/"), strings.HasSuffix(target, "/")
	if locSlash && !targetSlash {
		target += "/"
	} else if targetSlash && !locSlash {
		location += "/"
	}
	return location, target
}

func Compile(d *models.Domain) string {
	if d == nil {
		return ""
	}
	rules := reverseProxyRules(d)
	if len(rules) == 0 {
		return ""
	}
	var b strings.Builder
	for _, r := range rules {
		switch r.Type {
		case "custom_header":
			if !ValidHeaderName(r.Name) {
				slog.Error("nginx custom header rule skipped: invalid header name", "domain", d.Name)
				continue
			}
			if namesPanelVariable(r.Value) {
				slog.Error("nginx custom header rule skipped: value names a panel variable", "domain", d.Name, "rule", r.Type, "field", "value")
				continue
			}
			alwaysSuffix := ""
			if r.Always != nil && *r.Always {
				alwaysSuffix = " always"
			}
			fmt.Fprintf(&b, "    add_header %s %s%s;\n",
				r.Name, quoteNginxString(r.Value), alwaysSuffix)

		case "rewrite":
			if namesPanelVariable(r.Replacement) {
				slog.Error("nginx rewrite rule skipped: replacement names a panel variable", "domain", d.Name, "rule", r.Type, "field", "replacement")
				continue
			}
			flag := r.Flag
			if flag == "" {
				flag = "last"
			}
			// Quote the MATCH pattern, not just the replacement. The pattern
			// is tenant-controlled and was previously rendered as a bare
			// token, so a `;` or whitespace inside it would terminate the
			// rewrite directive and let the remainder inject sibling
			// directives into the vhost (e.g. a `location { proxy_pass … }`
			// past the JAB-65 SSRF guard). Quoting makes `;`, whitespace, `{`
			// and `}` inert inside a single token. nginx un-escapes `\\`→`\`
			// inside the quotes, so quoteNginxString's backslash-doubling
			// round-trips regex escapes (`\.`, `\d`) exactly (verified on
			// nginx 1.24), and it also fixes a latent break: an unquoted
			// `{n,m}` quantifier terminates the token and fails `nginx -t`.
			// GH #1624 hardening.
			fmt.Fprintf(&b, "    rewrite %s %s %s;\n",
				quoteNginxString(r.Pattern), quoteNginxString(r.Replacement), flag)

		case "proxy_pass":
			// Prepend ^~ so this location wins over regex matchers
			// (the per-vhost static-asset block at the bottom of the
			// template that 30d-caches *.css/*.js/etc.). Without it
			// /assets/foo.css goes to try_files in the empty docroot
			// instead of the upstream -- Gitea + every other proxied
			// app's bundled assets came back 404.
			//
			// Upload-safe defaults (GH#172): proxied apps (ownCloud,
			// dailytxt, ...) were failing file uploads because the
			// template carried none of the streaming/keepalive
			// directives. We bake the safe ones into EVERY proxy block:
			//   - proxy_http_version 1.1 + Connection "" -> upstream
			//     keepalive (instead of HTTP/1.0 close-per-request)
			//   - proxy_request_buffering off -> stream large bodies to
			//     the upstream instead of spooling to a temp file
			//   - default 300s connect/send/read timeouts so long
			//     uploads / slow apps don't 504
			// The request-body SIZE cap comes from the http{}-scope
			// client_max_body_size set by Server Settings -> Nginx
			// (default 512m); admins raise it there for big-upload apps.
			// proxy_buffering stays ON (default) -- disabling it is an
			// opt-in concern, not a safe default.
			fmt.Fprintf(&b,
				"    location ^~ %s {\n"+
					"        proxy_pass %s;\n"+
					"        proxy_http_version 1.1;\n"+
					"        proxy_set_header Host $host;\n"+
					"        proxy_set_header X-Real-IP $remote_addr;\n"+
					"        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;\n"+
					"        proxy_set_header X-Forwarded-Proto $scheme;\n"+
					"        proxy_request_buffering off;\n",
				quoteNginxLocation(r.Path), r.Target)
			if r.Websocket != nil && *r.Websocket {
				b.WriteString("        proxy_set_header Upgrade $http_upgrade;\n")
				b.WriteString("        proxy_set_header Connection \"upgrade\";\n")
			} else {
				// Empty Connection header lets nginx keep the upstream
				// connection alive across requests (HTTP/1.1 keepalive).
				b.WriteString("        proxy_set_header Connection \"\";\n")
			}
			readTimeout := r.ReadTimeout
			if readTimeout == "" {
				readTimeout = "300s"
			}
			b.WriteString("        proxy_connect_timeout 300s;\n")
			b.WriteString("        proxy_send_timeout 300s;\n")
			fmt.Fprintf(&b, "        proxy_read_timeout %s;\n", readTimeout)
			b.WriteString("    }\n")

		case "ip_access":
			// GH #2997: not a location. A `location /` here drops the vhost
			// template's own `location /` and every PHP location. It travels to
			// the agent as its own param (IPAccess below); the agent renders a
			// request-wide geo + map check instead.
		case "php_setting":
			// A rule stored before the validator refused it (sensitive
			// directive, newline in the value) is skipped, not rendered.
			if why := PHPSettingRefusal(r.Name, r.Value); why != "" {
				slog.Warn("nginx rules: php_setting rule skipped", "domain", d.Name, "reason", why)
				continue
			}
			// Injected via fastcgi_param so it reaches PHP-FPM.
			fmt.Fprintf(&b,
				"    fastcgi_param PHP_VALUE %s;\n",
				quoteNginxString(r.Name+"="+r.Value))

		case "static_alias":
			// Serve a filesystem dir (framework STATIC_ROOT) directly from nginx.
			// ^~ so it beats the template's regex asset-cache block; the alias +
			// target are constrained to /home/ by the validator (no traversal /
			// system paths). Long-cache immutable static assets.
			if err := ValidAliasTarget(r.Target); err != nil {
				slog.Error("nginx rules: alias rule skipped", "domain", d.Name, "type", r.Type, "reason", err.Error())
				continue
			}
			locPath, target := aliasPaths(r.Path, r.Target)
			fmt.Fprintf(&b,
				"    location ^~ %s {\n"+
					"        alias %s;\n"+
					"        access_log off;\n"+
					"        expires 30d;\n"+
					"        add_header Cache-Control \"public\";\n"+
					"    }\n",
				quoteNginxLocation(locPath), target)

		case "media_alias":
			// Serve user-uploaded media (Django MEDIA_ROOT) directly from nginx
			// (GH #878). Same constraints as static_alias, but a SHORT cache with
			// revalidation: unlike hashed/immutable static assets, an upload can
			// be replaced at the same URL, so a 30-day immutable cache would serve
			// stale files.
			if err := ValidAliasTarget(r.Target); err != nil {
				slog.Error("nginx rules: alias rule skipped", "domain", d.Name, "type", r.Type, "reason", err.Error())
				continue
			}
			locPath, target := aliasPaths(r.Path, r.Target)
			fmt.Fprintf(&b,
				"    location ^~ %s {\n"+
					"        alias %s;\n"+
					"        access_log off;\n"+
					"        expires 1h;\n"+
					"        add_header Cache-Control \"public, must-revalidate\";\n"+
					"    }\n",
				quoteNginxLocation(locPath), target)

		case "max_upload_size":
			fmt.Fprintf(&b, "    client_max_body_size %s;\n", r.Size)

		case "deny_paths":
			// Block access to files by extension (GH #1624): sensitive files a
			// tenant migrated in — .env, .sql, .bak, .log, … The panel builds the
			// regex from the validated extension list (validateNginxRules enforces
			// [A-Za-z0-9]+ per extension), so there is no tenant-supplied regex to
			// inject. End-anchored + case-insensitive so `.ENV` is caught too.
			if alt := extensionAlternation(r.Extensions); alt != "" {
				fmt.Fprintf(&b,
					"    location ~* \\.(%s)$ {\n"+
						"        deny all;\n"+
						"    }\n", alt)
			}

		case "static_cache":
			// Long-cache static files by extension (GH #1624). Renders `expires`
			// ONLY: an `add_header` inside a location suppresses the server-scope
			// security headers the panel sets (JAB-70), and `expires` already
			// emits Cache-Control: max-age without that hazard. Same panel-built
			// regex as deny_paths.
			if alt := extensionAlternation(r.Extensions); alt != "" && r.Duration != "" {
				fmt.Fprintf(&b,
					"    location ~* \\.(%s)$ {\n"+
						"        expires %s;\n"+
						"    }\n", alt, r.Duration)
			}

		case "front_controller":
			// GH #1999: not a server-scope directive. It changes the fallback of
			// the vhost template's own `location /`, so it travels to the agent
			// as its own param (FrontController below). Rendering a second
			// `location /` here would make the agent drop its PHP locations
			// (RootOverridden).
		}
	}
	return b.String()
}

// FrontController returns the try_files fallback of the domain's front
// controller rule (GH #1999), e.g. "/index.php?mod=$uri&$args", or "" when the
// domain has none, so the agent keeps its default "/index.php?$query_string".
// A rule that fails the frontcontroller grammar is skipped like any other
// unrenderable rule: the API validates on save, and the agent validates the
// fallback again before it reaches the vhost.
func FrontController(d *models.Domain) string {
	if d == nil {
		return ""
	}
	for _, r := range d.NginxRules {
		if r.Type != "front_controller" {
			continue
		}
		if frontcontroller.Validate(r.Script, r.Query) != nil {
			return ""
		}
		return frontcontroller.Fallback(r.Script, r.Query)
	}
	return ""
}

// IPAccessRule is one ip_access rule as it travels to the agent (GH #2997).
type IPAccessRule struct {
	Path string   `json:"path"`
	Mode string   `json:"mode"`
	IPs  []string `json:"ips"`
}

// ValidIPAccessPath reports whether p may be stored as an ip_access path (the
// API boundary; stricter than what the render side tolerates for old rows). It
// must start with "/", stay within 255 bytes and carry no control character,
// double quote or backslash. Spaces are fine: the agent escapes the path.
func ValidIPAccessPath(p string) bool {
	if !strings.HasPrefix(p, "/") || len(p) > 255 {
		return false
	}
	for _, c := range p {
		if c < 0x20 || c == 0x7f || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

// IPAccess returns the domain's ip_access rules in stored order for the agent
// (GH #2997), or nil when there are none. The agent is the render authority and
// decides what to do with a bad row, so only two things are settled here: a
// mode other than "deny_list" is "allow_list" (the old Compile default, which
// fails closed), and an empty path is skipped. Every other path passes through
// unchanged, with its address list: old rows may hold a location modifier
// ("=/p", "^~/a", "~re") that the agent still honours.
func IPAccess(d *models.Domain) []IPAccessRule {
	if d == nil {
		return nil
	}
	var out []IPAccessRule
	for i, r := range d.NginxRules {
		if r.Type != "ip_access" {
			continue
		}
		if r.Path == "" {
			slog.Error("nginx rules: ip_access rule skipped", "domain_id", d.ID, "rule", i)
			continue
		}
		mode := "allow_list"
		if r.Mode == "deny_list" {
			mode = "deny_list"
		}
		out = append(out, IPAccessRule{Path: r.Path, Mode: mode, IPs: append([]string{}, r.IPs...)})
	}
	return out
}

// reverseProxyRules returns the domain's persisted NginxRules with the
// GH #1175 reverse-proxy entry synthesised in-memory when the domain
// carries a reverse_proxy_port. The synthesised rule is NEVER persisted:
// the NginxRules array is tenant-editable and goes through the JAB-65
// SSRF validator on every Rule Builder edit, so a stored loopback
// proxy_pass would either break subsequent tenant edits or become the
// exact seam an attacker probes to keep a 127.0.0.1 target while swapping
// the port. Re-deriving it here from the panel-owned column on every
// compile means it survives cert renewal and reconciler ticks by
// construction, and the tenant can neither delete nor repoint it.
//
// Defensive skip: if the tenant already has a root proxy_pass rule
// (path "/"), synthesising a second would emit a duplicate `location /`
// and fail nginx -t. The tenant's explicit rule wins; the create handler
// rejects the combination up front so this is belt-and-suspenders.
func reverseProxyRules(d *models.Domain) []models.NginxRule {
	if d.ReverseProxyPort == 0 {
		return d.NginxRules
	}
	for _, r := range d.NginxRules {
		if r.Type == "proxy_pass" && rootPath(r.Path) {
			return d.NginxRules
		}
	}
	ws := true
	synthetic := models.NginxRule{
		Type:      "proxy_pass",
		Path:      "/",
		Target:    fmt.Sprintf("http://127.0.0.1:%d", d.ReverseProxyPort),
		Websocket: &ws,
	}
	// Copy so append never mutates the domain's backing array.
	out := make([]models.NginxRule, 0, len(d.NginxRules)+1)
	out = append(out, d.NginxRules...)
	return append(out, synthetic)
}

// rootPath reports whether an nginx location path targets the site root.
func rootPath(p string) bool {
	p = strings.TrimSpace(p)
	return p == "/" || p == ""
}

// extensionAlternation lowercases, de-duplicates (preserving first-seen order)
// and joins a validated extension list into an nginx regex alternation body,
// e.g. ["ENV","sql","env"] -> "env|sql". The validator (validateNginxRules)
// guarantees each element is [A-Za-z0-9]+, so no element needs regex escaping
// and the result can never break out of the `\.( … )$` the caller wraps it in.
// Returns "" for an empty list so the caller emits no location block.
func extensionAlternation(exts []string) string {
	seen := make(map[string]struct{}, len(exts))
	out := make([]string, 0, len(exts))
	for _, e := range exts {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		if _, dup := seen[e]; dup {
			continue
		}
		seen[e] = struct{}{}
		out = append(out, e)
	}
	return strings.Join(out, "|")
}

func quoteNginxString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

func quoteNginxLocation(s string) string {
	// Also quote on `;`, `{`, `}`: a location path carrying them would otherwise
	// terminate the `location` line or open a block and let an (admin-only) rule
	// inject directives. Quoting makes them a literal, inert part of the prefix.
	if strings.ContainsAny(s, " \t\"'\\;{}") {
		return quoteNginxString(s)
	}
	return s
}
