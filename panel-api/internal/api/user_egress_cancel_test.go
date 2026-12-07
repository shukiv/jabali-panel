package api

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	ginctx "git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const (
	cancelTestUserA = "01J5USERA0000000000000000A"
	cancelTestReqB  = "01J5REQB00000000000000000B"
	cancelTestReqA  = "01J5REQA00000000000000000A"
	cancelDeleteSQL = "DELETE FROM `user_egress_requests` WHERE id = ? AND user_id = ? AND status = ?"
)

// meCancelRouter mounts the /me egress routes as a tenant whose id is userA.
func meCancelRouter(t *testing.T, repo repository.UserEgressRequestRepository) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("/api/v1", func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: cancelTestUserA})
		c.Next()
	})
	RegisterMeEgressRoutes(g, UserEgressHandlerConfig{Requests: repo})
	return r
}

// Another user's request id matches no row (the repo filters by user_id), so
// the cancel is a 404 and B's row is never touched: only the scoped DELETE
// runs.
func TestMeCancelRequest_OtherUsersRequestStaysPending(t *testing.T) {
	gdb, mock, raw := newCountsMockDB(t)
	defer raw.Close()
	repo := repository.NewUserEgressRequestRepository(gdb)

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(cancelDeleteSQL)).
		WithArgs(cancelTestReqB, cancelTestUserA, "pending").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()

	r := meCancelRouter(t, repo)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/me/egress/requests/"+cancelTestReqB, nil)
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusNotFound, w.Code)
	require.Contains(t, w.Body.String(), "request_not_found")
	require.NoError(t, mock.ExpectationsWereMet())
}

// Positive control: A's own pending request is deleted, so the 404 above is
// the user_id scoping, not a broken route.
func TestMeCancelRequest_OwnPendingRequestIsDeleted(t *testing.T) {
	gdb, mock, raw := newCountsMockDB(t)
	defer raw.Close()
	repo := repository.NewUserEgressRequestRepository(gdb)

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(cancelDeleteSQL)).
		WithArgs(cancelTestReqA, cancelTestUserA, "pending").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	r := meCancelRouter(t, repo)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/me/egress/requests/"+cancelTestReqA, nil)
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusNoContent, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}
