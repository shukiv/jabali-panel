package main

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate/virtualmin"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

type virtualminPuller interface {
	SetAllowPrivate(bool)
	SetPort(int)
	Connect(context.Context, string, string, migrate.SecretRef) (migrate.Session, error)
	Close(context.Context, migrate.Session) error
	BackupUser(context.Context, migrate.Session, string) (string, error)
	PullFile(context.Context, migrate.Session, string, string) (int64, error)
	RemoveRemote(context.Context, migrate.Session, string) error
}

var newVirtualminPuller = func() virtualminPuller { return virtualmin.New() }

func pullVirtualmin(ctx context.Context, sshUser string, job *models.MigrationJob, secret migrate.SecretRef, localDir string, allowPrivate bool) (string, error) {
	d := newVirtualminPuller()
	d.SetAllowPrivate(allowPrivate)
	d.SetPort(srcSSHPort(job))
	s, err := d.Connect(ctx, job.SourceHost, sshUser, secret)
	if err != nil {
		return "", fmt.Errorf("virtualmin.Connect: %w", err)
	}
	defer func() { _ = d.Close(ctx, s) }()
	remoteTar, err := d.BackupUser(ctx, s, job.SourceUser)
	if err != nil {
		return "", fmt.Errorf("virtualmin BackupUser: %w", err)
	}
	localTar := filepath.Join(localDir, fmt.Sprintf("cpmove-%s.tar.gz", job.SourceUser))
	if _, err := d.PullFile(ctx, s, remoteTar, localTar); err != nil {
		rmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		_ = d.RemoveRemote(rmCtx, s, remoteTar)
		cancel()
		return "", fmt.Errorf("PullFile: %w", err)
	}
	_ = d.RemoveRemote(ctx, s, remoteTar)
	return localTar, nil
}
