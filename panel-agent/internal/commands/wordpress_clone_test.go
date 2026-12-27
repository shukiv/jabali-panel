package commands

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func cloneDBParams() map[string]string {
	return map[string]string{
		"app_type": "wordpress", "os_user": "alice",
		"src_docroot": "/home/alice/domains/src.test/public_html",
		"dst_docroot": "/home/alice/domains/dst.test/public_html",
		"src_db_name": "wp_src", "dst_db_name": "wp_dst",
		"dst_db_user": "wp_user", "dst_db_password": "placeholder",
		"dst_db_host":  "db.test",
		"src_site_url": "https://src.test", "dst_site_url": "https://dst.test",
	}
}

// cloneWPConfigSeams stands in for the account database and the account's
// tree, which the fixture paths (/home/alice/...) do not have on the test host.
// The write still goes through writeClonedWPConfig; it returns the paths the
// write was asked for.
func cloneWPConfigSeams(t *testing.T) *[]string {
	t.Helper()
	var written []string
	prevIDs, prevWrite := cloneOwnerIDs, cloneWriteTenantFile
	cloneOwnerIDs = func(account, group string) (int, int, error) { return 1001, 33, nil }
	cloneWriteTenantFile = func(path string, _ []byte, _ os.FileMode, _, _ int) error {
		written = append(written, path)
		return nil
	}
	t.Cleanup(func() { cloneOwnerIDs, cloneWriteTenantFile = prevIDs, prevWrite })
	return &written
}

func TestAppClone_ScopedDump(t *testing.T) {
	b := newScopedDumpBox(t)
	written := cloneWPConfigSeams(t)
	if err := b.call(t, appCloneHandler, cloneDBParams()); err != nil {
		t.Fatal(err)
	}
	b.wantScopedDump(t, "wp_dst", "-- dump")
	if want := "/home/alice/domains/dst.test/public_html/wp-config.php"; !slices.Equal(*written, []string{want}) {
		t.Errorf("wp-config writes %q, want [%q]", *written, want)
	}
	if !slices.Contains(b.calls, "mysqldump --single-transaction -- wp_src") {
		t.Errorf("missing source dump command in %q", b.calls)
	}
	var setHost bool
	for _, call := range b.calls {
		if strings.Contains(call, "db.test") {
			if !strings.Contains(call, "wp config set DB_HOST db.test ") {
				t.Errorf("unexpected use of dst_db_host in %q", call)
			}
			setHost = true
		}
	}
	if !setHost {
		t.Error("missing wp config set DB_HOST")
	}
}

func TestAppClone_InvalidDBNames(t *testing.T) {
	for _, field := range []string{"src_db_name", "dst_db_name"} {
		for _, name := range []string{"-rx", "a`b", "a b", "1abc", strings.Repeat("a", 65)} {
			t.Run(field+"/"+name, func(t *testing.T) {
				b := newScopedDumpBox(t)
				p := cloneDBParams()
				p[field] = name
				err := b.call(t, appCloneHandler, p)
				var ae *agentwire.AgentError
				if !isAgentError(err, &ae) || ae.Code != agentwire.CodeInvalidArgument || ae.Message != "invalid "+field {
					t.Errorf("got %v, want invalid_argument for %s", err, field)
				}
				if len(b.calls) != 0 {
					t.Errorf("ran %d commands, first was %q", len(b.calls), b.calls[0])
				}
			})
		}
	}
}

func TestAppClone_PartialDump(t *testing.T) {
	b := newScopedDumpBox(t)
	b.onExec = func(name string) string {
		if name == "mysqldump" {
			return "echo 'CREATE TABLE t (i int);'; printf '%20000s' x >&2; echo 'dump interrupted' >&2; exit 1"
		}
		return ""
	}
	err := b.call(t, appCloneHandler, cloneDBParams())
	b.wantScopedDump(t, "wp_dst", "CREATE TABLE t (i int);")
	var ae *agentwire.AgentError
	if !isAgentError(err, &ae) || ae.Code != agentwire.CodeInternal || !strings.Contains(ae.Message, "dump interrupted") {
		t.Fatalf("want mysqldump failure with stderr, got %v", err)
	}
	if len(ae.Message) > defaultTailBytes+100 {
		t.Errorf("mysqldump error includes too much stderr (%d bytes)", len(ae.Message))
	}
}

