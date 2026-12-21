package commands

// wordpress_db_clean_html.go: the text side of the WordPress database
// cleanup. wpCleanHTML cuts external <script src> and <iframe> elements out
// of a value, all of them or those on one host; wpIsSerialized says whether an option value is PHP-serialized
// (those are never edited: a length inside would no longer match).

import (
	"bytes"
	"io"
	"net/url"
	"regexp"
	"slices"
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
	// hosts: the src host of every element that can be removed, each once, in
	// the order met. It does not depend on the hosts asked for.
	hosts []string
	// joined: without the elements, the text around a cut would read as
	// markup that is not there now. Nothing was cut.
	joined bool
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

// wpCleanHostRe is a host name as items carry it and as an apply names it.
var wpCleanHostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)

// wpCleanHost is the form hosts are compared in: lower case, no trailing
// dot, no leading "www.".
func wpCleanHost(s string) string {
	return strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(s), "."), "www.")
}

// wpCleanSameSite says whether host is the site's own: domain or its www.
// twin, whatever the case.
func wpCleanSameSite(host, domain string) bool {
	return wpCleanHost(host) == wpCleanHost(domain)
}

// wpCleanExternalSrc returns the host of src (as wpCleanHost gives it) when
// src is a plain absolute http(s) or protocol-relative URL on a host that is
// not the site's own. Anything unusual in it (a space or control character,
// a backslash, a user name, a host that is not plain letters, digits, dots
// and hyphens) is not accepted: the element then stays for a person to look
// at.
func wpCleanExternalSrc(src, domain string) (host string, ok bool) {
	for i := 0; i < len(src); i++ {
		if c := src[i]; c <= 0x20 || c == 0x7f || c == '\\' || c == '@' {
			return "", false
		}
	}
	lower := strings.ToLower(src)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "//") {
		return "", false
	}
	u, err := url.Parse(src)
	if err != nil {
		return "", false
	}
	host = wpCleanHost(u.Hostname())
	return host, wpCleanHostRe.MatchString(host) && !wpCleanSameSite(host, domain)
}

// wpCleanTokens calls fn for every tag, comment and doctype of b, with its
// offset and length. It returns false when fn does, or when b can't be read
// to its end.
func wpCleanTokens(b []byte, fn func(at, n int, tt html.TokenType) bool) bool {
	z := html.NewTokenizer(bytes.NewReader(b))
	for off := 0; ; {
		tt := z.Next()
		n := len(z.Raw())
		if tt == html.ErrorToken {
			return z.Err() == io.EOF && off+n == len(b)
		}
		if tt != html.TextToken && !fn(off, n, tt) {
			return false
		}
		off += n
	}
}

// wpCleanJoins says whether out, which is content without the cuts (pairs of
// offsets in content, in order), has markup that content does not have. Every
// tag, comment and doctype of out must be the same token of content, at the
// place it came from, and none may run across the place of a cut. Without
// this, "<" + a removed element + "script>..." would become a new script.
func wpCleanJoins(content, out []byte, cuts [][2]int) bool {
	type token struct {
		tt html.TokenType
		n  int
	}
	before := map[int]token{}
	if !wpCleanTokens(content, func(at, n int, tt html.TokenType) bool {
		before[at] = token{tt, n}
		return true
	}) {
		return true
	}
	next, gone := 0, 0 // cuts[next:] are after the token; gone = bytes cut before it
	return !wpCleanTokens(out, func(at, n int, tt html.TokenType) bool {
		for next < len(cuts) && cuts[next][0]-gone <= at {
			gone += cuts[next][1] - cuts[next][0]
			next++
		}
		if next < len(cuts) && cuts[next][0]-gone < at+n {
			return false // the token runs across a cut
		}
		return before[at+gone] == token{tt, n}
	})
}

// wpCleanHTML removes every element of content that is all of:
//   - a <script>...</script>, or an <iframe> with its </iframe> if it has one;
//   - with one src, an absolute http(s) or protocol-relative URL;
//   - on a host that is not domain or its www. twin;
//   - whose own bytes match the scan's pattern for that element.
//
// Exactly the element's bytes go; every other byte stays as it is. A script
// without such a src, an unclosed script, and anything inside a comment or a
// <textarea> are left alone. With only, just the elements on that one host
// (as wpCleanHost gives it) go. When the cut would make new markup of the
// text around it (see wpCleanJoins), nothing goes and joined is set.
func wpCleanHTML(content []byte, domain string, only ...string) wpCleanResult {
	res := wpCleanResult{first: -1}
	var out []byte
	var cuts [][2]int
	kept := 0 // content[kept:] is not yet copied to out
	// found notes a removable element on host, and says whether it goes.
	found := func(host string) bool {
		if !slices.Contains(res.hosts, host) {
			res.hosts = append(res.hosts, host)
		}
		return len(only) == 0 || only[0] == host
	}
	cut := func(from, to int) {
		out = append(out, content[kept:from]...)
		if res.first < 0 {
			res.first = len(out)
		}
		kept = to
		res.removed++
		cuts = append(cuts, [2]int{from, to})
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
			host, external := "", false
			if srcs == 1 {
				host, external = wpCleanExternalSrc(src, domain)
			}
			switch {
			case tag == "script" && !closed:
				res.unclosed = true
			case !external:
			case closed && wpCleanPatternFor(tag).Match(content[at:off]):
				if found(host) {
					cut(at, off)
				}
			case !closed && wpCleanPatternFor(tag).Match(content[at:openEnd]):
				// An <iframe> with no </iframe>: only the tag goes. What came
				// after it was its content, so read it for more elements.
				if found(host) {
					cut(at, openEnd)
					restart = openEnd
				}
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
	if res.removed > 0 && wpCleanJoins(content, res.out, cuts) {
		return wpCleanResult{out: content, first: -1, unclosed: res.unclosed, hosts: res.hosts, joined: true}
	}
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
