package execspec

import (
	"encoding/base64"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const home = "/home/u"

func good() Spec {
	return Spec{
		V:       1,
		Argv:    []string{"php", "artisan", "queue:work"},
		Env:     map[string]string{"APP_ENV": "production"},
		Workdir: "/home/u/app",
	}
}

func nArgs(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "a"
	}
	return out
}

func nEnv(n int) map[string]string {
	out := map[string]string{}
	for i := 0; i < n; i++ {
		out[fmt.Sprintf("V%d", i)] = "x"
	}
	return out
}

func TestExecSpecValidate(t *testing.T) {
	cases := []struct {
		name   string
		mut    func(*Spec)
		home   string
		wantOK bool
	}{
		{"baseline", func(*Spec) {}, home, true},
		{"v=2", func(s *Spec) { s.V = 2 }, home, false},
		{"v=0", func(s *Spec) { s.V = 0 }, home, false},

		{"argv empty", func(s *Spec) { s.Argv = nil }, home, false},
		{"argv 520 entries", func(s *Spec) { s.Argv = nArgs(520) }, home, true},
		{"argv 521 entries", func(s *Spec) { s.Argv = nArgs(521) }, home, false},
		{"argv entry 4096 bytes", func(s *Spec) { s.Argv = []string{strings.Repeat("a", 4096)} }, home, true},
		{"argv entry 4097 bytes", func(s *Spec) { s.Argv = []string{strings.Repeat("a", 4097)} }, home, false},
		{"argv empty entry", func(s *Spec) { s.Argv = []string{"php", ""} }, home, false},
		{"argv NUL", func(s *Spec) { s.Argv = []string{"php", "a\x00b"} }, home, false},

		{"env none", func(s *Spec) { s.Env = nil }, home, true},
		{"env 64 entries", func(s *Spec) { s.Env = nEnv(64) }, home, true},
		{"env 65 entries", func(s *Spec) { s.Env = nEnv(65) }, home, false},
		{"env name 64 chars", func(s *Spec) { s.Env = map[string]string{"A" + strings.Repeat("b", 63): "x"} }, home, true},
		{"env name 65 chars", func(s *Spec) { s.Env = map[string]string{"A" + strings.Repeat("b", 64): "x"} }, home, false},
		{"env name leading digit", func(s *Spec) { s.Env = map[string]string{"1A": "x"} }, home, false},
		{"env name dash", func(s *Spec) { s.Env = map[string]string{"A-B": "x"} }, home, false},
		{"env name empty", func(s *Spec) { s.Env = map[string]string{"": "x"} }, home, false},
		{"env name underscore", func(s *Spec) { s.Env = map[string]string{"_a1": "x"} }, home, true},
		{"env HOME", func(s *Spec) { s.Env = map[string]string{"HOME": "/home/v"} }, home, false},
		{"env USER", func(s *Spec) { s.Env = map[string]string{"USER": "v"} }, home, false},
		{"env LOGNAME", func(s *Spec) { s.Env = map[string]string{"LOGNAME": "v"} }, home, false},
		{"env SHELL", func(s *Spec) { s.Env = map[string]string{"SHELL": "/bin/sh"} }, home, false},
		{"env PATH allowed", func(s *Spec) { s.Env = map[string]string{"PATH": "/usr/bin"} }, home, true},
		{"env value empty", func(s *Spec) { s.Env = map[string]string{"A": ""} }, home, true},
		{"env value 8192 bytes", func(s *Spec) { s.Env = map[string]string{"A": strings.Repeat("v", 8192)} }, home, true},
		{"env value 8193 bytes", func(s *Spec) { s.Env = map[string]string{"A": strings.Repeat("v", 8193)} }, home, false},
		{"env value NUL", func(s *Spec) { s.Env = map[string]string{"A": "a\x00b"} }, home, false},
		{"env value newline allowed", func(s *Spec) { s.Env = map[string]string{"A": "a\nb"} }, home, true},

		{"workdir home itself", func(s *Spec) { s.Workdir = "/home/u" }, home, true},
		{"workdir dotdot", func(s *Spec) { s.Workdir = "/home/u/../v" }, home, false},
		{"workdir sibling prefix", func(s *Spec) { s.Workdir = "/home/uv" }, home, false},
		{"workdir other home", func(s *Spec) { s.Workdir = "/home/u2/x" }, home, false},
		{"workdir relative", func(s *Spec) { s.Workdir = "app" }, home, false},
		{"workdir trailing dot", func(s *Spec) { s.Workdir = "/home/u/." }, home, false},
		{"workdir trailing slash", func(s *Spec) { s.Workdir = "/home/u/app/" }, home, false},
		{"workdir double slash", func(s *Spec) { s.Workdir = "/home/u//app" }, home, false},
		{"workdir empty", func(s *Spec) { s.Workdir = "" }, home, false},
		{"workdir root", func(s *Spec) { s.Workdir = "/" }, home, false},
		{"workdir 1024 bytes", func(s *Spec) { s.Workdir = "/home/u/" + strings.Repeat("a", 1024-len("/home/u/")) }, home, true},
		{"workdir 1025 bytes", func(s *Spec) { s.Workdir = "/home/u/" + strings.Repeat("a", 1025-len("/home/u/")) }, home, false},
		{"workdir NUL", func(s *Spec) { s.Workdir = "/home/u/a\x00b" }, home, false},
		{"workdir CR", func(s *Spec) { s.Workdir = "/home/u/a\rb" }, home, false},
		{"workdir LF", func(s *Spec) { s.Workdir = "/home/u/a\nb" }, home, false},

		{"home empty", func(*Spec) {}, "", false},
		{"home root", func(s *Spec) { s.Workdir = "/x" }, "/", false},
		{"home relative", func(s *Spec) { s.Workdir = "home/u/app" }, "home/u", false},
		{"home unclean", func(s *Spec) { s.Workdir = "/home/u/app" }, "/home/u/", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := good()
			c.mut(&s)
			err := Validate(s, c.home)
			if c.wantOK && err != nil {
				t.Fatalf("want ok, got %v", err)
			}
			if !c.wantOK && err == nil {
				t.Fatal("want an error, got none")
			}
		})
	}
}

