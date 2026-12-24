package api

import (
	"strings"
	"testing"
)

// GH #2907: every validation rule and error code of a tenant's own backup
// destinations, at the function level.

func TestTbdValidHost(t *testing.T) {
	tests := []struct {
		name, in, wantHost, wantCode string
	}{
		{"hostname", "backup.example.com", "backup.example.com", ""},
		{"upper-case is lowered", "Backup.Example.COM", "backup.example.com", ""},
		{"one trailing dot", "backup.example.com.", "backup.example.com", ""},
		{"public ipv4", "93.184.216.34", "93.184.216.34", ""},
		{"public ipv6", "2606:2800:220:1:248:1893:25c8:1946", "2606:2800:220:1:248:1893:25c8:1946", ""},
		{"empty", "", "", "invalid_host"},
		{"only a dot", ".", "", "invalid_host"},
		{"space", "back up.example.com", "", "invalid_host"},
		{"underscore", "back_up.example.com", "", "invalid_host"},
		{"leading hyphen", "-a.example.com", "", "invalid_host"},
		{"trailing hyphen", "a-.example.com", "", "invalid_host"},
		{"empty label", "a..example.com", "", "invalid_host"},
		{"label of 64", strings.Repeat("a", 64) + ".example.com", "", "invalid_host"},
		{"label of 63", strings.Repeat("a", 63) + ".example.com", strings.Repeat("a", 63) + ".example.com", ""},
		{"too long", strings.Repeat("a.", 127) + "com", "", "invalid_host"},
		{"host with port", "example.com:22", "", "invalid_host"},
		{"url", "https://example.com", "", "invalid_host"},
		{"ipv6 with zone", "fe80::1%eth0", "", "invalid_host"},
		// Shorthand a libc resolver reads as an IPv4 address.
		{"shorthand loopback", "127.1", "", "invalid_host"},
		{"decimal loopback", "2130706433", "", "invalid_host"},
		{"hex loopback", "0x7f.0.0.1", "", "invalid_host"},
		{"hex word", "0x7f000001", "", "invalid_host"},
		{"numeric last label", "example.123", "", "invalid_host"},
		// Names the account must never reach.
		{"localhost", "localhost", "", "blocked_host"},
		{"LOCALHOST.", "LOCALHOST.", "", "blocked_host"},
		{"sub localhost", "db.localhost", "", "blocked_host"},
		// IP literals the tenant's sandbox must not reach.
		{"127.0.0.1", "127.0.0.1", "", "blocked_host"},
		{"10.0.0.1", "10.0.0.1", "", "blocked_host"},
		{"172.16.0.1", "172.16.0.1", "", "blocked_host"},
		{"172.31.255.255", "172.31.255.255", "", "blocked_host"},
		{"192.168.1.1", "192.168.1.1", "", "blocked_host"},
		{"169.254.169.254", "169.254.169.254", "", "blocked_host"},
		{"100.64.0.1", "100.64.0.1", "", "blocked_host"},
		{"0.0.0.0", "0.0.0.0", "", "blocked_host"},
		{"0.1.2.3", "0.1.2.3", "", "blocked_host"},
		{"224.0.0.1", "224.0.0.1", "", "blocked_host"},
		{"255.255.255.255", "255.255.255.255", "", "blocked_host"},
		{"::1", "::1", "", "blocked_host"},
		{"::", "::", "", "blocked_host"},
		{"fc00::1", "fc00::1", "", "blocked_host"},
		{"fd12:3456::1", "fd12:3456::1", "", "blocked_host"},
		{"fe80::1", "fe80::1", "", "blocked_host"},
		{"ff02::1", "ff02::1", "", "blocked_host"},
		{"mapped loopback", "::ffff:127.0.0.1", "", "blocked_host"},
		{"mapped private", "::ffff:10.0.0.1", "", "blocked_host"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			host, code := tbdValidHost(tc.in)
			if code != tc.wantCode || host != tc.wantHost {
				t.Fatalf("tbdValidHost(%q) = (%q, %q), want (%q, %q)", tc.in, host, code, tc.wantHost, tc.wantCode)
			}
		})
	}
}

