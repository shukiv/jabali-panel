package backupscheduler

// Shared fakes for the scheduler tests. The destination-aware forget of a
// deleted backup moved to the background delete worker (GH #2998); its tests
// live in panel-api/internal/backupdeleter.

import (
	"context"
	"encoding/json"
	"log/slog"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

type pruneFakeDests struct {
	repository.BackupDestinationRepository
	dests map[string]*models.BackupDestination
	err   error
}

func (f *pruneFakeDests) Get(_ context.Context, id string) (*models.BackupDestination, error) {
	if f.err != nil {
		return nil, f.err
	}
	d, ok := f.dests[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return d, nil
}

// pruneAgent records each backup.forget and answers the password tempfile
// write the way the agent does.
type pruneAgent struct {
	forgets []map[string]any
}

const prunePasswordFile = "/run/jabali/restic-pw/test"

func (a *pruneAgent) Call(_ context.Context, command string, params any) (json.RawMessage, error) {
	switch command {
	case "backup.repo.password.write_temp":
		return json.RawMessage(`{"path":"` + prunePasswordFile + `"}`), nil
	case "backup.forget":
		a.forgets = append(a.forgets, params.(map[string]any))
	}
	return json.RawMessage(`{}`), nil
}

func strPtr(s string) *string { return &s }

func pruneScheduler(dests *pruneFakeDests, ag *pruneAgent, key *ssokey.Key) *Scheduler {
	return &Scheduler{deps: Deps{Destinations: dests, Agent: ag, SSOKey: key, Log: slog.Default()}}
}
