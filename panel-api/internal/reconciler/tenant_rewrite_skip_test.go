package reconciler

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
)

func badRewriteDomain() *models.Domain {
	return &models.Domain{ID: "dom1", Name: "example.test", NginxRules: models.NginxRules{
		{Type: "rewrite", Pattern: "^/a(.*)b$", Replacement: "/x/$1", Flag: "last"},
	}}
}

func rewriteTestReconciler(sent *[]notifications.Envelope) *Reconciler {
	return &Reconciler{
		log:               slog.New(slog.NewTextHandler(io.Discard, nil)),
		rewriteNotifySink: func(_ context.Context, e notifications.Envelope) { *sent = append(*sent, e) },
	}
}

func TestTenantRuleDirectives_SkipsAndNotifiesOnce(t *testing.T) {
	var sent []notifications.Envelope
	r := rewriteTestReconciler(&sent)
	ctx := context.Background()
	tenant := &models.User{ID: "u1"}
	d := badRewriteDomain()

	for i := 0; i < 2; i++ {
		if out := r.tenantRuleDirectives(ctx, d, tenant); strings.Contains(out, "/x/$1") {
			t.Fatalf("pass %d rendered the bad rule:\n%s", i, out)
		}
	}
	if len(sent) != 1 || sent[0].UserID != "u1" {
		t.Fatalf("want one notice to the owner, got %+v", sent)
	}

	// Fixed rule: renders, clears the mark.
	d.NginxRules[0].Replacement = "/index.php?q=$1"
	if out := r.tenantRuleDirectives(ctx, d, tenant); !strings.Contains(out, "index.php?q=$1") {
		t.Fatalf("fixed rule not rendered:\n%s", out)
	}
	// Broken again: told again.
	d.NginxRules[0].Replacement = "/x/$1"
	r.tenantRuleDirectives(ctx, d, tenant)
	if len(sent) != 2 {
		t.Fatalf("want a new notice after fix and re-break, got %d", len(sent))
	}
}

func TestTenantRuleDirectives_AdminRendersUnchanged(t *testing.T) {
	var sent []notifications.Envelope
	r := rewriteTestReconciler(&sent)
	out := r.tenantRuleDirectives(context.Background(), badRewriteDomain(), &models.User{ID: "a", IsAdmin: true})
	if !strings.Contains(out, "/x/$1") || len(sent) != 0 {
		t.Fatalf("admin domain changed: %q, notices %d", out, len(sent))
	}
}

func TestTenantRuleDirectives_ResellerIsSkipped(t *testing.T) {
	var sent []notifications.Envelope
	r := rewriteTestReconciler(&sent)
	out := r.tenantRuleDirectives(context.Background(), badRewriteDomain(), &models.User{ID: "r", IsReseller: true})
	if strings.Contains(out, "/x/$1") || len(sent) != 1 {
		t.Fatalf("reseller domain: %q, notices %d", out, len(sent))
	}
}

func TestTenantRuleDirectives_UnknownOwnerIsSkippedWithoutNotice(t *testing.T) {
	var sent []notifications.Envelope
	r := rewriteTestReconciler(&sent)
	out := r.tenantRuleDirectives(context.Background(), badRewriteDomain(), nil)
	if strings.Contains(out, "/x/$1") || len(sent) != 0 {
		t.Fatalf("unknown owner: %q, notices %d", out, len(sent))
	}
}

func TestTenantRuleDirectives_AliasHomeSlashes(t *testing.T) {
	var sent []notifications.Envelope
	r := rewriteTestReconciler(&sent)
	username := "bob"
	for _, typ := range []string{"static_alias", "media_alias"} {
		for _, tc := range []struct{ target, want string }{
			{"/home/bob", ""},
			{"/home/bob/", "alias /home/bob/;"},
			{"/home/bob/x", "alias /home/bob/x/;"},
		} {
			d := &models.Domain{NginxRules: models.NginxRules{
				{Type: typ, Path: "/static/", Target: tc.target},
			}}
			out := r.tenantRuleDirectives(context.Background(), d, &models.User{Username: &username})
			if (tc.want == "" && strings.Contains(out, "alias ")) || !strings.Contains(out, tc.want) {
				t.Errorf("%s %q: got %q, want alias directive %q", typ, tc.target, out, tc.want)
			}
		}
	}
}

func TestTenantRuleDirectives_AliasHome(t *testing.T) {
	username := "bob"
	tenant := &models.User{ID: "u", Username: &username}
	for _, tc := range []struct {
		name                     string
		owner                    *models.User
		rewrite, inside, outside bool
		notices                  int
	}{
		{"tenant", tenant, false, true, false, 0},
		{"tenant with rewrite", tenant, true, true, false, 1},
		{"unknown", nil, false, false, false, 0},
		{"no username", &models.User{}, false, false, false, 0},
		{"admin", &models.User{IsAdmin: true}, false, true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent []notifications.Envelope
			r := rewriteTestReconciler(&sent)
			var log strings.Builder
			r.log = slog.New(slog.NewTextHandler(&log, nil))
			d := &models.Domain{ID: "d1"}
			if tc.rewrite {
				d.NginxRules = badRewriteDomain().NginxRules
			}
			d.NginxRules = append(d.NginxRules,
				models.NginxRule{Type: "static_alias", Path: "/static/", Target: "/home/bob/static/"},
				models.NginxRule{Type: "media_alias", Path: "/media/", Target: "/home/bob2/media/"})
			count := len(d.NginxRules)
			out := r.tenantRuleDirectives(context.Background(), d, tc.owner)
			if strings.Contains(out, "/home/bob/") != tc.inside || strings.Contains(out, "/home/bob2/") != tc.outside || strings.Contains(out, "/x/$1") || len(sent) != tc.notices || len(d.NginxRules) != count {
				t.Fatalf("rendered %q, notices %d, stored rules %d", out, len(sent), len(d.NginxRules))
			}
			if strings.Contains(log.String(), "/home/") || (!tc.outside && !strings.Contains(log.String(), "rule_indexes")) || (tc.rewrite && !strings.Contains(log.String(), "rule_indexes=[2]")) {
				t.Errorf("skip log %q", log.String())
			}
		})
	}
}
