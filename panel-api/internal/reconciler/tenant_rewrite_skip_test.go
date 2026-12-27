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
