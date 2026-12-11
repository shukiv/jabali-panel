package commands

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	// mainFuncRe locates the start of main() in install.sh.
	mainFuncRe = regexp.MustCompile(`(?m)^main\(\) \{`)

	// installCallRe matches a call inside main(), with or without the
	// run_if_module <module> prefix and with or without a trailing comment,
	// and captures the function name.
	installCallRe = regexp.MustCompile(`(?m)^[[:space:]]+(?:run_if_module [a-z_]+ )?([a-z_][a-z0-9_]*)[[:space:]]*(?:#.*)?$`)

	// repoInstallRefRe matches a read of the repo's install/ tree, which does
	// not exist until clone_or_update_repo has run: $REPO_DIR/install/,
	// ${REPO_DIR}/install/ and ${REPO_DIR:-/opt/jabali-panel}/install/.
	repoInstallRefRe = regexp.MustCompile(`\$\{?REPO_DIR(?::-[^}]*)?\}?/install/`)

	// heredocStartRe matches a heredoc start (<<TAG, <<'TAG', <<"TAG", <<-TAG)
	// and captures the dash and the terminator.
	heredocStartRe = regexp.MustCompile(`<<(-?)[[:space:]]*['"]?([A-Za-z_][A-Za-z0-9_]*)['"]?`)
)

// TestNoRepoDirReadsBeforeClone pins an ordering rule that install.sh states in
// a comment but had no enforcement behind it:
//
//	install_apparmor and install_aide run AFTER clone_or_update_repo because
//	both functions source profile/unit files from $REPO_DIR/install/; on a
//	fresh install that directory does not exist until the repo is cloned.
//
// Four other functions read the same tree and were called before the clone.
// Each guards its sources with a `_warn` and `return 0`, so a fresh install
// finished green having silently shipped none of them. Confirmed absent on a
// host installed from a release build:
//
//	/etc/logrotate.d/jabali                            (panel, agent and
//	                                                    bulwark logs never
//	                                                    rotate)
//	/etc/systemd/system/jabali-notify@.service         (8 OnFailure drop-ins
//	                                                    reference it; systemd
//	                                                    logged 21 "Unit not
//	                                                    found" errors in one
//	                                                    boot, so no
//	                                                    service-down
//	                                                    notification can fire)
//	/usr/local/bin/jabali-notify-onfailure
//	/etc/crowdsec/acquis.d/jabali-panel.yaml           (panel-api's own logs
//	                                                    are never ingested, so
//	                                                    the JAB-106
//	                                                    kratos_flow_rate_limited
//	                                                    marker is unreachable)
//	/etc/crowdsec/parsers/s01-parse/jabali-panel-kratos.yaml
//	  plus the whole install/crowdsec/stalwart/ tree
//
// A commit already exists that re-runs two of these during `jabali update`,
// which repairs an upgraded host and leaves a fresh one broken. This asserts
// the ordering instead, so the gap cannot reappear via a newly added call.
func TestNoRepoDirReadsBeforeClone(t *testing.T) {
	t.Parallel()

	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "install.sh"))
	if err != nil {
		t.Fatalf("read install.sh: %v", err)
	}
	script := string(raw)

	loc := mainFuncRe.FindStringIndex(script)
	if loc == nil {
		t.Fatal("could not find main() in install.sh")
	}
	body := script[loc[1]:]

	// Everything in main() up to the clone runs without $REPO_DIR/install/.
	cloneIdx := strings.Index(body, "\n  clone_or_update_repo\n")
	if cloneIdx < 0 {
		t.Fatal("could not find the clone_or_update_repo call in main() — " +
			"if it was renamed this test needs updating, and the ordering rule " +
			"it protects still applies")
	}
	preClone := body[:cloneIdx]
	postClone := body[cloneIdx:]

	// A function called on both sides of the clone is fine: the pre-clone call
	// does whatever does not need the repo, and the post-clone call fills in
	// the rest. install_crowdsec_appsec is deliberately built this way — the
	// early call installs the binary, the later one renders the acquis that
	// lives in $REPO_DIR (GH #109). Its artifacts are present on a fresh host,
	// which is the evidence that the second call really does heal it.
	calledAfterClone := map[string]bool{}
	for _, m := range installCallRe.FindAllStringSubmatch(postClone, -1) {
		calledAfterClone[m[1]] = true
	}

	code := map[string]string{}
	for name, body := range installShFunctionBodies(script) {
		code[name] = installShCode(body)
	}

	seen := map[string]bool{}
	checked := 0
	for _, m := range installCallRe.FindAllStringSubmatch(preClone, -1) {
		name := m[1]
		if seen[name] {
			continue
		}
		seen[name] = true
		if calledAfterClone[name] {
			continue
		}
		if _, ok := code[name]; !ok {
			// Not a function defined in install.sh (a builtin, a variable
			// assignment that looks like a call, etc.).
			continue
		}
		checked++
		// Follow the functions it calls too: install_malware_stack's YARA
		// build helper and the nginx Host check (called inside
		// install_crowdsec_nginx_bouncer) slipped past a direct-body check.
		if chain := repoInstallReader(name, code, calledAfterClone, map[string]bool{}); chain != "" {
			t.Errorf("%s is called before clone_or_update_repo but reads "+
				"$REPO_DIR/install/. On a fresh install that path does not "+
				"exist yet: the function either dies (a bare `install`) or "+
				"warns and returns 0, so the host runs without the files until "+
				"its first update. Move the call to after clone_or_update_repo, "+
				"or call it there as well.", chain)
		}
	}

	if checked == 0 {
		t.Fatal("resolved no install.sh functions from main()'s pre-clone " +
			"section — the call or definition pattern has drifted and this " +
			"test is no longer checking anything")
	}
}

