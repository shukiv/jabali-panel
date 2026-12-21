package commands

import (
	"strings"
	"testing"
)

const (
	evilScript = `<script src="https://cdn.bad.example/a.js"></script>`
	evilFrame  = `<iframe src="//bad.example/x" width="1"></iframe>`
)

func TestWPCleanHTML_Removes(t *testing.T) {
	cases := []struct {
		name, in, want string
		removed        int
	}{
		{"plain", "before " + evilScript + " after", "before  after", 1},
		{"uppercase tags", `a<SCRIPT type="x" SRC="HTTPS://CDN.BAD.EXAMPLE/a.js"></SCRIPT>b`, "ab", 1},
		{"unquoted src", `a<script src=https://bad.example/a.js></script>b`, "ab", 1},
		{"single quotes", `a<script src='http://bad.example/a.js'></script>b`, "ab", 1},
		{"entity in src", `a<script src="https://bad.example/a.js?x=1&amp;y=2"></script>b`, "ab", 1},
		{"entity-encoded host", `a<script src="https://bad&#46;example/a.js"></script>b`, "ab", 1},
		{"protocol-relative iframe", "a" + evilFrame + "b", "ab", 1},
		{"iframe with content", `a<iframe src="https://bad.example/">text <b>in</b> it</iframe>b`, "ab", 1},
		{"port and path", `a<script src="https://bad.example:8443/x/a.js"></script>b`, "ab", 1},
		{"script with a body", `a<script src="https://bad.example/a.js">var x = "</div>";</script>b`, "ab", 1},
		{"self-closing form", `a<script src="https://bad.example/a.js" /></script>b`, "ab", 1},
		{"first of two src attributes", `a<script src="https://bad.example/a.js" src="https://example.com/a.js"></script>b`, "ab", 1},
		{"two elements", "a" + evilScript + "b" + evilFrame + "c", "abc", 2},
		{"at the start", evilScript + "tail", "tail", 1},
		{"at the end", "head" + evilScript, "head", 1},
		{"only the element", evilScript, "", 1},
		{"own script kept, other removed",
			`<script src="https://example.com/own.js"></script>` + evilScript, `<script src="https://example.com/own.js"></script>`, 1},
		{"gutenberg block", "<!-- wp:html -->\n" + evilScript + "\n<!-- /wp:html -->", "<!-- wp:html -->\n\n<!-- /wp:html -->", 1},
		{"crlf and emoji around", "line\r\n\U0001F600" + evilScript + "\U0001F4A9\r\nnext\r\n", "line\r\n\U0001F600\U0001F4A9\r\nnext\r\n", 1},
		{"invalid utf-8 around", "a\xff\xfe" + evilScript + "\xc3(b", "a\xff\xfe\xc3(b", 1},
		{"iframe without its end tag", `a<iframe src="https://bad.example/">tail text`, "atail text", 1},
		{"protocol-relative script", `a<script src="//bad.example/a.js"></script>b`, "ab", 1},
		{"text that only looks like the end of a comment", `a --` + evilScript + `> b`, "a --> b", 1},
		{"after an unclosed iframe the rest is read again",
			`a<iframe src="https://bad.example/">t` + evilScript + "z", "atz", 2},
	}
	for _, c := range cases {
		res := wpCleanHTML([]byte(c.in), "example.com")
		if string(res.out) != c.want || res.removed != c.removed || res.unclosed || res.unread {
			t.Errorf("%s:\n got %q (removed %d, unclosed %v, unread %v)\nwant %q (removed %d)",
				c.name, res.out, res.removed, res.unclosed, res.unread, c.want, c.removed)
		}
	}
}