func TestTbdValidName(t *testing.T) {
	for in, want := range map[string]string{
		"offsite":               "",
		"My Backup 2.0_a-b":     "",
		strings.Repeat("a", 64): "",
		strings.Repeat("a", 65): "invalid_name",
		"":                      "invalid_name",
		" lead":                 "invalid_name",
		".dot":                  "invalid_name",
		"a/b":                   "invalid_name",
		"a\nb":                  "invalid_name",
		"<script>":              "invalid_name",
		"naïve":                 "invalid_name",
	} {
		if got := tbdValidName(in); got != want {
			t.Errorf("tbdValidName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTbdSFTPPortValue(t *testing.T) {
	p := func(n int) *int { return &n }
	tests := []struct {
		in       *int
		wantPort int
		wantCode string
	}{
		{nil, 22, ""},
		{p(22), 22, ""},
		{p(0), 0, "invalid_port"},
		{p(-1), 0, "invalid_port"},
		{p(65536), 0, "invalid_port"},
		{p(2222), 0, "port_not_allowed"},
		{p(443), 0, "port_not_allowed"},
		{p(65535), 0, "port_not_allowed"},
	}
	for _, tc := range tests {
		port, code := tbdSFTPPortValue(tc.in)
		if port != tc.wantPort || code != tc.wantCode {
			t.Errorf("tbdSFTPPortValue(%v) = (%d, %q), want (%d, %q)", tc.in, port, code, tc.wantPort, tc.wantCode)
		}
	}
}

func TestTbdValidSFTPFields(t *testing.T) {
	for in, want := range map[string]string{
		"backup": "", "a.b_c-d": "", "a-b": "", "-oProxyCommand=x": "invalid_user", "-oProxyCommand": "invalid_user", "-x": "invalid_user", strings.Repeat("u", 64): "",
		"": "invalid_user", strings.Repeat("u", 65): "invalid_user", "a b": "invalid_user", "a@b": "invalid_user", "a;b": "invalid_user",
	} {
		if got := tbdValidSFTPUser(in); got != want {
			t.Errorf("user %q = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"backups": "", "a-b/c-d": "", "/-x": "invalid_path", "backups/-oFoo": "invalid_path", "/backups": "", "/backups/site-1/": "", "a/b.c/d_e": "",
		"": "invalid_path", "/": "invalid_path", "//a": "invalid_path", "a//b": "invalid_path",
		"/a/../b": "invalid_path", "..": "invalid_path", "/a/./b": "invalid_path", "a b": "invalid_path",
		"/a;b": "invalid_path", "/a\nb": "invalid_path", "/" + strings.Repeat("a", 255): "invalid_path",
	} {
		if got := tbdValidSFTPPath(in); got != want {
			t.Errorf("path %q = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"id_ed25519": "", "backup.key": "", "a-b": "", "-x": "invalid_key_name", strings.Repeat("k", 64): "",
		"": "invalid_key_name", ".": "invalid_key_name", "..": "invalid_key_name",
		"../id": "invalid_key_name", "a/b": "invalid_key_name", strings.Repeat("k", 65): "invalid_key_name", "a b": "invalid_key_name",
	} {
		if got := tbdValidKeyName(in); got != want {
			t.Errorf("key_name %q = %q, want %q", in, got, want)
		}
	}
}

func TestTbdValidEndpoint(t *testing.T) {
	tests := []struct {
		in, want, wantCode string
	}{
		{"https://s3.example.com", "https://s3.example.com", ""},
		{"https://s3.example.com/", "https://s3.example.com", ""},
		{"https://S3.Example.com:443", "https://s3.example.com:443", ""},
		{"https://93.184.216.34", "https://93.184.216.34", ""},
		{"https://[2606:2800:220:1:248:1893:25c8:1946]", "https://[2606:2800:220:1:248:1893:25c8:1946]", ""},
		{"", "", "invalid_endpoint"},
		{"s3.example.com", "", "invalid_endpoint"},
		{"http://s3.example.com", "", "invalid_endpoint"},
		{"ftp://s3.example.com", "", "invalid_endpoint"},
		{"https://", "", "invalid_endpoint"},
		{"https://user@s3.example.com", "", "invalid_endpoint"},
		{"https://user:pw@s3.example.com", "", "invalid_endpoint"},
		{"https://s3.example.com/path", "", "invalid_endpoint"},
		{"https://s3.example.com/?a=b", "", "invalid_endpoint"},
		{"https://s3.example.com?", "", "invalid_endpoint"},
		{"https://s3.example.com#frag", "", "invalid_endpoint"},
		{"https://s3.example.com:abc", "", "invalid_endpoint"},
		{"https://s3.example.com\n", "", "invalid_endpoint"},
		{"https://" + strings.Repeat("a", 250) + ".com", "", "invalid_endpoint"},
		{"https://s3.example.com:8443", "", "port_not_allowed"},
		{"https://s3.example.com:80", "", "port_not_allowed"},
		{"https://s3.example.com:0443", "", "port_not_allowed"},
		{"https://localhost", "", "blocked_host"},
		{"https://127.0.0.1", "", "blocked_host"},
		{"https://127.0.0.1:443", "", "blocked_host"},
		{"https://10.0.0.1", "", "blocked_host"},
		{"https://172.16.0.1", "", "blocked_host"},
		{"https://192.168.1.1", "", "blocked_host"},
		{"https://169.254.169.254", "", "blocked_host"},
		{"https://100.64.0.1", "", "blocked_host"},
		{"https://0.0.0.0", "", "blocked_host"},
		{"https://224.0.0.1", "", "blocked_host"},
		{"https://[::1]", "", "blocked_host"},
		{"https://[fc00::1]", "", "blocked_host"},
		{"https://[fe80::1]", "", "blocked_host"},
		{"https://127.1", "", "invalid_host"},
		{"https://2130706433", "", "invalid_host"},
		{"https://bad_host.example.com", "", "invalid_host"},
	}
	for _, tc := range tests {
		got, code := tbdValidEndpoint(tc.in)
		if got != tc.want || code != tc.wantCode {
			t.Errorf("tbdValidEndpoint(%q) = (%q, %q), want (%q, %q)", tc.in, got, code, tc.want, tc.wantCode)
		}
	}
}

func TestTbdValidS3Fields(t *testing.T) {
	for in, want := range map[string]string{
		"my-bucket": "", "a.b.c": "", "ab1": "", strings.Repeat("a", 63): "",
		"": "invalid_bucket", "ab": "invalid_bucket", "My-Bucket": "invalid_bucket", "-ab": "invalid_bucket",
		"ab-": "invalid_bucket", "a..b": "invalid_bucket", "a_b": "invalid_bucket", "192.168.1.1": "invalid_bucket",
		strings.Repeat("a", 64): "invalid_bucket",
	} {
		if got := tbdValidBucket(in); got != want {
			t.Errorf("bucket %q = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"": "", "site": "", "a-b/c-d": "", "-x": "invalid_prefix", "a/-b": "invalid_prefix", "a/b/c": "", "a.b_c-d/e": "",
		"/a": "invalid_prefix", "a/": "invalid_prefix", "a//b": "invalid_prefix", "../a": "invalid_prefix",
		"a/../b": "invalid_prefix", "a/./b": "invalid_prefix", ".": "invalid_prefix", "a b": "invalid_prefix",
		strings.Repeat("a", 201): "invalid_prefix",
	} {
		if got := tbdValidPrefix(in); got != want {
			t.Errorf("prefix %q = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"": "", "us-east-1": "", "eu-central-2": "", strings.Repeat("a", 32): "",
		"US-EAST": "invalid_region", "us_east": "invalid_region", strings.Repeat("a", 33): "invalid_region", "a b": "invalid_region",
	} {
		if got := tbdValidRegion(in); got != want {
			t.Errorf("region %q = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"AKIAIOSFODNN7EXAMPLE": "", strings.Repeat("k", 128): "",
		"": "invalid_access_key", "a b": "invalid_access_key", "a\nb": "invalid_access_key",
		strings.Repeat("k", 129): "invalid_access_key", "ké": "invalid_access_key",
	} {
		if got := tbdValidAccessKey(in); got != want {
			t.Errorf("access key %q = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY": "", strings.Repeat("s", 256): "",
		"": "invalid_secret", "a b": "invalid_secret", "a\tb": "invalid_secret",
		strings.Repeat("s", 257): "invalid_secret", "sécret": "invalid_secret",
	} {
		if got := tbdValidS3Secret(in); got != want {
			t.Errorf("s3 secret %q = %q, want %q", in, got, want)
		}
	}
}

func TestTbdValidRepoPassword(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"correct horse battery", ""},
		{strings.Repeat("p", 12), ""},
		{strings.Repeat("p", 256), ""},
		{"пароль-пароль-пароль", ""}, // 20 runes, 39 bytes
		{strings.Repeat("p", 11), "invalid_repo_password"},
		{strings.Repeat("p", 257), "invalid_repo_password"},
		{"", "invalid_repo_password"},
		{"has a\nnewline in it", "invalid_repo_password"},
		{"has a\x00nul in it ok", "invalid_repo_password"},
		{"has a\ttab in it ok", "invalid_repo_password"},
		{"bad utf8 \xff\xfe here!", "invalid_repo_password"},
		// 129 two-byte runes: enough characters, but 258 bytes is over the
		// byte limit that keeps a sealed value inside the column.
		{strings.Repeat("é", 129), "invalid_repo_password"},
	} {
		if got := tbdValidRepoPassword(tc.in); got != tc.want {
			t.Errorf("repo password %q = %q, want %q", tc.in, got, tc.want)
		}
	}
}
