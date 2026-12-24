package commands

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

type picksRunner struct{ calls [][]string }

func (r *picksRunner) Run(_ context.Context, _ string, args []string, _ []string, _ io.Reader) ([]byte, []byte, error) {
	r.calls = append(r.calls, append([]string(nil), args...))
	return []byte(`{"message_type":"summary","snapshot_id":"abc"}` + "\n"), nil, nil
}

func resticArgsFor(t *testing.T, opts backup.BackupOpts) []string {
	t.Helper()
	r := &picksRunner{}
	c := backup.New(backup.ResticConfig{Repo: "/r", PasswordFile: "/p", Bin: "restic", Runner: r})
	if _, err := c.Backup(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	return r.calls[0]
}

func mkHome(t *testing.T, dirs ...string) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "u")
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestBackupHomePicks_ArgvAndPatternFile(t *testing.T) {
	home := mkHome(t, "a/b", "a/cache", "x[1]")
	if err := os.Symlink(t.TempDir(), filepath.Join(home, "lnk")); err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(t.TempDir(), "global.list")
	os.WriteFile(global, []byte("cache\n"), 0o644)
	os.WriteFile(filepath.Join(home, BackupIgnoreFile), []byte("*.log\n"), 0o644)

	// lnk/file is refused by the existence walk (lnk is a link), the rest stay.
	opts, cleanup, err := buildHomeBackupOpts(home, []string{"a/b", "lnk/file", "x[1]", "a/cache"}, global, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	args := resticArgsFor(t, opts)
	var targets, exFiles []string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--exclude-file":
			i++
			exFiles = append(exFiles, args[i])
		case i > 0 && args[i-1] != "--repo" && args[i-1] != "--password-file" && args[i-1] != "--retry-lock" && !strings.HasPrefix(args[i], "-") && args[i] != "backup":
			targets = append(targets, args[i])
		}
	}
	if len(targets) != 1 || targets[0] != home {
		t.Fatalf("targets %v, want only %s", targets, home)
	}
	if len(exFiles) != 3 || exFiles[1] != global {
		t.Fatalf("exclude files %v: want picks, global, user copy", exFiles)
	}
	got, _ := os.ReadFile(exFiles[0])
	want := strings.Join([]string{
		home + "/*", "!" + home + "/a", "!" + home + "/x\\[1\\]",
		home + "/a/*", "!" + home + "/a/b", "!" + home + "/a/cache",
	}, "\n") + "\n"
	if string(got) != want {
		t.Fatalf("pattern file:\n%s\nwant:\n%s", got, want)
	}
	if fi, _ := os.Stat(exFiles[0]); fi.Mode().Perm() != 0o600 {
		t.Errorf("pattern file mode %v", fi.Mode())
	}
	if strings.Contains(strings.Join(args, " "), "x[1]") {
		t.Error("a pick leaked into argv")
	}
	cleanup()
	if _, err := os.Stat(exFiles[0]); !os.IsNotExist(err) {
		t.Error("pattern file not removed")
	}
}

func TestHomePickPatterns_Example(t *testing.T) {
	got := homePickPatterns("/home/u", [][]string{{"a", "b"}, {"lnk", "file"}, {"x[1]"}, {"a", "cache"}})
	want := []string{
		"/home/u/*", "!/home/u/a", "!/home/u/lnk", "!/home/u/x\\[1\\]",
		"/home/u/a/*", "!/home/u/a/b", "!/home/u/a/cache",
		"/home/u/lnk/*", "!/home/u/lnk/file",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s", strings.Join(got, "\n"))
	}
	// A parent already picked whole swallows its children.
	got = homePickPatterns("/home/u", [][]string{{"a", "b"}, {"a"}, {"a", "c"}})
	if strings.Join(got, "\n") != "/home/u/*\n!/home/u/a" {
		t.Fatalf("whole parent: %v", got)
	}
}

