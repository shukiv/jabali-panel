package api

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// --- fakes ---

type fakeWPSettingsRepo struct {
	row *models.ServerSettings
}

func (f *fakeWPSettingsRepo) Get(context.Context) (*models.ServerSettings, error) {
	if f.row == nil {
		return nil, repository.ErrNotFound
	}
	return f.row, nil
}
func (f *fakeWPSettingsRepo) Upsert(context.Context, *models.ServerSettings) error { return nil }
func (f *fakeWPSettingsRepo) SetDigestLastSent(context.Context, string) error      { return nil }
func (f *fakeWPSettingsRepo) RecordDRSync(context.Context, string, string, string) error {
	return nil
}

func (f *fakeWPSettingsRepo) ReassertDRPairing(context.Context, string, string, *time.Time) error {
	return nil
}

func (f *fakeWPSettingsRepo) EnsureVAPID(context.Context, string) (bool, error) { return false, nil }

type fakeSubsRepo struct {
	mu           sync.Mutex
	byEndpoint   map[string]*models.WebPushSubscription
	upsertCount  int
	deletedCount int
}

func (f *fakeSubsRepo) Upsert(_ context.Context, sub *models.WebPushSubscription) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.byEndpoint == nil {
		f.byEndpoint = map[string]*models.WebPushSubscription{}
	}
	f.upsertCount++
	if existing, ok := f.byEndpoint[sub.Endpoint]; ok {
		// Same contract as the real repo: a row owned by another account
		// is never moved.
		if existing.UserID != sub.UserID {
			return repository.ErrEndpointInUse
		}
		// Simulate the real repo's behaviour: keep the existing ID,
		// update keys/user/last_used_at.
		existing.P256dh = sub.P256dh
		existing.Auth = sub.Auth
		existing.UserAgent = sub.UserAgent
		now := time.Now()
		existing.LastUsedAt = &now
		return nil
	}
	dup := *sub
	f.byEndpoint[sub.Endpoint] = &dup
	return nil
}
func (f *fakeSubsRepo) FindByID(context.Context, string) (*models.WebPushSubscription, error) {
	return nil, nil
}
func (f *fakeSubsRepo) FindByUser(context.Context, string) ([]models.WebPushSubscription, error) {
	return nil, nil
}
func (f *fakeSubsRepo) FindAll(context.Context) ([]models.WebPushSubscription, error) {
	return nil, nil
}
func (f *fakeSubsRepo) FindAllAdmins(context.Context) ([]models.WebPushSubscription, error) {
	return nil, nil
}
func (f *fakeSubsRepo) FindByEndpoint(_ context.Context, ep string) (*models.WebPushSubscription, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.byEndpoint[ep]; ok {
		out := *r
		return &out, nil
	}
	return nil, repository.ErrNotFound
}
func (f *fakeSubsRepo) DeleteByEndpoint(_ context.Context, ep string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.byEndpoint[ep]; !ok {
		return repository.ErrNotFound
	}
	delete(f.byEndpoint, ep)
	f.deletedCount++
	return nil
}
func (f *fakeSubsRepo) DeleteByID(context.Context, string) error    { return nil }
func (f *fakeSubsRepo) TouchLastUsed(context.Context, string) error { return nil }

// --- helpers ---

func newWebPushRouter(t *testing.T, settings *fakeWPSettingsRepo, subs *fakeSubsRepo, authFn gin.HandlerFunc) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("/api/v1")
	if authFn != nil {
		g.Use(authFn)
	}
	RegisterNotificationsWebPushRoutes(g, NotificationsWebPushHandlerConfig{
		ServerSettings: settings,
		Subs:           subs,
	})
	return r
}

func webpushPtr(s string) *string { return &s }

// --- tests ---

func TestWebPush_VAPIDKey_Happy(t *testing.T) {
	t.Parallel()
	settings := &fakeWPSettingsRepo{row: &models.ServerSettings{ID: 1, VAPIDPublicKey: webpushPtr("PUB")}}
	r := newWebPushRouter(t, settings, &fakeSubsRepo{}, newUserCtx())
	rec := doNotifJSON(t, r, http.MethodGet, "/api/v1/notifications/webpush/vapid-public-key", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "PUB", body["public_key"])
}

