package commands

import (
	"context"
	"errors"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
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
				return wholeHomeRefusal(err)
			}
		}
	}
	return nil
}

// wholeHomeRefusal puts the whole-home refusal in a FailedPrecondition envelope
// so the panel can answer it with a 4xx; any other error passes through.
func wholeHomeRefusal(err error) error {
	if errors.Is(err, errNotWholeHomeSnapshot) {
		return &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: errNotWholeHomeSnapshot.Error()}
	}
	return err
}
