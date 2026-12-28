package hostedsvc

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestCreateLabel_RevokedNameAvailableAfterHold(t *testing.T) {
	s := newFileStore(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	hold := 90 * 24 * time.Hour
	if err := s.CreateLabel("45-79-1-9", "45.79.1.9", "old@example.com", hashToken("old-token")); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeLabel("45-79-1-9", "old@example.com"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(hold + time.Second)
	if exists, err := s.LabelExists("45-79-1-9"); err != nil || exists {
		t.Fatalf("expired reservation exists=%v err=%v", exists, err)
	}
	if err := s.CreateLabel("45-79-1-9", "45.79.1.9", "new@example.com", hashToken("new-token")); err != nil {
		t.Fatalf("reissue after hold: %v", err)
	}
	if _, err := s.LabelByToken("old-token"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old token lookup: %v, want not found", err)
	}
	row, err := s.LabelByToken("new-token")
	if err != nil || row.Email != "new@example.com" {
		t.Fatalf("new token lookup: row=%+v err=%v", row, err)
	}
	var email, tokenHash string
	if err := s.db.QueryRow(`SELECT email, token_hash FROM labels WHERE label = ?`, "45-79-1-9").Scan(&email, &tokenHash); err != nil {
		t.Fatal(err)
	}
	if email != "new@example.com" || tokenHash != hashToken("new-token") {
		t.Fatalf("reissued row = %s/%s", email, tokenHash)
	}
}

func TestCreateLabel_RevokedRowsCountTowardEmailCapDuringHold(t *testing.T) {
	s := newFileStore(t)
	for i := 0; i < emailLabelCap; i++ {
		label := fmt.Sprintf("45-79-1-%d", i+1)
		if err := s.CreateLabel(label, fmt.Sprintf("45.79.1.%d", i+1), "hold@example.com", fmt.Sprintf("hash-%d", i)); err != nil {
			t.Fatal(err)
		}
		if err := s.RevokeLabel(label, "hold@example.com"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateLabel("51-15-2-1", "51.15.2.1", "hold@example.com", "next-hash"); !errors.Is(err, ErrEmailCap) {
		t.Fatalf("claim during hold = %v, want ErrEmailCap", err)
	}
}
