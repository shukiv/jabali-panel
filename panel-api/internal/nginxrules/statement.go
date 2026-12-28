package nginxrules

import (
	"errors"
	"regexp"
	"strings"
)

// TenantRawDirectives is the only set of directives a tenant may write raw.
// All are response-shaping and non-routing: they cannot SSRF, redirect or
// disclose files. return/rewrite, error_page, gzip, location, proxy_pass, root
// and fastcgi_param are excluded by design.
var TenantRawDirectives = map[string]struct{}{
	"add_header": {},
	"expires":    {},
	"etag":       {},
}

var headerNameRe = regexp.MustCompile(`^[A-Za-z0-9!%&*+.^_|~-]{1,128}$`)

// ValidHeaderName reports whether name is a response-header name that renders
// as one bare nginx token: HTTP token characters minus ', `, # and $.
func ValidHeaderName(name string) bool { return headerNameRe.MatchString(name) }

// SplitStatement parses one line holding exactly one nginx statement and returns
// its tokens (directive first) with quotes removed. It follows nginx's own
// tokenizer, so what we check is what nginx parses, and is stricter on purpose:
// a quote may only open or close a whole value, and there are no backslashes,
// braces or control characters.
func SplitStatement(line string) ([]string, error) {
	for _, c := range line {
		if (c < 0x20 && c != '\t') || c == 0x7f {
			return nil, errors.New("control characters are not allowed")
		}
		if c == '\\' {
			return nil, errors.New("backslashes are not allowed")
		}
	}
	var tokens []string
	i, n := 0, len(line)
	for i < n {
		c := line[i]
		switch {
		case c == ' ' || c == '\t':
			i++
		case c == ';':
			if len(tokens) == 0 {
				return nil, errors.New("empty statement")
			}
			rest := strings.TrimLeft(line[i+1:], " \t")
			if rest != "" && rest[0] != '#' {
				return nil, errors.New("only one statement per line")
			}
			return tokens, nil
		case c == '{' || c == '}':
			return nil, errors.New("blocks ({ }) are not allowed")
		case c == '#':
			return nil, errors.New("a # may only start a comment after the ';'")
		case c == '"' || c == '\'':
			end := strings.IndexByte(line[i+1:], c)
			if end < 0 {
				return nil, errors.New("unterminated quote")
			}
			end += i + 1
			if end+1 < n && line[end+1] != ' ' && line[end+1] != '\t' && line[end+1] != ';' {
				return nil, errors.New("a quote may only open or close a whole value")
			}
			tokens = append(tokens, line[i+1:end])
			i = end + 1
		default:
			j := i
			for j < n && line[j] != ' ' && line[j] != '\t' && line[j] != ';' {
				switch line[j] {
				case '"', '\'':
					return nil, errors.New("a quote may only open or close a whole value")
				case '{', '}':
					return nil, errors.New("blocks ({ }) are not allowed")
				case '#':
					return nil, errors.New("a # may only start a comment after the ';'")
				}
				j++
			}
			tokens = append(tokens, line[i:j])
			i = j
		}
	}
	return nil, errors.New("statement must end with ';'")
}

// RenderStatement writes tokens back as one canonical statement: the directive
// bare, every argument double-quoted. nginx removes the quotes when it reads
// the file, so the meaning is what the tenant typed.
func RenderStatement(tokens []string) string {
	var b strings.Builder
	b.WriteString(tokens[0])
	for _, t := range tokens[1:] {
		b.WriteByte(' ')
		b.WriteString(quoteNginxString(t))
	}
	b.WriteByte(';')
	return b.String()
}

// CanonicalTenantDirectives re-reads stored tenant directives and returns them
// in canonical form. Any line that is not one allowed statement is an error,
// and the caller must then render none of the text.
func CanonicalTenantDirectives(text string) (string, error) {
	var b strings.Builder
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		tokens, err := SplitStatement(line)
		if err != nil {
			return "", err
		}
		if _, ok := TenantRawDirectives[strings.ToLower(tokens[0])]; !ok {
			return "", errors.New("directive not allowed")
		}
		for _, t := range tokens {
			if strings.Contains(t, "$") {
				return "", errors.New("$ not allowed")
			}
		}
		tokens[0] = strings.ToLower(tokens[0])
		b.WriteString(RenderStatement(tokens))
		b.WriteByte('\n')
	}
	return b.String(), nil
}