func TestBackupHomePicks_NoPicksArgvUnchanged(t *testing.T) {
	home := mkHome(t)
	global := filepath.Join(t.TempDir(), "g.list")
	os.WriteFile(global, nil, 0o644)
	for _, folders := range [][]string{nil, {"."}, {home}} {
		opts, cleanup, err := buildHomeBackupOpts(home, folders, global, nil)
		if err != nil {
			t.Fatal(err)
		}
		cleanup()
		if len(opts.Paths) != 1 || opts.Paths[0] != home || opts.ExcludeFile != global || len(opts.ExtraExcludeFiles) != 0 {
			t.Errorf("%v: %+v", folders, opts)
		}
	}
}

func TestBackupHomePicks_NoneExist(t *testing.T) {
	home := mkHome(t)
	_, cleanup, err := buildHomeBackupOpts(home, []string{"missing"}, "", nil)
	cleanup()
	if err == nil || !strings.Contains(err.Error(), "no valid folders") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseHomePicks_Table(t *testing.T) {
	home := "/home/u"
	bad := map[string][]string{
		"control char": {"a\x01b"}, "newline": {"a\nb"}, "del": {"a\x7fb"}, "dotdot": {"a/../b"},
		"dotdot abs": {"/home/u/../etc"}, "empty": {""}, "outside": {"/etc/passwd"}, "sibling": {"/home/ux"},
		"trailing space": {"a /b"}, "trailing tab": {"a/b\t"}, "long": {strings.Repeat("a", 4097)},
		"long component": {strings.Repeat("a", 256)}, "too many": make([]string, 101),
	}
	for i := range bad["too many"] {
		bad["too many"][i] = "a"
	}
	for name, f := range bad {
		if _, _, err := parseHomePicks(home, f); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, whole, err := parseHomePicks(home, []string{"."}); err != nil || !whole {
		t.Errorf("dot: whole=%v err=%v", whole, err)
	}
	if _, whole, err := parseHomePicks(home, []string{"/home/u"}); err != nil || !whole {
		t.Errorf("home abs: whole=%v err=%v", whole, err)
	}
	picks, _, err := parseHomePicks(home, []string{"/home/u/a/b", "x[*?\\]", "d$HOME"})
	if err != nil || len(picks) != 3 || strings.Join(picks[0], "/") != "a/b" {
		t.Fatalf("accepted set: %v %v", picks, err)
	}
	got := homePickPatterns(home, picks)
	for _, w := range []string{`!/home/u/x\[\*\?\\\]`, `!/home/u/d$$HOME`} {
		if !strings.Contains(strings.Join(got, "\n"), w) {
			t.Errorf("missing %s in %v", w, got)
		}
	}
}

// --- real restic ---

type picksRestic struct {
	repo, pw, cache string
	c               *backup.Client
	envVars         []string
}

func newRealRestic(t *testing.T, extraEnv ...string) *picksRestic {
	t.Helper()
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not installed")
	}
	d := t.TempDir()
	e := &picksRestic{repo: filepath.Join(d, "repo"), pw: filepath.Join(d, "pw"), cache: filepath.Join(d, "cache")}
	os.WriteFile(e.pw, []byte("pw\n"), 0o600)
	e.envVars = append([]string{"RESTIC_CACHE_DIR=" + e.cache}, extraEnv...)
	cmd := exec.Command("restic", "init", "--repo", e.repo, "--password-file", e.pw)
	cmd.Env = append(os.Environ(), e.envVars...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("restic init: %v %s", err, out)
	}
	e.c = backup.New(backup.ResticConfig{Repo: e.repo, PasswordFile: e.pw, Bin: "restic", ExtraEnv: e.envVars})
	return e
}

// ls returns type by path for the newest snapshot.
func (e *picksRestic) ls(t *testing.T) map[string]string {
	t.Helper()
	cmd := exec.Command("restic", "ls", "latest", "--json", "--repo", e.repo, "--password-file", e.pw)
	cmd.Env = append(os.Environ(), e.envVars...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("restic ls: %v", err)
	}
	m := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var n struct{ Path, Type string }
		if json.Unmarshal(sc.Bytes(), &n) == nil && n.Path != "" {
			m[n.Path] = n.Type
		}
	}
	return m
}