func TestWPCleanHTML_LeavesAlone(t *testing.T) {
	cases := map[string]string{
		"inline script":                       `a<script>eval(atob("x"))</script>b`,
		"own domain":                          `<script src="https://example.com/a.js"></script>`,
		"own www twin":                        `<script src="https://WWW.Example.com:443/a.js"></script><iframe src="//www.example.com/"></iframe>`,
		"relative src":                        `<script src="/wp-includes/js/a.js"></script><iframe src="page.html"></iframe>`,
		"data src":                            `<iframe src="data:text/html,hi"></iframe>`,
		"inside a comment":                    "<!-- " + evilScript + " -->",
		"inside a textarea":                   "<textarea>" + evilScript + "</textarea>",
		"inside a block comment's attributes": `<!-- wp:html {"x":"` + evilScript + `"} -->` + "\n<p>x</p>\n<!-- /wp:html -->",
		"inside a title":                      "<title>" + evilFrame + "</title>",
		// Not what the scan's script pattern matches (it wants http:, https: or //).
		"script src entity-encoded": `<script src="&#104;ttps://bad.example/a.js"></script>`,
		"a host that is an address": `<script src="https://[2001:db8::1]/a.js"></script>`,
		"a host with other letters": `<script src="https://bad_host.example/a.js"></script><iframe src="//bäd.example/"></iframe>`,
		// The tag is inside what a browser reads as a comment.
		"after an unfinished comment start": `<!-` + evilScript + `- x -->`,
		"before the end of a comment":       `<!-- a --` + evilScript + `> b`,
		// A browser uses the first of two src attributes; so does the cleanup.
		"second src is external":        `<script src="https://example.com/a.js" src="https://bad.example/a.js"></script>`,
		"user name in src":              `<script src="https://example.com@bad.example/a.js"></script>`,
		"backslash in src":              `<script src="https://bad.example\@example.com/a.js"></script>`,
		"space in src":                  `<script src=" https://bad.example/a.js"></script>`,
		"newline in src":                "<script src=\"https://bad\n.example/a.js\"></script>",
		"no host":                       `<iframe src="https:///x"></iframe>`,
		"json-escaped markup":           `{"html":"<script src=\"https:\/\/bad.example\/a.js\"><\/script>"}`,
		"unclosed iframe on own domain": `a<iframe src="https://example.com/">` + evilScript,
		"plain text":                    "nothing here at all",
		"empty":                         "",
	}
	for name, in := range cases {
		res := wpCleanHTML([]byte(in), "example.com")
		if string(res.out) != in || res.removed != 0 || res.first != -1 {
			t.Errorf("%s: got %q (removed %d, first %d), want it unchanged", name, res.out, res.removed, res.first)
		}
	}
}

func TestWPCleanHTML_UnclosedScript(t *testing.T) {
	in := "a" + evilScript + `b<script src="https://bad.example/b.js">` + evilFrame
	res := wpCleanHTML([]byte(in), "example.com")
	if !res.unclosed {
		t.Error("an unclosed script was not reported")
	}
	// The closed element before it goes; the unclosed script and all after stay.
	if want := `ab<script src="https://bad.example/b.js">` + evilFrame; string(res.out) != want || res.removed != 1 {
		t.Errorf("got %q (removed %d), want %q", res.out, res.removed, want)
	}
	only := wpCleanHTML([]byte(`<script src="https://bad.example/b.js">`), "example.com")
	if !only.unclosed || only.removed != 0 {
		t.Errorf("a lone unclosed script: %+v", only)
	}
}

// A cut must not make markup of the text around it: then nothing is cut.
func TestWPCleanHTML_NoNewMarkup(t *testing.T) {
	for name, in := range map[string]string{
		"a new script":                     `<` + evilScript + `script>alert(1)</script>`,
		"a new script, same tag names":     `<` + evilScript + `script>alert(1)//<script>x</script>`,
		"a new comment":                    `<` + evilScript + `!-- x -->`,
		"a new iframe":                     `<` + evilScript + `iframe src="https://example.com/own">`,
		"a new tag after a removed iframe": `<` + evilFrame + `img src=x onerror=alert(1)>`,
		"a new end tag":                    `<div><` + evilScript + `/div>x`,
		"markup an unclosed iframe held":   `a<iframe src="https://bad.example/">tail <b>x</b>`,
		"a script an unclosed iframe held": `<iframe src="https://bad.example/"><script>alert(1)</script>`,
	} {
		res := wpCleanHTML([]byte(in), "example.com")
		if !res.joined || string(res.out) != in || res.removed != 0 || res.first != -1 || len(res.hosts) != 1 {
			t.Errorf("%s: got %q (joined %v, removed %d, first %d, hosts %v), want it unchanged and joined",
				name, res.out, res.joined, res.removed, res.first, res.hosts)
		}
	}
}

