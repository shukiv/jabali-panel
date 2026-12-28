package app

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Without Redis deps.NotificationQueue is a nil *Queue. Stored in an interface
// field it would be a typed nil: the consumer's `== nil` guard passes and
// Publish runs on a nil receiver. Each interface-typed destination must get a
// genuine nil.
func TestNilNotificationQueueGivesNilInterfaces(t *testing.T) {
	deps := Deps{} // no Redis: NotificationQueue is nil
	if got := adminResellerConfig(deps, nil, nil, nil).Notify; got != nil {
		t.Errorf("AdminResellerHandlerConfig.Notify = %#v, want a nil interface", got)
	}
}

type nilQueueUsersFake struct {
	repository.UserRepository
	users map[string]*models.User
}

func (f nilQueueUsersFake) FindByID(_ context.Context, id string) (*models.User, error) {
	if u := f.users[id]; u != nil {
		return u, nil
	}
	return nil, repository.ErrNotFound
}

type nilQueueResellersFake struct{ repository.ResellerRepository }

type nilQueueReadsFake struct {
	repository.ResellerReadRepository
}

type nilQueuePackagesFake struct{ repository.PackageRepository }

func (nilQueueResellersFake) AttachCustomer(context.Context, string, string) error { return nil }

// Attaching a customer on a panel without Redis must succeed. On the typed-nil
// config the owner-change notice called Publish on a nil *Queue and the
// recovery middleware turned the panic into a 500.
func TestAdminResellerAttachWithoutRedis(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const resellerID, customerID = "01ARZ3NDEKTSV4RRFFQ69G5FAV", "01ARZ3NDEKTSV4RRFFQ69G5FAX"
	rn, cn := "reseller", "customer"
	users := nilQueueUsersFake{users: map[string]*models.User{
		resellerID: {ID: resellerID, Username: &rn},
		customerID: {ID: customerID, Username: &cn},
	}}
	cfg := adminResellerConfig(Deps{}, nilQueueResellersFake{}, nil, nil)
	cfg.Users = users
	cfg.Reads = nilQueueReadsFake{}
	cfg.Packages = nilQueuePackagesFake{}
	cfg.AuditEvents = nil
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "admin", IsAdmin: true, Source: auth.SourceKratos, AuthenticatedAt: time.Now()})
		c.Next()
	})
	api.RegisterAdminResellerRoutes(r.Group("/api/v1"), cfg)
	req := httptest.NewRequest("POST", "/api/v1/admin/users/"+resellerID+"/reseller/customers", strings.NewReader(`{"user_id":"`+customerID+`"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("attach without Redis: status %d body %s", w.Code, w.Body.String())
	}
}
