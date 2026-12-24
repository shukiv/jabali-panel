package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
)

var snapshotByIDRE = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

// SnapshotByID returns the one snapshot with the given id (full or short hex).
func (c *Client) SnapshotByID(ctx context.Context, id string) (*Snapshot, error) {
	if !snapshotByIDRE.MatchString(id) {
		return nil, errors.New("snapshot id must be 8-64 hex characters")
	}
	out, _, err := c.run(ctx, []string{"snapshots", "--json", id}, nil)
	if err != nil {
		return nil, err
	}
	var snaps []Snapshot
	if err := json.Unmarshal(out, &snaps); err != nil {
		return nil, fmt.Errorf("parse snapshots: %w", err)
	}
	if len(snaps) != 1 {
		return nil, fmt.Errorf("snapshot %s: expected 1 result, got %d", id, len(snaps))
	}
	return &snaps[0], nil
}