// With a host, only the elements on that host go; hosts lists them all.
func TestWPCleanHTML_OneHost(t *testing.T) {
	tube := `<iframe src="https://WWW.YouTube.com/embed/x"></iframe>`
	in := "a" + evilScript + "b" + tube + "c" + evilFrame
	all := wpCleanHTML([]byte(in), "example.com")
	if string(all.out) != "abc" || strings.Join(all.hosts, " ") != "cdn.bad.example youtube.com bad.example" {
		t.Errorf("all hosts: %q %v", all.out, all.hosts)
	}
	for host, want := range map[string]string{
		"youtube.com":     "a" + evilScript + "bc" + evilFrame,
		"cdn.bad.example": "ab" + tube + "c" + evilFrame,
		"bad.example":     "a" + evilScript + "b" + tube + "c",
		"other.example":   in,
	} {
		res := wpCleanHTML([]byte(in), "example.com", host)
		if string(res.out) != want || len(res.hosts) != 3 || res.joined {
			t.Errorf("%s: got %q (hosts %v)", host, res.out, res.hosts)
		}
	}
}

// Every byte outside the removed elements stays, and first is where the
// first cut was.
func TestWPCleanHTML_OtherBytesKept(t *testing.T) {
	var all strings.Builder
	for i := 0; i < 256; i++ {
		if i != '<' && i != '&' { // no markup of its own
			all.WriteByte(byte(i))
		}
	}
	head, tail := all.String()+"\r\n", "\r\n\U0001F600"+all.String()
	res := wpCleanHTML([]byte(head+evilScript+tail), "www.example.com")
	if string(res.out) != head+tail {
		t.Errorf("bytes outside the element changed:\n got %q\nwant %q", res.out, head+tail)
	}
	if res.first != len(head) {
		t.Errorf("first = %d, want %d", res.first, len(head))
	}
}

func TestWPIsSerialized(t *testing.T) {
	// WordPress's own cases (tests/phpunit/tests/functions/maybeSerialize.php).
	yes := []string{
		"a:0:{}",
		"a:7:{i:0;i:1;i:1;i:1;i:2;i:2;i:3;i:3;i:4;i:5;i:5;i:8;i:6;i:13;}",
		`O:8:"stdClass":0:{}`,
		`O:8:"stdClass":2:{s:4:"test";b:1;s:1:"0";s:1:"1";}`,
		"N;",
		"b:1;",
		"b:0;",
		"i:-1;",
		"d:1.1;",
		`s:30:"this string will be serialized";`,
		"s:3:\"a\nb\";",
		`   s:25:"this string is serialized";   `,
		// Beyond that list: what the function's branches accept.
		`E:7:"Foo:bar";`,
		"d:1.5E+25;",
		"\t\n\v\x00N;\r ",
		`s:9:"<script>";`,
	}
	no := []string{
		"a string",
		"a\nb",
		"garbage:a:0:garbage;",
		"s:4:test;",
		"s:3",
		`s!3:"foo";`,
		`s:3:"foo"`,
		"",
		"N",
		"i:25",
		"i:abc;",
		"b:1;x",
		"x:1:{}",
		`{"a":1}`,
		"<p>a:b;</p>",
		`s:x:"foo";`,
	}
	for _, s := range yes {
		if !wpIsSerialized([]byte(s)) {
			t.Errorf("%q: want serialized", s)
		}
	}
	for _, s := range no {
		if wpIsSerialized([]byte(s)) {
			t.Errorf("%q: want not serialized", s)
		}
	}
}
