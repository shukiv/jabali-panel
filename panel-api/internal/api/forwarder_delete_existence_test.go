package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const (
	fdOwner = "userB"
	fdOther = "userA"
)

type fdFakeForwarders struct {
	repository.EmailForwarderRepository
	row     *models.EmailForwarder
	deleted []string
}

func (f *fdFakeForwarders) FindByID(context.Context, string) (*models.EmailForwarder, error) {
	if f.row == nil {
		return nil, repository.ErrNotFound
	}
	return f.row, nil
}

func (f *fdFakeForwarders) Delete(_ context.Context, id string) error {
	f.deleted = append(f.deleted, id)
	return nil
}

func (f *fdFakeForwarders) ListByMailboxID(context.Context, string, repository.ListOptions) ([]models.EmailForwarder, int64, error) {
	return nil, 0, nil
}

type fdFakeDomains struct {
	repository.DomainRepository
	dom *models.Domain
}

func (f fdFakeDomains) FindByID(context.Context, string) (*models.Domain, error) {
	return f.dom, nil
}

type fdFakeMailboxes struct {
	repository.MailboxRepository
	mb *models.Mailbox
}

func (f fdFakeMailboxes) FindByID(context.Context, string) (*models.Mailbox, error) {
	return f.mb, nil
}

type fdStubAgent struct{ calls []string }

func (a *fdStubAgent) Call(_ context.Context, command string, _ any) (json.RawMessage, error) {
	a.calls = append(a.calls, command)
	return json.RawMessage(`{"ok":true}`), nil
}

func deleteForwarderAs(h *forwarderHandler, claims *auth.AccessClaims) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Params = gin.Params{{Key: "id", Value: "fwd1"}}
	c.Request = httptest.NewRequest(http.MethodDelete, "/forwarders/fwd1", strings.NewReader("{}"))
	ginctx.SetClaims(c, claims)
	h.del(c)
	return w
}

func newForwarderDeleteHandler(row *models.EmailForwarder) (*forwarderHandler, *fdFakeForwarders, *fdStubAgent) {
	fwds := &fdFakeForwarders{row: row}
	agent := &fdStubAgent{}
	h := &forwarderHandler{cfg: MailboxForwarderHandlerConfig{
		Mailboxes:  fdFakeMailboxes{mb: &models.Mailbox{ID: "mbB", LocalPart: "joe", DomainID: "domB"}},
		Domains:    fdFakeDomains{dom: &models.Domain{ID: "domB", Name: "example.com", UserID: fdOwner}},
		Forwarders: fwds,
		Agent:      agent,
	}}
	return h, fwds, agent
}

func assertForwarderMissing(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", w.Code)
	}
	if body := strings.TrimSpace(w.Body.String()); body != `{"detail":"forwarder not found","error":"not_found"}` {
		t.Fatalf("body = %s, want the missing-forwarder body", body)
	}
}

// A domain-wide forwarder owned by B is another account's resource: A gets the
// same answer as for a forwarder that does not exist, and nothing is deleted.
func TestForwarderDelete_DomainWideNonOwnerAnswersNotFound(t *testing.T) {
	row := &models.EmailForwarder{ID: "fwd1", DomainID: "domB", Type: "alias"}
	h, fwds, agent := newForwarderDeleteHandler(row)
	w := deleteForwarderAs(h, &auth.AccessClaims{UserID: fdOther})
	assertForwarderMissing(t, w)
	if len(fwds.deleted) != 0 {
		t.Fatalf("Delete called for a refused delete: %v", fwds.deleted)
	}
	if len(agent.calls) != 0 {
		t.Fatalf("agent called for a refused delete: %v", agent.calls)
	}
}

// The owner still gets today's domain_scoped_forwarder answer, and nothing is
// deleted.
func TestForwarderDelete_DomainWideOwnerKeepsDomainScopedAnswer(t *testing.T) {
	row := &models.EmailForwarder{ID: "fwd1", DomainID: "domB", Type: "alias"}
	h, fwds, agent := newForwarderDeleteHandler(row)
	w := deleteForwarderAs(h, &auth.AccessClaims{UserID: fdOwner})
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", w.Code)
	}
	if body := strings.TrimSpace(w.Body.String()); body != `{"detail":"this is a domain-wide forwarder, not a mailbox forwarder","error":"domain_scoped_forwarder"}` {
		t.Fatalf("body = %s, want the domain_scoped_forwarder body", body)
	}
	if len(fwds.deleted) != 0 {
		t.Fatalf("Delete called for a domain-wide forwarder: %v", fwds.deleted)
	}
	if len(agent.calls) != 0 {
		t.Fatalf("agent called for a domain-wide forwarder: %v", agent.calls)
	}
}

// A mailbox forwarder on B's mailbox is another account's resource: A gets the
// missing-forwarder answer, and nothing is deleted.
func TestForwarderDelete_MailboxNonOwnerAnswersNotFound(t *testing.T) {
	mailboxID := "mbB"
	row := &models.EmailForwarder{ID: "fwd1", MailboxID: &mailboxID, DomainID: "domB", Type: "external"}
	h, fwds, agent := newForwarderDeleteHandler(row)
	w := deleteForwarderAs(h, &auth.AccessClaims{UserID: fdOther})
	assertForwarderMissing(t, w)
	if len(fwds.deleted) != 0 {
		t.Fatalf("Delete called for a refused delete: %v", fwds.deleted)
	}
	if len(agent.calls) != 0 {
		t.Fatalf("agent called for a refused delete: %v", agent.calls)
	}
}

// The owner still deletes their own mailbox forwarder.
func TestForwarderDelete_MailboxOwnerDeletes(t *testing.T) {
	mailboxID := "mbB"
	row := &models.EmailForwarder{ID: "fwd1", MailboxID: &mailboxID, DomainID: "domB", Type: "external"}
	h, fwds, _ := newForwarderDeleteHandler(row)
	w := deleteForwarderAs(h, &auth.AccessClaims{UserID: fdOwner})
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body: %s", w.Code, w.Body.String())
	}
	if len(fwds.deleted) != 1 || fwds.deleted[0] != "fwd1" {
		t.Fatalf("Delete calls = %v, want exactly [fwd1]", fwds.deleted)
	}
}
