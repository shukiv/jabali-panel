package sso

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// A suspension locks the phpMyAdmin and Adminer sign-in accounts. The agent's
// ensure creates (or unlocks) them, so a console opened for a suspended
// account must never reach it — not even to make a first account.
func TestEnsureShadow_SuspendedOwnerGetsNoSignInAccount(t *testing.T) {
	key := generateTestKey(t)
	users := &mockUsersForSSO{users: map[string]*models.User{
		"u1": {ID: "u1", Username: ptrString("bob"), Suspended: true},
	}}

	for _, tc := range []struct {
		name   string
		ensure func(*Service) error
	}{
		{"phpmyadmin", func(s *Service) error { return s.EnsureShadow(context.Background(), "u1") }},
		{"adminer", func(s *Service) error { return NewAdminerService(s, nil).EnsurePgShadow(context.Background(), "u1") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, raw := newMembersMockDB(t)
			defer raw.Close()
			// The users row has no sign-in account yet, so without the
			// suspension check the ensure goes on to the agent.
			mock.ExpectBegin()
			mock.ExpectQuery("SELECT .* FROM `users`").
				WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("u1"))
			mock.ExpectRollback()

			ag := &capturingAgent{}
			svc := NewService(db, users, &mockTokensForSSO{}, ag, &key, slog.Default())
			err := tc.ensure(svc)
			if ag.calls != 0 {
				t.Fatalf("the agent was asked to make the sign-in account (%s) for a suspended owner", ag.lastCommand)
			}
			if !errors.Is(err, ErrAccountSuspended) {
				t.Fatalf("want ErrAccountSuspended, got %v", err)
			}
		})
	}
}
