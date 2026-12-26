package main

import (
	"context"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// rowWriteRecorder records which UserRepository writes a command used.
type rowWriteRecorder struct {
	repository.UserRepository
	updates int
	hashes  map[string]string
	uids    map[string]*uint32
}

func (r *rowWriteRecorder) Update(context.Context, *models.User) error { r.updates++; return nil }

func (r *rowWriteRecorder) SetPasswordHash(_ context.Context, id, hash string) error {
	r.hashes[id] = hash
	return nil
}

func (r *rowWriteRecorder) SetLinuxUID(_ context.Context, id string, uid *uint32) error {
	r.uids[id] = uid
	return nil
}

func newRowWriteRecorder() *rowWriteRecorder {
	return &rowWriteRecorder{hashes: map[string]string{}, uids: map[string]*uint32{}}
}

// `user password` writes the hash column itself: Update no longer does.
func TestCLIPasswordPersistsTheHashColumn(t *testing.T) {
	t.Parallel()
	rec := newRowWriteRecorder()
	target := &models.User{ID: "u1"}
	if err := persistCLIPasswordHash(context.Background(), rec, target, "hash-1"); err != nil {
		t.Fatalf("persistCLIPasswordHash: %v", err)
	}
	if rec.hashes["u1"] != "hash-1" {
		t.Fatalf("hash written = %q, want hash-1", rec.hashes["u1"])
	}
	if len(rec.uids) != 0 {
		t.Fatalf("uid written by a password change: %v", rec.uids)
	}
}

// `user reprovision` writes the hash and the new uid through their own
// writers; no uid write when the agent reported none.
func TestCLIReprovisionPersistsHashAndUID(t *testing.T) {
	t.Parallel()
	uid := uint32(1234)
	rec := newRowWriteRecorder()
	if err := persistReprovision(context.Background(), rec, &models.User{ID: "u1"}, "hash-2", &uid); err != nil {
		t.Fatalf("persistReprovision: %v", err)
	}
	if rec.hashes["u1"] != "hash-2" || rec.uids["u1"] == nil || *rec.uids["u1"] != uid {
		t.Fatalf("hash=%q uid=%v, want hash-2 and 1234", rec.hashes["u1"], rec.uids["u1"])
	}

	rec = newRowWriteRecorder()
	if err := persistReprovision(context.Background(), rec, &models.User{ID: "u2"}, "hash-3", nil); err != nil {
		t.Fatalf("persistReprovision without uid: %v", err)
	}
	if rec.hashes["u2"] != "hash-3" || len(rec.uids) != 0 {
		t.Fatalf("hash=%q uids=%v, want hash-3 and no uid write", rec.hashes["u2"], rec.uids)
	}
}
