package userops_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

type ownerChangeRepo struct {
	repository.ResellerRepository
	attachErr error
}

func (f *ownerChangeRepo) AttachCustomer(context.Context, string, string) error { return f.attachErr }
func (f *ownerChangeRepo) SetParent(context.Context, string, *string) error     { return nil }

type noticeSink struct{ got []notifications.Envelope }

func (s *noticeSink) Publish(_ context.Context, e notifications.Envelope) (string, error) {
	s.got = append(s.got, e)
	return "id", nil
}

func ownerChangeUsers() (reseller, customer *models.User) {
	r, c := "reseller-1", "cust"
	reseller = &models.User{ID: "reseller-1", Username: &r, IsReseller: true}
	customer = &models.User{ID: "cust-1", Username: &c}
	return
}

func requireOneNotice(t *testing.T, s *noticeSink) {
	t.Helper()
	require.Len(t, s.got, 1)
	e := s.got[0]
	require.Equal(t, "account.api_tokens.revoked", e.EventKind)
	require.Equal(t, "cust-1", e.UserID)
	require.Equal(t, "Your API tokens were revoked because your account changed owner. Create new ones in API tokens.", e.Body)
}

func TestDetachCustomerSendsOneOwnerChangeNotice(t *testing.T) {
	reseller, customer := ownerChangeUsers()
	customer.ParentUserID = &reseller.ID
	sink := &noticeSink{}
	d := userops.Deps{Resellers: &ownerChangeRepo{}, Notify: sink}
	require.NoError(t, userops.DetachCustomer(context.Background(), d, customer))
	requireOneNotice(t, sink)
}

func TestDetachCustomerWithoutOwnerSendsNothing(t *testing.T) {
	_, customer := ownerChangeUsers()
	sink := &noticeSink{}
	d := userops.Deps{Resellers: &ownerChangeRepo{}, Notify: sink}
	require.NoError(t, userops.DetachCustomer(context.Background(), d, customer))
	require.Empty(t, sink.got)
}

func TestAttachCustomerSendsOneOwnerChangeNotice(t *testing.T) {
	reseller, customer := ownerChangeUsers()
	sink := &noticeSink{}
	d := userops.Deps{Resellers: &ownerChangeRepo{}, Notify: sink}
	require.NoError(t, userops.AttachCustomer(context.Background(), d, reseller, customer))
	requireOneNotice(t, sink)
}

func TestAttachCustomerToSameResellerSendsNothing(t *testing.T) {
	reseller, customer := ownerChangeUsers()
	customer.ParentUserID = &reseller.ID
	sink := &noticeSink{}
	d := userops.Deps{Resellers: &ownerChangeRepo{}, Notify: sink}
	require.NoError(t, userops.AttachCustomer(context.Background(), d, reseller, customer))
	require.Empty(t, sink.got)
}

func TestAttachCustomerRefusedSendsNothing(t *testing.T) {
	reseller, customer := ownerChangeUsers()
	sink := &noticeSink{}
	d := userops.Deps{Resellers: &ownerChangeRepo{attachErr: errors.New("boom")}, Notify: sink}
	require.Error(t, userops.AttachCustomer(context.Background(), d, reseller, customer))
	require.Empty(t, sink.got)
}