func TestWebPush_VAPIDKey_MissingIs503(t *testing.T) {
	t.Parallel()
	settings := &fakeWPSettingsRepo{row: &models.ServerSettings{ID: 1}}
	r := newWebPushRouter(t, settings, &fakeSubsRepo{}, newUserCtx())
	rec := doNotifJSON(t, r, http.MethodGet, "/api/v1/notifications/webpush/vapid-public-key", nil)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
}

func TestWebPush_Subscribe_Insert(t *testing.T) {
	t.Parallel()
	subs := &fakeSubsRepo{}
	r := newWebPushRouter(t, &fakeWPSettingsRepo{}, subs, newUserCtx())
	rec := doNotifJSON(t, r, http.MethodPost, "/api/v1/notifications/webpush/subscribe", map[string]any{
		"endpoint": "https://fcm.googleapis.com/sub1",
		"keys":     map[string]string{"p256dh": "pkey", "auth": "aaaa"},
	})
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.Equal(t, 1, subs.upsertCount)
	require.Len(t, subs.byEndpoint, 1)
}

func TestWebPush_Subscribe_UpsertKeepsEndpoint(t *testing.T) {
	t.Parallel()
	subs := &fakeSubsRepo{byEndpoint: map[string]*models.WebPushSubscription{
		"https://fcm.googleapis.com/sub1": {ID: "existing-id", Endpoint: "https://fcm.googleapis.com/sub1", UserID: "u1", P256dh: "old", Auth: "old"},
	}}
	r := newWebPushRouter(t, &fakeWPSettingsRepo{}, subs, newUserCtx())
	rec := doNotifJSON(t, r, http.MethodPost, "/api/v1/notifications/webpush/subscribe", map[string]any{
		"endpoint": "https://fcm.googleapis.com/sub1",
		"keys":     map[string]string{"p256dh": "new", "auth": "new"},
	})
	require.Equal(t, http.StatusCreated, rec.Code)
	require.Equal(t, 1, subs.upsertCount)
	// Still exactly one row — upsert, not duplicate insert.
	require.Len(t, subs.byEndpoint, 1)
	require.Equal(t, "new", subs.byEndpoint["https://fcm.googleapis.com/sub1"].P256dh)
}

func TestWebPush_Subscribe_MissingKeysIs422(t *testing.T) {
	t.Parallel()
	r := newWebPushRouter(t, &fakeWPSettingsRepo{}, &fakeSubsRepo{}, newUserCtx())
	rec := doNotifJSON(t, r, http.MethodPost, "/api/v1/notifications/webpush/subscribe", map[string]any{
		"endpoint": "https://fcm.googleapis.com/sub1",
	})
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
}

