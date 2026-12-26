package backupscheduler

// A plan's "prune" policy makes the backup limit forget the account's oldest
// backup. The forget used to name only the job, so
// the agent looked in its default local repository: a backup on an SFTP, S3
// or other destination was not found there, the call "succeeded", the row was
// deleted and the backup's data stayed in its repository, uncounted and never
// removed. The forget now goes to the job's own destination.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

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

func TestForgetJob_ForgetsFromTheJobsDestination(t *testing.T) {
	key := ssokey.Key{7}
	sealed, err := key.Seal([]byte("destination-password"))
	if err != nil {
		t.Fatal(err)
	}
	dest := &models.BackupDestination{
		ID: "sftp1", Kind: models.BackupDestinationKindSFTP, Enabled: true,
		URL: "sftp:backup@storage.example:/srv/restic", PasswordEnc: sealed,
	}
	old := &models.BackupJob{ID: "old", UserID: "u1", Kind: models.BackupJobKindAccountBackup, DestinationID: strPtr("sftp1")}
	ag := &pruneAgent{}
	s := pruneScheduler(&pruneFakeDests{dests: map[string]*models.BackupDestination{"sftp1": dest}}, ag, &key)

	if err := s.forgetJob(context.Background(), old); err != nil {
		t.Fatalf("forgetJob: %v", err)
	}
	if len(ag.forgets) != 1 {
		t.Fatalf("want one backup.forget, got %d", len(ag.forgets))
	}
	p := ag.forgets[0]
	if p["job_id"] != "old" {
		t.Errorf("forgot job %v, want old", p["job_id"])
	}
	if p["repo_url"] != dest.URL {
		t.Errorf("forget went to repo %v, want the job's destination %q", p["repo_url"], dest.URL)
	}
	if p["password_file"] != prunePasswordFile {
		t.Errorf("forget used password file %v, want the destination's own (%q)", p["password_file"], prunePasswordFile)
	}
}

func TestForgetJob_DestinationLookupFails_IsAnError(t *testing.T) {
	old := &models.BackupJob{ID: "old", UserID: "u1", Kind: models.BackupJobKindAccountBackup, DestinationID: strPtr("sftp1")}
	ag := &pruneAgent{}
	s := pruneScheduler(&pruneFakeDests{err: errors.New("db down")}, ag, nil)

	if err := s.forgetJob(context.Background(), old); err == nil {
		t.Fatal("forgetJob must fail when the backup could not be forgotten")
	}
	if len(ag.forgets) != 0 {
		t.Errorf("no forget may run against a guessed repository; got %v", ag.forgets)
	}
}

// A job whose destination row was deleted, or a pre-destination job, is
// forgotten from the agent's default repository, as the admin Delete does.
func TestForgetJob_NoDestination_UsesDefaultRepository(t *testing.T) {
	ag := &pruneAgent{}
	s := pruneScheduler(&pruneFakeDests{dests: map[string]*models.BackupDestination{}}, ag, nil)
	for _, j := range []*models.BackupJob{
		{ID: "gone", UserID: "u1", Kind: models.BackupJobKindAccountBackup, DestinationID: strPtr("deleted-dest")},
		{ID: "legacy", UserID: "u1", Kind: models.BackupJobKindAccountBackup},
	} {
		if err := s.forgetJob(context.Background(), j); err != nil {
			t.Fatalf("forgetJob %s: %v", j.ID, err)
		}
	}
	if len(ag.forgets) != 2 {
		t.Fatalf("want two forgets, got %d", len(ag.forgets))
	}
	for _, p := range ag.forgets {
		if _, ok := p["repo_url"]; ok {
			t.Errorf("forget %v named a repository; the agent's default is expected", p["job_id"])
		}
	}
}
