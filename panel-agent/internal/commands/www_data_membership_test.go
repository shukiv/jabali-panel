package commands

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// No hosting account is a member of group www-data: nginx runs as www-data,
// and the pool sockets and docroots are reached through that user and group.
// user.create leaves the account out of it (#430), and so does every other
// path that makes an account.

// No agent code adds an account to www-data.
func TestNoAgentCodeAddsAccountToWWWData(t *testing.T) {
	adds := []*regexp.Regexp{
		regexp.MustCompile(`"(-a?G|-Ga|--groups|--append)",\s*"[^"]*\bwww-data\b`), // useradd, usermod
		regexp.MustCompile(`"gpasswd",\s*"(-a|--add|-M|--members)"[^\n]*"www-data"`),
		regexp.MustCompile(`"groupmems",[^\n]*"(-a|--add)"[^\n]*"www-data"`),
		regexp.MustCompile(`"adduser"[^\n]*"www-data"`),
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, re := range adds {
			if m := re.Find(b); m != nil {
				t.Errorf("%s adds an account to group www-data: %s", f, m)
			}
		}
	}
}
