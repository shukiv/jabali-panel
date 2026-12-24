package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestDownloadJobPreparable(t *testing.T) {
	cases := []struct {
		name string
		job  *models.BackupJob
		code int
	}{
		{"succeeded+snapshot", &models.BackupJob{Status: models.BackupJobStatusSucceeded, SnapshotID: "s1"}, 0},
		{"partial+snapshot", &models.BackupJob{Status: models.BackupJobStatusPartial, SnapshotID: "s1"}, 0},
		{"queued", &models.BackupJob{Status: models.BackupJobStatusQueued, SnapshotID: "s1"}, http.StatusNotFound},
		{"succeeded no snapshot", &models.BackupJob{Status: models.BackupJobStatusSucceeded}, http.StatusUnprocessableEntity},
	}
	for _, tc := range cases {
		if code, _ := downloadJobPreparable(tc.job); code != tc.code {
			t.Errorf("%s: got %d, want %d", tc.name, code, tc.code)
		}
	}
}

func TestConsumePreparedDir(t *testing.T) {
	dir := t.TempDir()
	old := downloadPrepMarkerDir
	downloadPrepMarkerDir = dir
	t.Cleanup(func() { downloadPrepMarkerDir = old })
	oldRoot := downloadsRoot
	downloadsRoot = dir
	t.Cleanup(func() { downloadsRoot = oldRoot })

	write := func(jobID string, o downloadPrepOutcome) {
		if o.TS == 0 {
			o.TS = time.Now().Unix()
		}
		b, _ := json.Marshal(o)
		if err := os.WriteFile(downloadPrepMarkerPath(jobID), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// No marker → "".
	if p := consumePreparedDir("nope"); p != "" {
		t.Errorf("no marker: got %q, want empty", p)
	}

	// Ready with a real dir → returns it AND removes the marker (one-shot).
	ready := filepath.Join(dir, "j1")
	if err := os.Mkdir(ready, 0o750); err != nil {
		t.Fatal(err)
	}
	write("j1", downloadPrepOutcome{Status: "ready", Path: ready})
	if p := consumePreparedDir("j1"); p != ready {
		t.Errorf("ready: got %q, want %q", p, ready)
	}
	if _, err := os.Stat(downloadPrepMarkerPath("j1")); !os.IsNotExist(err) {
		t.Error("marker should be removed after a successful consume")
	}
	// Second consume finds nothing.
	if p := consumePreparedDir("j1"); p != "" {
		t.Errorf("second consume: got %q, want empty", p)
	}

	// Still preparing → "" (marker kept for the next poll).
	write("j2", downloadPrepOutcome{Status: "preparing"})
	if p := consumePreparedDir("j2"); p != "" {
		t.Errorf("preparing: got %q, want empty", p)
	}
	if _, err := os.Stat(downloadPrepMarkerPath("j2")); err != nil {
		t.Error("a preparing marker must NOT be removed")
	}

	// Ready but the dir is gone → "" and the stale marker is dropped.
	write("j3", downloadPrepOutcome{Status: "ready", Path: filepath.Join(dir, "j3")})
	if p := consumePreparedDir("j3"); p != "" {
		t.Errorf("stale ready: got %q, want empty", p)
	}
	if _, err := os.Stat(downloadPrepMarkerPath("j3")); !os.IsNotExist(err) {
		t.Error("a stale ready marker should be removed")
	}
}

func TestConsumePreparedDir_RefusesOldOrMisplacedPrepare(t *testing.T) {
	dir := t.TempDir()
	oldM, oldR := downloadPrepMarkerDir, downloadsRoot
	downloadPrepMarkerDir, downloadsRoot = dir, filepath.Join(dir, "downloads")
	t.Cleanup(func() { downloadPrepMarkerDir, downloadsRoot = oldM, oldR })
	for _, j := range []string{"old", "ok", "outside", "other"} {
		if err := os.MkdirAll(filepath.Join(downloadsRoot, j), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	write := func(jobID, path string, ts int64) {
		b, _ := json.Marshal(downloadPrepOutcome{Status: "ready", TS: ts, Path: path})
		if err := os.WriteFile(downloadPrepMarkerPath(jobID), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Unix()

	write("old", filepath.Join(downloadsRoot, "old"), panelProcessStart.Unix()-10)
	if p := consumePreparedDir("old"); p != "" {
		t.Errorf("prepare from an earlier process reused: %q", p)
	}
	if _, err := os.Stat(downloadPrepMarkerPath("old")); !os.IsNotExist(err) {
		t.Error("old marker not removed")
	}

	write("ok", filepath.Join(downloadsRoot, "ok"), now)
	if p := consumePreparedDir("ok"); p != filepath.Join(downloadsRoot, "ok") {
		t.Errorf("current prepare: %q", p)
	}

	write("outside", dir, now)
	if p := consumePreparedDir("outside"); p != "" {
		t.Errorf("path outside the downloads root: %q", p)
	}
	if _, err := os.Stat(downloadPrepMarkerPath("outside")); !os.IsNotExist(err) {
		t.Error("outside marker not removed")
	}

	write("other", filepath.Join(downloadsRoot, "ok"), now)
	if p := consumePreparedDir("other"); p != "" {
		t.Errorf("another job's dir: %q", p)
	}
	if _, err := os.Stat(downloadPrepMarkerPath("other")); !os.IsNotExist(err) {
		t.Error("other-job marker not removed")
	}
}
