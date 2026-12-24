package commands

import (
	"context"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

// guardHomeSnapshot refuses to restore a home snapshot that is not a whole-home
// one. It looks the snapshot up by id, and a lookup failure refuses too.
func guardHomeSnapshot(ctx context.Context, c *backup.Client, snapshotID string) error {
	s, err := c.SnapshotByID(ctx, snapshotID)
	if err != nil {
		return fmt.Errorf("check home backup: %w", err)
	}
	return wholeHomeSnapshot(s)
}

// refuseOldHomeSnapshots checks every home-stage snapshot of a job. Other
// stages are never checked.
func refuseOldHomeSnapshots(snaps []backup.Snapshot) error {
	for i := range snaps {
		if stageFromTags(snaps[i].Tags) == backup.StageHome {
			if err := wholeHomeSnapshot(&snaps[i]); err != nil {
				return err
			}
		}
	}
	return nil
}