func (e *picksRestic) dump(t *testing.T, path string) (string, bool) {
	t.Helper()
	cmd := exec.Command("restic", "dump", "latest", path, "--repo", e.repo, "--password-file", e.pw)
	cmd.Env = append(os.Environ(), e.envVars...)
	out, err := cmd.Output()
	return string(out), err == nil
}

func TestBackupHomePicks_RealRestic_LinkedPickIsNotFollowed(t *testing.T) {
	e := newRealRestic(t)
	home := mkHome(t, "a/b", "a/cache")
	os.WriteFile(filepath.Join(home, "a/b/data"), []byte("DATA"), 0o644)
	os.WriteFile(filepath.Join(home, "a/cache/junk"), []byte("JUNK"), 0o644)
	os.WriteFile(filepath.Join(home, "other"), []byte("OTHER"), 0o644)
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "marker"), []byte("OUTSIDE-MARKER"), 0o644)
	if err := os.Symlink(outside, filepath.Join(home, "lnk")); err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(t.TempDir(), "global.list")
	os.WriteFile(global, []byte("cache\n"), 0o644)

	// Build the options by hand (patterns for lnk/marker included): this is
	// what happens when a folder is swapped for a link after the existence
	// walk. The home is still the only target.
	pf := filepath.Join(t.TempDir(), "picks")
	pats := homePickPatterns(home, [][]string{{"lnk", "marker"}, {"a", "b"}, {"a", "cache"}})
	os.WriteFile(pf, []byte(strings.Join(pats, "\n")+"\n"), 0o600)
	opts := backup.BackupOpts{Paths: []string{home}, ExcludeFile: pf, ExtraExcludeFiles: []string{global}}
	if _, err := e.c.Backup(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	ls := e.ls(t)
	if ls[home+"/lnk"] != "symlink" {
		t.Errorf("lnk node = %q, want symlink", ls[home+"/lnk"])
	}
	for p := range ls {
		if strings.Contains(p, "marker") {
			t.Errorf("outside content in snapshot: %s", p)
		}
	}
	if d, ok := e.dump(t, home+"/a/b/data"); !ok || d != "DATA" {
		t.Errorf("a/b/data = %q ok=%v", d, ok)
	}
	if _, ok := ls[home+"/other"]; ok {
		t.Error("unpicked file stored")
	}
	if _, ok := ls[home+"/a/cache/junk"]; ok {
		t.Error("global exclude must beat a pick")
	}
}

func TestBackupHomePicks_RealRestic_DollarNameIsLiteral(t *testing.T) {
	e := newRealRestic(t, "JABALI_PICK_TEST=zz")
	home := mkHome(t, "d$JABALI_PICK_TEST", "dzz")
	os.WriteFile(filepath.Join(home, "d$JABALI_PICK_TEST", "f"), []byte("LIT"), 0o644)
	os.WriteFile(filepath.Join(home, "dzz", "f"), []byte("EXP"), 0o644)
	opts, cleanup, err := buildHomeBackupOpts(home, []string{"d$JABALI_PICK_TEST"}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if _, err := e.c.Backup(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	ls := e.ls(t)
	if ls[home+"/d$JABALI_PICK_TEST/f"] != "file" {
		t.Errorf("literal folder not stored: %v", ls)
	}
	if _, ok := ls[home+"/dzz"]; ok {
		t.Error("env-expanded name was stored")
	}
}

func TestBackupHomePicks_RealRestic_BackupignoreDollarIsLiteral(t *testing.T) {
	e := newRealRestic(t, "JABALI_PICK_TEST=zz")
	home := mkHome(t, "keep", "zz")
	os.WriteFile(filepath.Join(home, "keep", "f"), []byte("1"), 0o644)
	os.WriteFile(filepath.Join(home, "zz", "f"), []byte("2"), 0o644)
	os.WriteFile(filepath.Join(home, BackupIgnoreFile), []byte("$JABALI_PICK_TEST\n"), 0o644)
	opts, cleanup, err := buildHomeBackupOpts(home, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if _, err := e.c.Backup(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.ls(t)[home+"/zz/f"]; !ok {
		t.Error("$VAR in .backupignore was expanded")
	}
}