// An error names the variable or the index, never a value: env values are
// secrets.
func TestExecSpecValidate_ErrorsDoNotEchoValues(t *testing.T) {
	const secret = "s3cr3t-token"
	for _, s := range []Spec{
		{V: 1, Argv: []string{"php"}, Env: map[string]string{"TOKEN": secret + strings.Repeat("x", 8192)}, Workdir: home},
		{V: 1, Argv: []string{"php"}, Env: map[string]string{"TOKEN": secret + "\x00"}, Workdir: home},
		{V: 1, Argv: []string{"php"}, Env: map[string]string{"TOKEN=" + secret: "x"}, Workdir: home},
		{V: 1, Argv: []string{"php", secret + "\x00"}, Workdir: home},
		{V: 1, Argv: []string{"php", secret + strings.Repeat("x", 4096)}, Workdir: home},
	} {
		err := Validate(s, home)
		if err == nil {
			t.Fatal("want an error")
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error echoes the value: %v", err)
		}
	}
}

func TestExecSpecEncodeDecode_RoundTrip(t *testing.T) {
	in := good()
	in.Env["DB_PASSWORD"] = "p@ss word=with=equals"
	b64, err := Encode(in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(b64, "\n\r ") {
		t.Fatalf("encoded spec spans lines: %q", b64)
	}
	out, err := Decode(b64)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("round trip: got %+v, want %+v", out, in)
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// jsonOfSize returns a spec JSON of exactly n bytes (n large enough).
func jsonOfSize(n int) string {
	head, tail := `{"v":1,"argv":["`, `"],"workdir":"/home/u"}`
	return head + strings.Repeat("a", n-len(head)-len(tail)) + tail
}

func TestExecSpecDecode(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		wantOK bool
	}{
		{"valid", b64(`{"v":1,"argv":["php"],"env":{"A":"b"},"workdir":"/home/u"}`), true},
		{"unknown field", b64(`{"v":1,"argv":["php"],"workdir":"/home/u","cwd":"/"}`), false},
		{"base64 garbage", "!!!not base64!!!", false},
		{"raw json, not base64", `{"v":1}`, false},
		{"base64 url alphabet", base64.URLEncoding.EncodeToString([]byte(`{"v":1,"argv":["??>"]}`)), false},
		{"not json", b64("v=1"), false},
		{"trailing object", b64(`{"v":1,"argv":["php"],"workdir":"/home/u"}{"v":1}`), false},
		{"trailing garbage", b64(`{"v":1,"argv":["php"],"workdir":"/home/u"} x`), false},
		{"trailing whitespace", b64(`{"v":1,"argv":["php"],"workdir":"/home/u"}` + "\n"), true},
		{"wrong type", b64(`{"v":"1","argv":["php"],"workdir":"/home/u"}`), false},
		{"exactly 64 KiB", b64(jsonOfSize(MaxDecoded)), true},
		{"64 KiB + 1", b64(jsonOfSize(MaxDecoded + 1)), false},
		{"far over the limit", b64(jsonOfSize(4 * MaxDecoded)), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Decode(c.in)
			if c.wantOK && err != nil {
				t.Fatalf("want ok, got %v", err)
			}
			if !c.wantOK && err == nil {
				t.Fatal("want an error, got none")
			}
		})
	}
}

func TestExecSpecEncode_RefusesOverLimit(t *testing.T) {
	s := Spec{V: 1, Argv: nArgs(1), Workdir: home}
	s.Argv[0] = strings.Repeat("a", MaxDecoded)
	if _, err := Encode(s); err == nil {
		t.Fatal("a spec over 64 KiB encoded")
	}
}

// A wrong-typed value never comes back in a decode error.
func TestExecSpecDecode_ErrorsDoNotEchoValues(t *testing.T) {
	for _, raw := range []string{
		`{"v":1,"argv":["php"],"env":{"TOKEN":{"x":"MARKER-SECRET"}},"workdir":"/home/u"}`,
		`{"v":1,"argv":["php"],"env":"MARKER-SECRET","workdir":"/home/u"}`,
		`{"v":1,"argv":["php"],"env":{"TOKEN":MARKER-SECRET},"workdir":"/home/u"}`,
		`{"v":1,"argv":["php"],"env":{"TOKEN":["MARKER-SECRET"]},"workdir":"/home/u"}`,
	} {
		_, err := Decode(b64(raw))
		if err == nil {
			t.Fatalf("accepted %s", raw)
		}
		if strings.Contains(err.Error(), "MARKER") {
			t.Errorf("error echoes the value: %v", err)
		}
	}
}

func TestExecSpecWorkerArgumentLimit(t *testing.T) {
	spec := good()
	spec.Argv = nArgs(64)
	if err := ValidateWorker(spec, home); err != nil {
		t.Fatal(err)
	}
	spec.Argv = nArgs(65)
	if err := ValidateWorker(spec, home); err == nil {
		t.Fatal("worker accepted 65 arguments")
	}
}