// installShFunctionBodies maps every top-level `name() {` in install.sh to its
// body, verbatim, ending at the first line that is exactly "}" outside a
// heredoc. install.sh consistently closes top-level functions in column 0,
// which makes that terminator reliable without needing to balance braces; a
// heredoc can hold a column-0 "}" of its own (the example YARA rule in
// install_malware_stack does), so heredoc lines never end a body.
func installShFunctionBodies(script string) map[string]string {
	defRe := regexp.MustCompile(`(?m)^([a-z_][a-z0-9_]*)\(\)[[:space:]]*\{$`)
	out := map[string]string{}
	for _, m := range defRe.FindAllStringSubmatchIndex(script, -1) {
		name := script[m[2]:m[3]]
		rest := script[m[1]:]
		out[name] = rest[:installShBodyEnd(rest)]
	}
	return out
}

// installShBodyEnd returns the offset of the newline before the "}" line that
// closes the function whose body starts rest, or len(rest).
func installShBodyEnd(rest string) int {
	tag, dash := "", false
	for off := 0; off < len(rest); {
		line, next := rest[off:], len(rest)
		if nl := strings.IndexByte(line, '\n'); nl >= 0 {
			line, next = line[:nl], off+nl+1
		}
		switch {
		case tag != "":
			if heredocEnds(line, tag, dash) {
				tag = ""
			}
		case off > 0 && line == "}":
			return off - 1
		case !strings.HasPrefix(strings.TrimSpace(line), "#"):
			if hm := heredocStartRe.FindStringSubmatch(line); hm != nil {
				tag, dash = hm[2], hm[1] == "-"
			}
		}
		off = next
	}
	return len(rest)
}

func heredocEnds(line, tag string, dash bool) bool {
	if dash {
		line = strings.TrimLeft(line, "\t")
	}
	return line == tag
}

// installShCode is a function body without its heredoc contents and comment
// lines: the commands it runs. A heredoc's text is data written to a file, and
// a comment that names a function or $REPO_DIR is not a call or a read.
func installShCode(body string) string {
	var b strings.Builder
	tag, dash := "", false
	for _, line := range strings.Split(body, "\n") {
		if tag != "" {
			if heredocEnds(line, tag, dash) {
				tag = ""
			}
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if hm := heredocStartRe.FindStringSubmatch(line); hm != nil {
			tag, dash = hm[2], hm[1] == "-"
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// cmdPosRe captures a word in command position: at the start of a line or
// after ; & | ( ! or a then/do/else/if/elif/while/until keyword.
var cmdPosRe = regexp.MustCompile(`(?m)(?:^|[;&|(!]|\b(?:then|do|else|if|elif|while|until)\b)[[:space:]]*([a-z_][a-z0-9_]*)`)

// repoInstallReader returns the call chain through which name() reads
// $REPO_DIR/install/ — directly or through an install.sh function it calls that
// main() does not also call after the clone (exempt) — or "" when it doesn't.
func repoInstallReader(name string, code map[string]string, exempt, seen map[string]bool) string {
	if seen[name] {
		return ""
	}
	seen[name] = true
	body := code[name]
	if repoInstallRefRe.MatchString(body) {
		return name + "()"
	}
	for _, m := range cmdPosRe.FindAllStringSubmatch(body, -1) {
		callee := m[1]
		if callee == name || exempt[callee] {
			continue
		}
		if _, ok := code[callee]; !ok {
			continue
		}
		if chain := repoInstallReader(callee, code, exempt, seen); chain != "" {
			return name + "() -> " + chain
		}
	}
	return ""
}
