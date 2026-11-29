package commands

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func mkStage(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dump.sql"), []byte("customer data"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func ageMark(t *testing.T, name string, age time.Duration) {
	t.Helper()
	m := filepath.Join(restoreStagingRoot(), restoreKeptPrefix+name)
	when := time.Now().Add(-age)
	if err := os.Chtimes(m, when, when); err != nil {
		t.Fatal(err)
	}
}

// A kept restore stage (recon mode) holds a full copy of an account; it goes a
// day after the restore, and nothing else in restore-staging does.
func TestEvictKeptRestoreStages_RemovesOnlyMarkedStagesPastADay(t *testing.T) {
	withBackupsRoot(t)
	staging := restoreStagingRoot()
	old := filepath.Join(staging, "01JOLDRECON000000000000000")
	fresh := filepath.Join(staging, "01JFRESHRECON0000000000000")
	running := filepath.Join(staging, "01JRUNNING0000000000000000")
	for _, d := range []string{old, fresh, running} {
		mkStage(t, d)
	}
	markRestoreStagingKept(old)
	markRestoreStagingKept(fresh)
	ageMark(t, filepath.Base(old), 25*time.Hour)
	// A restore still running is never marked, however old its folder is.
	long := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(running, long, long); err != nil {
		t.Fatal(err)
	}

	// A marked link to a folder outside goes as a link; its target stays.
	victim := victimDir(t)
	link := filepath.Join(staging, "01JLINK0000000000000000000")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	markRestoreStagingKept(link)
	ageMark(t, filepath.Base(link), 25*time.Hour)

	evictKeptRestoreStages(time.Now())

	mustNotExist(t, old)
	mustNotExist(t, filepath.Join(staging, restoreKeptPrefix+filepath.Base(old)))
	for _, keep := range []string{fresh, filepath.Join(staging, restoreKeptPrefix+filepath.Base(fresh)), running} {
		if _, err := os.Lstat(keep); err != nil {
			t.Errorf("%s was removed: %v", keep, err)
		}
	}
	mustNotExist(t, link)
	mustVictimUntouched(t, victim, nil)
}

// The mark sits directly under restore-staging and is never written through a
// link, so an archive extracted inside a stage can't plant or age one.
func TestMarkRestoreStagingKept_OnlyBesideTheStageAndNeverThroughALink(t *testing.T) {
	withBackupsRoot(t)
	staging := restoreStagingRoot()
	stage := filepath.Join(staging, "01JUPLOAD00000000000000000-upload")
	mkStage(t, stage)

	// Not directly under restore-staging: no mark anywhere.
	markRestoreStagingKept(filepath.Join(stage, "home"))
	if m, _ := filepath.Glob(filepath.Join(staging, restoreKeptPrefix+"*")); len(m) != 0 {
		t.Fatalf("marked a folder that is not a stage: %v", m)
	}
	if m, _ := filepath.Glob(filepath.Join(stage, restoreKeptPrefix+"*")); len(m) != 0 {
		t.Fatalf("mark written inside the stage: %v", m)
	}

	// A link where the mark goes is not followed.
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(staging, restoreKeptPrefix+filepath.Base(stage))); err != nil {
		t.Fatal(err)
	}
	markRestoreStagingKept(stage)
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatalf("mark written through a link: victim now %q", b)
	}

	// A mark naming restore-staging itself is ignored by the sweep.
	dotdot := filepath.Join(staging, restoreKeptPrefix+"..")
	if err := os.WriteFile(dotdot, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(dotdot, when, when)
	evictKeptRestoreStages(time.Now())
	if _, err := os.Stat(stage); err != nil {
		t.Fatalf("sweep removed an unmarked stage: %v", err)
	}
}