func TestWebPush_Subscribe_Unauthenticated(t *testing.T) {
	t.Parallel()
	r := newWebPushRouter(t, &fakeWPSettingsRepo{}, &fakeSubsRepo{}, nil)
	rec := doNotifJSON(t, r, http.MethodPost, "/api/v1/notifications/webpush/subscribe", map[string]any{
		"endpoint": "https://fcm.googleapis.com/sub1",
		"keys":     map[string]string{"p256dh": "k", "auth": "a"},
	})
	require.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestWebPush_Unsubscribe_Own(t *testing.T) {
	t.Parallel()
	subs := &fakeSubsRepo{byEndpoint: map[string]*models.WebPushSubscription{
		"https://fcm.googleapis.com/sub1": {ID: "s1", Endpoint: "https://fcm.googleapis.com/sub1", UserID: "u1"},
	}}
	r := newWebPushRouter(t, &fakeWPSettingsRepo{}, subs, newUserCtx())
	rec := doNotifJSON(t, r, http.MethodDelete, "/api/v1/notifications/webpush/subscribe", map[string]any{
		"endpoint": "https://fcm.googleapis.com/sub1",
	})
	require.Equal(t, http.StatusNoContent, rec.Code)
	require.Equal(t, 1, subs.deletedCount)
}

func TestWebPush_Unsubscribe_OtherUserIsHidden(t *testing.T) {
	t.Parallel()
	subs := &fakeSubsRepo{byEndpoint: map[string]*models.WebPushSubscription{
		"https://fcm.googleapis.com/sub1": {ID: "s1", Endpoint: "https://fcm.googleapis.com/sub1", UserID: "someone-else"},
	}}
	r := newWebPushRouter(t, &fakeWPSettingsRepo{}, subs, newUserCtx())
	rec := doNotifJSON(t, r, http.MethodDelete, "/api/v1/notifications/webpush/subscribe", map[string]any{
		"endpoint": "https://fcm.googleapis.com/sub1",
	})
	require.Equal(t, http.StatusNoContent, rec.Code)
	require.Empty(t, rec.Body.String())
	require.Zero(t, subs.deletedCount)
}

func TestWebPush_Subscribe_EndpointCheck(t *testing.T) {
	t.Parallel()
	refused := []string{
		"http://fcm.googleapis.com/fcm/send/abc",
		"https://127.0.0.1/x",
		"https://10.0.0.1/x",
		"https://[::1]/x",
		"https://user@fcm.googleapis.com/x",
		"https://fcm.googleapis.com:8443/x",
		"https://evil.example/x",
		"https://fcm.googleapis.com.evil.example/x",
		"https://notify.windows.com/x",
		"https://evilnotify.windows.com/x",
	}
	for _, ep := range refused {
		t.Run("refuse "+ep, func(t *testing.T) {
			t.Parallel()
			subs := &fakeSubsRepo{}
			r := newWebPushRouter(t, &fakeWPSettingsRepo{}, subs, newUserCtx())
			rec := doNotifJSON(t, r, http.MethodPost, "/api/v1/notifications/webpush/subscribe", map[string]any{
				"endpoint": ep,
				"keys":     map[string]string{"p256dh": "k", "auth": "a"},
			})
			require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "endpoint_not_allowed")
			require.Zero(t, subs.upsertCount)
		})
	}
	accepted := []string{
		"https://fcm.googleapis.com/fcm/send/abc",
		"https://wns2-by3p.notify.windows.com/w/?token=x",
		"https://web.push.apple.com/abc",
		"https://updates.push.services.mozilla.com/wpush/v2/abc",
		"https://FCM.googleapis.com:443/fcm/send/abc",
	}
	for _, ep := range accepted {
		t.Run("accept "+ep, func(t *testing.T) {
			t.Parallel()
			subs := &fakeSubsRepo{}
			r := newWebPushRouter(t, &fakeWPSettingsRepo{}, subs, newUserCtx())
			rec := doNotifJSON(t, r, http.MethodPost, "/api/v1/notifications/webpush/subscribe", map[string]any{
				"endpoint": ep,
				"keys":     map[string]string{"p256dh": "k", "auth": "a"},
			})
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			require.Equal(t, 1, subs.upsertCount)
		})
	}
}

// Another account's endpoint is refused and the row stays with its owner; the
// owner re-subscribing refreshes keys.
func TestWebPush_Subscribe_EndpointOwnedByAnotherAccount(t *testing.T) {
	t.Parallel()
	const ep = "https://fcm.googleapis.com/fcm/send/abc"
	subs := &fakeSubsRepo{byEndpoint: map[string]*models.WebPushSubscription{
		ep: {ID: "s1", Endpoint: ep, UserID: "owner", P256dh: "old", Auth: "old"},
	}}
	body := map[string]any{"endpoint": ep, "keys": map[string]string{"p256dh": "new", "auth": "new"}}

	other := newWebPushRouter(t, &fakeWPSettingsRepo{}, subs, newUserCtxID("intruder"))
	rec := doNotifJSON(t, other, http.MethodPost, "/api/v1/notifications/webpush/subscribe", body)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "endpoint_in_use")
	require.Equal(t, "owner", subs.byEndpoint[ep].UserID)
	require.Equal(t, "old", subs.byEndpoint[ep].P256dh, "keys untouched")

	own := newWebPushRouter(t, &fakeWPSettingsRepo{}, subs, newUserCtxID("owner"))
	rec = doNotifJSON(t, own, http.MethodPost, "/api/v1/notifications/webpush/subscribe", body)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.Equal(t, "owner", subs.byEndpoint[ep].UserID)
	require.Equal(t, "new", subs.byEndpoint[ep].P256dh)
}
