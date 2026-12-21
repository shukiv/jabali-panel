package commands

// wordpress_db_clean_html.go: the text side of the WordPress database
// cleanup. wpCleanHTML cuts external <script src> and <iframe> elements out
// of a value; wpIsSerialized says whether an option value is PHP-serialized
// (those are never edited: a length inside would no longer match).

import (
	"bytes"
	"io"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

// wpCleanResult is what wpCleanHTML did to one value.
type wpCleanResult struct {
	out      []byte // the value without the removed elements
	removed  int    // elements cut out
	first    int    // offset of the first cut, in the old and the new value; -1 = none
	unclosed bool   // a <script> with no </script>: nothing after it was read
	unread   bool   // the value could not be read as HTML: nothing was cut
}

// wpCleanPatternFor returns the scan's pattern for an element.
func wpCleanPatternFor(tag string) *regexp.Regexp {
	label := "<script src=http"
	if tag == "iframe" {
		label = "<iframe"
	}
	for _, p := range wpDBPatterns {
		if p.label == label {
			return p.rx
		}
	}
	return regexp.MustCompile(`\z.`) // never matches: nothing is removed
}

// wpCleanSameSite says whether host is the site's own: domain or its www.
// twin, whatever the case.
func wpCleanSameSite(host, domain string) bool {
	norm := func(s string) string {
		return strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(s), "."), "www.")
	}
	return norm(host) == norm(domain)
}

// wpCleanExternalSrc says whether src is a plain absolute http(s) or
// protocol-relative URL on a host that is not the site's own. Anything
// unusual in it (a space or control character, a backslash, a user name)
// is not accepted: the element then stays for a person to look at.
func wpCleanExternalSrc(src, domain string) bool {
	for i := 0; i < len(src); i++ {
		if c := src[i]; c <= 0x20 || c == 0x7f || c == '\\' || c == '@' {
			return false
		}
	}
	lower := strings.ToLower(src)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "//") {
		return false
	}
	u, err := url.Parse(src)
	if err != nil || u.Hostname() == "" {
		return false
	}
	return !wpCleanSameSite(u.Hostname(), domain)
}

// wpCleanHTML removes every element of content that is all of:
//   - a <script>...</script>, or an <iframe> with its </iframe> if it has one;
//   - with one src, an absolute http(s) or protocol-relative URL;
//   - on a host that is not domain or its www. twin;
//   - whose own bytes match the scan's pattern for that element.
//
// Exactly the element's bytes go; every other byte stays as it is. A script
// without such a src, an unclosed script, and anything inside a comment or a
// <textarea> are left alone.
func wpCleanHTML(content []byte, domain string) wpCleanResult {
	res := wpCleanResult{first: -1}
	var out []byte
	kept := 0 // content[kept:] is not yet copied to out
	cut := func(from, to int) {
		out = append(out, content[kept:from]...)
		if res.first < 0 {
			res.first = len(out)
		}
		kept = to
		res.removed++
	}
	for start := 0; start < len(content); {
		z := html.NewTokenizer(bytes.NewReader(content[start:]))
		off, restart := start, -1
		for restart < 0 {
			tt := z.Next()
			at := off
			off += len(z.Raw())
			if tt == html.ErrorToken {
				break
			}
			if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
				continue
			}
			name, hasAttr := z.TagName()
			tag := string(name)
			if tag != "script" && tag != "iframe" {
				continue
			}
			srcs, src := 0, ""
			for hasAttr {
				var k, v []byte
				k, v, hasAttr = z.TagAttr()
				if string(k) == "src" {
					srcs++
					src = string(v)
				}
			}
			// The element's content is raw text: one text token (none when it
			// is empty), then the end tag, or the end of the value.
			openEnd, closed := off, false
			tt = z.Next()
			if tt == html.TextToken {
				off += len(z.Raw())
				tt = z.Next()
			}
			if tt == html.EndTagToken {
				off += len(z.Raw())
				closed = true
			}
			external := srcs == 1 && wpCleanExternalSrc(src, domain)
			switch {
			case tag == "script" && !closed:
				res.unclosed = true
			case !external:
			case closed && wpCleanPatternFor(tag).Match(content[at:off]):
				cut(at, off)
			case !closed && wpCleanPatternFor(tag).Match(content[at:openEnd]):
				// An <iframe> with no </iframe>: only the tag goes. What came
				// after it was its content; it is markup again, so read it.
				cut(at, openEnd)
				restart = openEnd
			}
			if !closed && restart < 0 {
				break // the end of the value
			}
		}
		if restart >= 0 {
			start = restart
			continue
		}
		if z.Err() != io.EOF || off != len(content) {
			return wpCleanResult{out: content, first: -1, unread: true}
		}
		break
	}
	res.out = append(out, content[kept:]...)
	return res
}

var (
	wpSerializedCountRe  = regexp.MustCompile(`^.:[0-9]+:`)
	wpSerializedScalarRe = regexp.MustCompile(`^.:[0-9.E+-]+;\z`)
)

// wpIsSerialized is WordPress's is_serialized($data, true).
func wpIsSerialized(data []byte) bool {
	d := bytes.Trim(data, " \n\r\t\v\x00") // PHP's trim()
	if string(d) == "N;" {
		return true
	}
	if len(d) < 4 || d[1] != ':' {
		return false
	}
	if last := d[len(d)-1]; last != ';' && last != '}' {
		return false
	}
	switch d[0] {
	case 's':
		if d[len(d)-2] != '"' {
			return false
		}
		return wpSerializedCountRe.Match(d)
	case 'a', 'O', 'E':
		return wpSerializedCountRe.Match(d)
	case 'b', 'i', 'd':
		return wpSerializedScalarRe.Match(d)
	}
	return false
}
