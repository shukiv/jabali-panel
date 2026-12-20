package main

import (
	"context"
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

type virtualminPullFake struct {
	removed int
	pullErr error
}

func (*virtualminPullFake) SetAllowPrivate(bool) {}
func (*virtualminPullFake) SetPort(int)          {}
func (*virtualminPullFake) Connect(context.Context, string, string, migrate.SecretRef) (migrate.Session, error) {
	return fakeVirtualminSession{}, nil
}
func (*virtualminPullFake) Close(context.Context, migrate.Session) error { return nil }
func (*virtualminPullFake) BackupUser(context.Context, migrate.Session, string) (string, error) {
	return "/tmp/cpmove-shop.tar.gz", nil
}
func (f *virtualminPullFake) PullFile(context.Context, migrate.Session, string, string) (int64, error) {
	return 0, f.pullErr
}
func (f *virtualminPullFake) RemoveRemote(context.Context, migrate.Session, string) error {
	f.removed++
	return nil
}

type fakeVirtualminSession struct{}

func (fakeVirtualminSession) Kind() string { return "virtualmin" }

func TestPullVirtualminRemovesOnPullError(t *testing.T) {
	f := &virtualminPullFake{pullErr: errors.New("transfer failed")}
	old := newVirtualminPuller
	newVirtualminPuller = func() virtualminPuller { return f }
	defer func() { newVirtualminPuller = old }()
	_, err := pullVirtualmin(context.Background(), "root", &models.MigrationJob{SourceUser: "shop"}, migrate.SecretRef{}, t.TempDir(), false)
	if err == nil || f.removed != 1 {
		t.Fatalf("err=%v remove calls=%d", err, f.removed)
	}
}