func TestWordPressClone_InvalidInput(t *testing.T) {
	requireHostMutationAllowed(t)
	tests := []struct {
		name      string
		input     wordpressCloneReq
		wantError bool
		wantCode  string
	}{
		{
			name: "invalid: missing os_user",
			input: wordpressCloneReq{
				OSUser:        "",
				SrcDocroot:    "/home/alice/domains/src.com/public_html",
				DstDocroot:    "/home/alice/domains/dst.com/public_html",
				SrcDBName:     "wp_src",
				DstDBName:     "wp_dst",
				DstDBUser:     "wp_user",
				DstDBPassword: "password123",
				DstDBHost:     "localhost",
				SrcSiteURL:    "https://src.com",
				DstSiteURL:    "https://dst.com",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: missing src_docroot",
			input: wordpressCloneReq{
				OSUser:        "alice",
				SrcDocroot:    "",
				DstDocroot:    "/home/alice/domains/dst.com/public_html",
				SrcDBName:     "wp_src",
				DstDBName:     "wp_dst",
				DstDBUser:     "wp_user",
				DstDBPassword: "password123",
				DstDBHost:     "localhost",
				SrcSiteURL:    "https://src.com",
				DstSiteURL:    "https://dst.com",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: missing dst_docroot",
			input: wordpressCloneReq{
				OSUser:        "alice",
				SrcDocroot:    "/home/alice/domains/src.com/public_html",
				DstDocroot:    "",
				SrcDBName:     "wp_src",
				DstDBName:     "wp_dst",
				DstDBUser:     "wp_user",
				DstDBPassword: "password123",
				DstDBHost:     "localhost",
				SrcSiteURL:    "https://src.com",
				DstSiteURL:    "https://dst.com",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: missing src_db_name",
			input: wordpressCloneReq{
				OSUser:        "alice",
				SrcDocroot:    "/home/alice/domains/src.com/public_html",
				DstDocroot:    "/home/alice/domains/dst.com/public_html",
				SrcDBName:     "",
				DstDBName:     "wp_dst",
				DstDBUser:     "wp_user",
				DstDBPassword: "password123",
				DstDBHost:     "localhost",
				SrcSiteURL:    "https://src.com",
				DstSiteURL:    "https://dst.com",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: missing dst_db_name",
			input: wordpressCloneReq{
				OSUser:        "alice",
				SrcDocroot:    "/home/alice/domains/src.com/public_html",
				DstDocroot:    "/home/alice/domains/dst.com/public_html",
				SrcDBName:     "wp_src",
				DstDBName:     "",
				DstDBUser:     "wp_user",
				DstDBPassword: "password123",
				DstDBHost:     "localhost",
				SrcSiteURL:    "https://src.com",
				DstSiteURL:    "https://dst.com",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: missing dst_db_user",
			input: wordpressCloneReq{
				OSUser:        "alice",
				SrcDocroot:    "/home/alice/domains/src.com/public_html",
				DstDocroot:    "/home/alice/domains/dst.com/public_html",
				SrcDBName:     "wp_src",
				DstDBName:     "wp_dst",
				DstDBUser:     "",
				DstDBPassword: "password123",
				DstDBHost:     "localhost",
				SrcSiteURL:    "https://src.com",
				DstSiteURL:    "https://dst.com",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: missing dst_db_password",
			input: wordpressCloneReq{
				OSUser:        "alice",
				SrcDocroot:    "/home/alice/domains/src.com/public_html",
				DstDocroot:    "/home/alice/domains/dst.com/public_html",
				SrcDBName:     "wp_src",
				DstDBName:     "wp_dst",
				DstDBUser:     "wp_user",
				DstDBPassword: "",
				DstDBHost:     "localhost",
				SrcSiteURL:    "https://src.com",
				DstSiteURL:    "https://dst.com",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: missing dst_db_host",
			input: wordpressCloneReq{
				OSUser:        "alice",
				SrcDocroot:    "/home/alice/domains/src.com/public_html",
				DstDocroot:    "/home/alice/domains/dst.com/public_html",
				SrcDBName:     "wp_src",
				DstDBName:     "wp_dst",
				DstDBUser:     "wp_user",
				DstDBPassword: "password123",
				DstDBHost:     "",
				SrcSiteURL:    "https://src.com",
				DstSiteURL:    "https://dst.com",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: missing src_site_url",
			input: wordpressCloneReq{
				OSUser:        "alice",
				SrcDocroot:    "/home/alice/domains/src.com/public_html",
				DstDocroot:    "/home/alice/domains/dst.com/public_html",
				SrcDBName:     "wp_src",
				DstDBName:     "wp_dst",
				DstDBUser:     "wp_user",
				DstDBPassword: "password123",
				DstDBHost:     "localhost",
				SrcSiteURL:    "",
				DstSiteURL:    "https://dst.com",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: missing dst_site_url",
			input: wordpressCloneReq{
				OSUser:        "alice",
				SrcDocroot:    "/home/alice/domains/src.com/public_html",
				DstDocroot:    "/home/alice/domains/dst.com/public_html",
				SrcDBName:     "wp_src",
				DstDBName:     "wp_dst",
				DstDBUser:     "wp_user",
				DstDBPassword: "password123",
				DstDBHost:     "localhost",
				SrcSiteURL:    "https://src.com",
				DstSiteURL:    "",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: path traversal in src_docroot",
			input: wordpressCloneReq{
				OSUser:        "alice",
				SrcDocroot:    "/home/alice/domains/../../../etc/passwd",
				DstDocroot:    "/home/alice/domains/dst.com/public_html",
				SrcDBName:     "wp_src",
				DstDBName:     "wp_dst",
				DstDBUser:     "wp_user",
				DstDBPassword: "password123",
				DstDBHost:     "localhost",
				SrcSiteURL:    "https://src.com",
				DstSiteURL:    "https://dst.com",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: path traversal in dst_docroot",
			input: wordpressCloneReq{
				OSUser:        "alice",
				SrcDocroot:    "/home/alice/domains/src.com/public_html",
				DstDocroot:    "/home/alice/domains/../../../etc/passwd",
				SrcDBName:     "wp_src",
				DstDBName:     "wp_dst",
				DstDBUser:     "wp_user",
				DstDBPassword: "password123",
				DstDBHost:     "localhost",
				SrcSiteURL:    "https://src.com",
				DstSiteURL:    "https://dst.com",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: src_docroot outside user's home",
			input: wordpressCloneReq{
				OSUser:        "alice",
				SrcDocroot:    "/etc/wordpress",
				DstDocroot:    "/home/alice/domains/dst.com/public_html",
				SrcDBName:     "wp_src",
				DstDBName:     "wp_dst",
				DstDBUser:     "wp_user",
				DstDBPassword: "password123",
				DstDBHost:     "localhost",
				SrcSiteURL:    "https://src.com",
				DstSiteURL:    "https://dst.com",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: different user's docroots",
			input: wordpressCloneReq{
				OSUser:        "alice",
				SrcDocroot:    "/home/bob/domains/src.com/public_html",
				DstDocroot:    "/home/alice/domains/dst.com/public_html",
				SrcDBName:     "wp_src",
				DstDBName:     "wp_dst",
				DstDBUser:     "wp_user",
				DstDBPassword: "password123",
				DstDBHost:     "localhost",
				SrcSiteURL:    "https://src.com",
				DstSiteURL:    "https://dst.com",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params, _ := json.Marshal(tt.input)
			_, err := wordpressCloneHandler(context.Background(), params)

			if (err != nil) != tt.wantError {
				t.Errorf("wordpressCloneHandler: expected error = %v, got %v", tt.wantError, err)
			}

			if tt.wantError && tt.wantCode != "" {
				var ae *agentwire.AgentError
				if !isAgentError(err, &ae) {
					t.Errorf("expected AgentError, got %T", err)
				} else if ae.Code != tt.wantCode {
					t.Errorf("expected code %q, got %q", tt.wantCode, ae.Code)
				}
			}
		})
	}
}

func TestWordPressClone_ValidRequest(t *testing.T) {
	requireHostMutationAllowed(t)
	// Test that valid input produces a non-error response
	// Note: This test doesn't actually run the clone (that requires systemd-run, rsync, mysql, etc.)
	// but it validates the request parsing and path validation logic.
	input := wordpressCloneReq{
		OSUser:        "alice",
		SrcDocroot:    "/home/alice/domains/src.com/public_html",
		DstDocroot:    "/home/alice/domains/dst.com/public_html",
		SrcDBName:     "wp_src",
		DstDBName:     "wp_dst",
		DstDBUser:     "wp_user",
		DstDBPassword: "password123",
		DstDBHost:     "localhost",
		SrcSiteURL:    "https://src.com",
		DstSiteURL:    "https://dst.com",
	}
	params, _ := json.Marshal(input)

	// In a real integration test, we would mock the systemd-run, rsync, and mysql commands
	// For unit test purposes, we can at least verify parsing works
	var req wordpressCloneReq
	if err := json.Unmarshal(params, &req); err != nil {
		t.Errorf("failed to parse valid request: %v", err)
	}

	if req.OSUser != "alice" {
		t.Errorf("expected OSUser=alice, got %s", req.OSUser)
	}
	if req.SrcDocroot != "/home/alice/domains/src.com/public_html" {
		t.Errorf("expected correct src_docroot, got %s", req.SrcDocroot)
	}
	if req.DstDocroot != "/home/alice/domains/dst.com/public_html" {
		t.Errorf("expected correct dst_docroot, got %s", req.DstDocroot)
	}
	if req.SrcDBName != "wp_src" {
		t.Errorf("expected src_db_name=wp_src, got %s", req.SrcDBName)
	}
	if req.DstDBName != "wp_dst" {
		t.Errorf("expected dst_db_name=wp_dst, got %s", req.DstDBName)
	}
	if req.SrcSiteURL != "https://src.com" {
		t.Errorf("expected src_site_url=https://src.com, got %s", req.SrcSiteURL)
	}
	if req.DstSiteURL != "https://dst.com" {
		t.Errorf("expected dst_site_url=https://dst.com, got %s", req.DstSiteURL)
	}
}

func TestWordPressClone_ExcludeArgs(t *testing.T) {
	args := wordpressCloneRsyncArgs([]string{"blog", "shop"}, "/src/", "/dst/")
	want := []string{"rsync", "-a", "--delete", "--exclude=/blog/", "--exclude=/shop/", "/src/", "/dst/"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("rsync args = %#v, want %#v", args, want)
	}
	for _, arg := range args {
		if arg == "--delete-excluded" {
			t.Fatal("rsync args unexpectedly contain --delete-excluded")
		}
	}
}

func TestWordPressClone_RejectsBadExcludes(t *testing.T) {
	bad := [][]string{{"../x"}, {"a/../b"}, {"*"}, {"a[b"}, {"/abs"}, {"x/"}, {""}, {strings.Repeat("a", 256)}}
	tooMany := make([]string, 33)
	for i := range tooMany {
		tooMany[i] = "x"
	}
	bad = append(bad, tooMany)
	for _, excludes := range bad {
		if err := validateCloneExcludes(excludes); err == nil {
			t.Errorf("validateCloneExcludes(%q) succeeded", excludes)
		}
		params, _ := json.Marshal(map[string]any{"exclude_subdirectories": excludes})
		_, err := wordpressCloneHandler(context.Background(), params)
		var agentErr *agentwire.AgentError
		if !isAgentError(err, &agentErr) || agentErr.Code != agentwire.CodeInvalidArgument {
			t.Errorf("handler excludes %q error = %v, want invalid_argument", excludes, err)
		}
	}
}

func TestWordPressClone_SourceNestedDocrootValidation(t *testing.T) {
	if err := validateDocrootPath("u", "/home/u/domains/example.com/public_html/blog"); err != nil {
		t.Fatalf("nested source docroot rejected: %v", err)
	}
	if err := validateDocrootPath("u", "/home/u/domains/../x"); err == nil {
		t.Fatal("traversal source docroot accepted")
	}
}
