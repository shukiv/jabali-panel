package virtualmin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate"
)

func (d *Discoverer) BackupUser(ctx context.Context, raw migrate.Session, account string) (string, error) {
	if !validUsername(account) || migrate.IsReservedAccount(account) {
		return "", errors.New("virtualmin.BackupUser: invalid account")
	}
	s, ok := raw.(*session)
	if !ok {
		return "", errors.New("virtualmin.BackupUser: wrong session type")
	}
	p, err := collectBackupPlan(ctx, s, account)
	if err != nil {
		return "", err
	}
	script := renderBackupScript(p)
	runner := s.runStdin
	if runner == nil {
		runner = s.sshRunStdin
	}
	out, err := runner(ctx, backupScriptTimeout, "/bin/bash -s", script)
	if err != nil {
		status := 1
		var se *commandStatusError
		if errors.As(err, &se) {
			status = se.status
		}
		switch status {
		case 21:
			return "", errors.New("the source database server refused root access over its socket")
		case 22:
			return "", errors.New("a database dump failed on the source")
		default:
			return "", fmt.Errorf("the export on the source failed (exit %d)", status)
		}
	}
	lines := strings.Split(strings.TrimRight(string(out), "\r\n"), "\n")
	if len(lines) == 0 {
		return "", errors.New("the source returned no archive path")
	}
	path := lines[len(lines)-1]
	if !backupArchiveRe.MatchString(path) {
		return "", errors.New("the source returned no archive path")
	}
	return path, nil
}

func (d *Discoverer) PullFile(ctx context.Context, raw migrate.Session, remotePath, localPath string) (int64, error) {
	if !backupArchiveRe.MatchString(remotePath) || strings.Contains(remotePath, "..") {
		return 0, errors.New("virtualmin.PullFile: invalid remote path")
	}
	s, ok := raw.(*session)
	if !ok {
		return 0, errors.New("virtualmin.PullFile: wrong session type")
	}
	return migrate.PullFileViaSSH(ctx, s.client, remotePath, localPath)
}

func (d *Discoverer) RemoveRemote(ctx context.Context, raw migrate.Session, path string) error {
	if !backupArchiveRe.MatchString(path) || strings.Contains(path, "..") {
		return errors.New("virtualmin.RemoveRemote: invalid remote path")
	}
	s, ok := raw.(*session)
	if !ok {
		return errors.New("virtualmin.RemoveRemote: wrong session type")
	}
	_, err := s.run(ctx, 30*time.Second, "rm -f -- "+shellSingleQuote(path))
	if err != nil {
		return errors.New("virtualmin.RemoveRemote: source archive removal failed")
	}
	return nil
}
