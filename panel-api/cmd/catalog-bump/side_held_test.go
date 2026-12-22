package main

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

var sideDigest = "sha256:" + strings.Repeat("cd", 32)

func createCompose(dir, content string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(dir+"/compose.yml.tmpl", []byte(content), 0o644)
}

func fakeRef(f *fakeRegistry, tag string) string {
	return f.host() + "/acme/app:" + tag
}

//  1. Side image moved digest: compose line gets new digest, tag unchanged,
//     and the rest of the file is byte-identical.
func TestSideImageDigestRefresh(t *testing.T) {
	newD := "sha256:" + strings.Repeat("9a", 32)
	f := newFakeRegistry(t, false, nil, map[string]string{
		"17-alpine": newD,
	}, 0)

	dir := t.TempDir()
	appDir := dir + "/odoo"
	siRef := fakeRef(f, "17-alpine")
	compose := "services:\n  db:\n    image: " + siRef + "@" + sideDigest + "\n    env:\n      FOO: bar\n"
	if err := createApp(appDir, "version: \"1.0\"\nimage_channel: "+fakeRef(f, "1.0")+"@"+testDigest+"\n"); err != nil {
		t.Fatal(err)
	}
	if err := createCompose(appDir, compose); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	_, _, err := run(dir, false, testClient(), &out)
	if err != nil {
		t.Fatal(err)
	}

	got, err := readFile(appDir + "/compose.yml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	want := "services:\n  db:\n    image: " + siRef + "@" + newD + "\n    env:\n      FOO: bar\n"
	if got != want {
		t.Fatalf("compose:\n%s\nwant:\n%s", got, want)
	}
	if !strings.Contains(out.String(), "↻ digest refresh") {
		t.Fatalf("output missing refresh:\n%s", out.String())
	}
}

// 2. Side image with the same digest: compose file not written.
func TestSideImageDigestUnchanged(t *testing.T) {
	f := newFakeRegistry(t, false, nil, map[string]string{
		"17-alpine": sideDigest,
	}, 0)

	dir := t.TempDir()
	appDir := dir + "/odoo"
	siRef := fakeRef(f, "17-alpine")
	compose := "services:\n  db:\n    image: " + siRef + "@" + sideDigest + "\n"
	if err := createApp(appDir, "version: \"1.0\"\nimage_channel: "+fakeRef(f, "1.0")+"@"+testDigest+"\n"); err != nil {
		t.Fatal(err)
	}
	if err := createCompose(appDir, compose); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(appDir + "/compose.yml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	origMtime := info.ModTime()

	var out strings.Builder
	if _, _, err := run(dir, false, testClient(), &out); err != nil {
		t.Fatal(err)
	}

	got, _ := readFile(appDir + "/compose.yml.tmpl")
	if got != compose {
		t.Fatalf("compose changed:\n%s", got)
	}
	info, err = os.Stat(appDir + "/compose.yml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(origMtime) {
		t.Fatal("compose file was rewritten (mtime changed)")
	}
	if !strings.Contains(out.String(), "✅ up to date") {
		t.Fatalf("output missing up to date:\n%s", out.String())
	}
}

// 3. Templated image: {{ .ImageChannel }} — never touched, no registry call.
func TestSideImageTemplatedUntouched(t *testing.T) {
	f := newFakeRegistry(t, false, nil, nil, 0)

	dir := t.TempDir()
	appDir := dir + "/app"
	compose := "services:\n  app:\n    image: {{ .ImageChannel }}\n"
	if err := createApp(appDir, "version: \"1.0\"\nimage_channel: "+fakeRef(f, "1.0")+"@"+testDigest+"\n"); err != nil {
		t.Fatal(err)
	}
	if err := createCompose(appDir, compose); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	if _, _, err := run(dir, false, testClient(), &out); err != nil {
		t.Fatal(err)
	}

	got, _ := readFile(appDir + "/compose.yml.tmpl")
	if got != compose {
		t.Fatalf("templated image line was touched:\n%s", got)
	}
}

// 4. Same side reference in two apps: both files rewritten.
func TestSideImageSharedAcrossApps(t *testing.T) {
	newD := "sha256:" + strings.Repeat("ef", 32)
	f := newFakeRegistry(t, false, nil, map[string]string{
		"11": newD,
	}, 0)

	dir := t.TempDir()
	siRef := fakeRef(f, "11")
	compose := "services:\n  db:\n    image: " + siRef + "@" + sideDigest + "\n"
	appYaml := "version: \"1.0\"\nimage_channel: " + fakeRef(f, "1.0") + "@" + testDigest + "\n"

	appA := dir + "/nextcloud"
	appB := dir + "/matomo"
	if err := createApp(appA, appYaml); err != nil {
		t.Fatal(err)
	}
	if err := createApp(appB, appYaml); err != nil {
		t.Fatal(err)
	}
	if err := createCompose(appA, compose); err != nil {
		t.Fatal(err)
	}
	if err := createCompose(appB, compose); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	if _, _, err := run(dir, false, testClient(), &out); err != nil {
		t.Fatal(err)
	}

	want := "services:\n  db:\n    image: " + siRef + "@" + newD + "\n"
	for _, app := range []string{appA, appB} {
		got, _ := readFile(app + "/compose.yml.tmpl")
		if got != want {
			t.Fatalf("%s compose:\n%s\nwant:\n%s", app, got, want)
		}
	}
}

//  5. Unversioned top-level tag with a moved digest: digest rewritten,
//     version unchanged, status text as expected.
func TestUnversionedDigestRefresh(t *testing.T) {
	newD := "sha256:" + strings.Repeat("bb", 32)
	f := newFakeRegistry(t, false, nil, map[string]string{
		"latest": newD,
	}, 0)

	dir := t.TempDir()
	appDir := dir + "/mediacms"
	yaml := "version: \"latest\"\nimage_channel: " + fakeRef(f, "latest") + "@" + sideDigest + "\nsome: other\n"
	if err := createApp(appDir, yaml); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	changed, hadErr, err := run(dir, false, testClient(), &out)
	if err != nil || hadErr || changed != 1 {
		t.Fatalf("changed=%d hadErr=%v err=%v\n%s", changed, hadErr, err, out.String())
	}

	got, _ := readFile(appDir + "/app.yaml")
	want := "version: \"latest\"\nimage_channel: " + fakeRef(f, "latest") + "@" + newD + "\nsome: other\n"
	if got != want {
		t.Fatalf("app.yaml:\n%s\nwant:\n%s", got, want)
	}
	if !strings.Contains(out.String(), "unversioned tag") {
		t.Fatalf("output missing unversioned tag warning:\n%s", out.String())
	}
}

// 5b. Unversioned tag with same digest: no changes, status shows up to date.
func TestUnversionedDigestUnchanged(t *testing.T) {
	f := newFakeRegistry(t, false, nil, map[string]string{
		"latest": sideDigest,
	}, 0)

	dir := t.TempDir()
	appDir := dir + "/mediacms"
	yaml := "version: \"latest\"\nimage_channel: " + fakeRef(f, "latest") + "@" + sideDigest + "\n"
	if err := createApp(appDir, yaml); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	changed, _, err := run(dir, false, testClient(), &out)
	if err != nil || changed != 0 {
		t.Fatalf("changed=%d err=%v\n%s", changed, err, out.String())
	}
	got, _ := readFile(appDir + "/app.yaml")
	if got != yaml {
		t.Fatalf("file changed:\n%s", got)
	}
	if !strings.Contains(out.String(), "✅ up to date (unversioned tag: digest checked)") {
		t.Fatalf("output missing unversioned up-to-date:\n%s", out.String())
	}
}

//  6. Held track with a moved digest: only the indented line changes;
//     top-level image_channel and both version lines unchanged.
func TestHeldTrackDigestRefresh(t *testing.T) {
	newD := "sha256:" + strings.Repeat("cc", 32)
	topDigest20 := "sha256:" + strings.Repeat("20", 32)
	f := newFakeRegistry(t, false, nil, map[string]string{
		"19.0": newD,
		"20.0": topDigest20,
	}, 0)

	dir := t.TempDir()
	appDir := dir + "/odoo"
	topRef := fakeRef(f, "20.0")
	yaml := "version: \"20.0\"\ntrack: \"20\"\nimage_channel: " + topRef + "@" + testDigest + "\n" +
		"held_tracks:\n" +
		"  - track: \"19\"\n" +
		"    version: \"19.0\"\n" +
		"    image_channel: " + fakeRef(f, "19.0") + "@" + sideDigest + "\n"
	if err := createApp(appDir, yaml); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	changed, hadErr, err := run(dir, false, testClient(), &out)
	if err != nil || hadErr {
		t.Fatalf("changed=%d hadErr=%v err=%v\n%s", changed, hadErr, err, out.String())
	}
	if changed < 1 {
		t.Fatalf("changed=%d, want >=1\n%s", changed, out.String())
	}

	got, _ := readFile(appDir + "/app.yaml")
	want := "version: \"20.0\"\ntrack: \"20\"\nimage_channel: " + topRef + "@" + topDigest20 + "\n" +
		"held_tracks:\n" +
		"  - track: \"19\"\n" +
		"    version: \"19.0\"\n" +
		"    image_channel: " + fakeRef(f, "19.0") + "@" + newD + "\n"
	if got != want {
		t.Fatalf("app.yaml:\n%s\nwant:\n%s", got, want)
	}
	if !strings.Contains(out.String(), "held track 19") {
		t.Fatalf("output missing held track note:\n%s", out.String())
	}
}

// 6b. Held track with unchanged digest: no held-track rewrite. Top-level
//
//	may be refreshed independently.
func TestHeldTrackDigestUnchanged(t *testing.T) {
	f := newFakeRegistry(t, false, nil, map[string]string{
		"19.0": sideDigest,
		"20.0": testDigest,
	}, 0)

	dir := t.TempDir()
	appDir := dir + "/odoo"
	topRef := fakeRef(f, "20.0")
	yaml := "version: \"20.0\"\ntrack: \"20\"\nimage_channel: " + topRef + "@" + testDigest + "\n" +
		"held_tracks:\n" +
		"  - track: \"19\"\n" +
		"    version: \"19.0\"\n" +
		"    image_channel: " + fakeRef(f, "19.0") + "@" + sideDigest + "\n"
	if err := createApp(appDir, yaml); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	if _, _, err := run(dir, false, testClient(), &out); err != nil {
		t.Fatal(err)
	}

	got, _ := readFile(appDir + "/app.yaml")
	if got != yaml {
		t.Fatalf("file changed:\n%s", got)
	}
	if !strings.Contains(out.String(), "✅ up to date") {
		t.Fatalf("output missing up to date for held track:\n%s", out.String())
	}
}

//  7. Registry error for one side image: error row, other apps still
//     processed, hadErr true.
func TestSideImageRegistryError(t *testing.T) {
	f := newFakeRegistry(t, false, nil, map[string]string{
		// "11" is NOT in the digest map — will 404
	}, 0)

	dir := t.TempDir()
	siRef := fakeRef(f, "11")
	appA := dir + "/app_a"
	appB := dir + "/app_b"
	composeA := "services:\n  db:\n    image: " + siRef + "@" + sideDigest + "\n"
	composeB := "services:\n  db:\n    image: " + siRef + "@" + sideDigest + "\n"
	if err := createApp(appA, "version: \"1.0\"\nimage_channel: "+fakeRef(f, "1.0")+"@"+testDigest+"\n"); err != nil {
		t.Fatal(err)
	}
	if err := createApp(appB, "version: \"1.0\"\nimage_channel: "+fakeRef(f, "1.0")+"@"+testDigest+"\n"); err != nil {
		t.Fatal(err)
	}
	if err := createCompose(appA, composeA); err != nil {
		t.Fatal(err)
	}
	if err := createCompose(appB, composeB); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	_, hadErr, err := run(dir, false, testClient(), &out)
	if err != nil {
		t.Fatal(err)
	}
	if !hadErr {
		t.Fatal("expected hadErr true")
	}
	if !strings.Contains(out.String(), "❌ error") {
		t.Fatalf("output missing error row:\n%s", out.String())
	}
	got, _ := readFile(appA + "/compose.yml.tmpl")
	if got != composeA {
		t.Fatalf("compose A changed:\n%s", got)
	}
	got, _ = readFile(appB + "/compose.yml.tmpl")
	if got != composeB {
		t.Fatalf("compose B changed:\n%s", got)
	}
}

// 8. -dry-run: no file changes for any of the three kinds (side, unversioned, held).
func TestDryRunNoFileChanges(t *testing.T) {
	newD := "sha256:" + strings.Repeat("ff", 32)
	f := newFakeRegistry(t, false, nil, map[string]string{
		"17-alpine": newD,
		"latest":    newD,
		"19.0":      newD,
	}, 0)

	dir := t.TempDir()

	// App 1: pinned (no changes)
	appA := dir + "/pinned"
	if err := createApp(appA, "version: \"1.0\"\nimage_channel: "+fakeRef(f, "1.0")+"@"+testDigest+"\n"); err != nil {
		t.Fatal(err)
	}

	// App 2: with side image
	appB := dir + "/sideapp"
	siRef := fakeRef(f, "17-alpine")
	compose := "services:\n  db:\n    image: " + siRef + "@" + sideDigest + "\n"
	if err := createApp(appB, "version: \"1.0\"\nimage_channel: "+fakeRef(f, "1.0")+"@"+testDigest+"\n"); err != nil {
		t.Fatal(err)
	}
	if err := createCompose(appB, compose); err != nil {
		t.Fatal(err)
	}

	// App 3: unversioned
	appC := dir + "/unversioned"
	unvYaml := "version: \"latest\"\nimage_channel: " + fakeRef(f, "latest") + "@" + sideDigest + "\n"
	if err := createApp(appC, unvYaml); err != nil {
		t.Fatal(err)
	}

	// App 4: with held track
	appD := dir + "/heldapp"
	topRef := fakeRef(f, "20.0")
	heldYaml := "version: \"20.0\"\nimage_channel: " + topRef + "@" + testDigest + "\n" +
		"held_tracks:\n" +
		"  - track: \"19\"\n" +
		"    version: \"19.0\"\n" +
		"    image_channel: " + fakeRef(f, "19.0") + "@" + sideDigest + "\n"
	if err := createApp(appD, heldYaml); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	changed, _, err := run(dir, true, testClient(), &out)
	if err != nil {
		t.Fatal(err)
	}
	if changed == 0 {
		t.Fatalf("dry-run should report changes, got changed=%d\n%s", changed, out.String())
	}
	if !strings.Contains(out.String(), "↻ digest refresh") {
		t.Fatalf("output missing refresh rows:\n%s", out.String())
	}

	got, _ := readFile(appB + "/compose.yml.tmpl")
	if got != compose {
		t.Fatalf("side compose changed:\n%s", got)
	}
	got, _ = readFile(appC + "/app.yaml")
	if got != unvYaml {
		t.Fatalf("unversioned app.yaml changed:\n%s", got)
	}
	got, _ = readFile(appD + "/app.yaml")
	if got != heldYaml {
		t.Fatalf("held app.yaml changed:\n%s", got)
	}
}

//  9. A compose image: line whose value is not digest-pinned or fails
//     parseImageRef: error row, file untouched.
func TestSideImageInvalidRef(t *testing.T) {
	f := newFakeRegistry(t, false, nil, nil, 0)

	dir := t.TempDir()
	appDir := dir + "/app"
	compose := "services:\n  db:\n    image: postgres:17-alpine\n    # no digest\n"
	if err := createApp(appDir, "version: \"1.0\"\nimage_channel: "+fakeRef(f, "1.0")+"@"+testDigest+"\n"); err != nil {
		t.Fatal(err)
	}
	if err := createCompose(appDir, compose); err != nil {
		t.Fatal(err)
	}

	mtime := time.Now()
	info, err := os.Stat(appDir + "/compose.yml.tmpl")
	if err == nil {
		mtime = info.ModTime()
	}

	var out strings.Builder
	if _, _, err := run(dir, false, testClient(), &out); err != nil {
		t.Fatal(err)
	}

	got, _ := readFile(appDir + "/compose.yml.tmpl")
	if got != compose {
		t.Fatalf("compose changed:\n%s", got)
	}
	if !strings.Contains(out.String(), "not digest-pinned") {
		t.Fatalf("output missing parse error:\n%s", out.String())
	}
	info, err = os.Stat(appDir + "/compose.yml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(mtime) {
		t.Fatal("compose file was touched")
	}
}

//  10. Held track alongside kept top-level: after rewriting a held
//     track's digest, the top-level lines survive untouched.
func TestHeldTrackLeavesTopLevelAlone(t *testing.T) {
	newD := "sha256:" + strings.Repeat("aa", 32)
	topDigest20 := "sha256:" + strings.Repeat("20", 32)
	f := newFakeRegistry(t, false, nil, map[string]string{
		"19.0": newD,
		"20.0": topDigest20,
	}, 0)

	dir := t.TempDir()
	appDir := dir + "/odoo"
	topRef := fakeRef(f, "20.0")
	yaml := "held_tracks:\n" +
		"  - track: \"19\"\n" +
		"    version: \"19.0\"\n" +
		"    image_channel: " + fakeRef(f, "19.0") + "@" + sideDigest + "\n" +
		"version: \"20.0\"\ntrack: \"20\"\nimage_channel: " + topRef + "@" + testDigest + "\n"
	if err := createApp(appDir, yaml); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	if _, _, err := run(dir, false, testClient(), &out); err != nil {
		t.Fatal(err)
	}

	got, _ := readFile(appDir + "/app.yaml")
	// Top-level version must be unchanged.
	if !strings.Contains(got, "version: \"20.0\"") {
		t.Fatal("top-level version was changed")
	}
	// Top-level image_channel must have been bumped to topDigest20.
	if !strings.Contains(got, "image_channel: "+topRef+"@"+topDigest20) {
		t.Fatalf("top-level image_channel not bumped:\n%s", got)
	}
	// Held track must be refreshed.
	if !strings.Contains(got, ":19.0@"+newD) {
		t.Fatalf("held track digest not refreshed:\n%s", got)
	}
	// The held version must be unchanged.
	if !strings.Contains(got, "version: \"19.0\"") {
		t.Fatal("held version was changed")
	}
}

// 11. held_tracks scoping: a blank line before the top-level image_channel
// must not produce a false held-track match. The top-level repo that returns
// an error from the tags list is left untouched, while the held track inside
// held_tracks: is processed independently.
func TestHeldTrackScopingBlankLine(t *testing.T) {
	newD := "sha256:" + strings.Repeat("dd", 32)
	topDigest := "sha256:" + strings.Repeat("28", 32)
	heldDigest := "sha256:" + strings.Repeat("bb", 32)
	f := newFakeRegistry(t, false, []string{}, map[string]string{
		"1.27": newD,
		"28.4": topDigest,
	}, 0)
	f.tagsFail = http.StatusInternalServerError

	dir := t.TempDir()
	appDir := dir + "/gitea"
	bareRef := f.host() + "/acme/app"
	yaml := "documentation: https://x/\n\nimage_channel: " + bareRef + ":28.4@" + topDigest + "\nversion: \"28.4\"\n" +
		"held_tracks:\n" +
		"  - track: \"1.27\"\n" +
		"    version: \"1.27\"\n" +
		"    image_channel: " + bareRef + ":1.27@" + heldDigest + "\n"
	if err := createApp(appDir, yaml); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	changed, hadErr, err := run(dir, false, testClient(), &out)
	if err != nil {
		t.Fatal(err)
	}
	if !hadErr {
		t.Fatal("expected hadErr true from top-level tags error")
	}

	got, _ := readFile(appDir + "/app.yaml")

	if !strings.Contains(got, "image_channel: "+bareRef+":28.4@"+topDigest) {
		t.Fatalf("top-level image_channel was changed:\n%s", got)
	}
	if !strings.Contains(got, `version: "28.4"`) {
		t.Fatalf("top-level version was changed:\n%s", got)
	}

	// Extract the held table section.
	heldSection := out.String()
	if idx := strings.Index(heldSection, "Side / held image"); idx >= 0 {
		heldSection = heldSection[idx:]
	}
	if strings.Contains(heldSection, "28.4") {
		t.Fatalf("held section falsely contains top-level ref 28.4:\n%s", heldSection)
	}

	heldRows := 0
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.Contains(line, "(held track") {
			heldRows++
		}
	}
	if heldRows != 1 {
		t.Fatalf("want exactly 1 held row, got %d\n%s", heldRows, out.String())
	}
	if !strings.Contains(got, ":1.27@"+newD) {
		t.Fatalf("held track digest not refreshed:\n%s", got)
	}
	if !strings.Contains(got, `version: "1.27"`) {
		t.Fatal("held version was changed")
	}

	// changed counts the held track refresh only (not the errored top-level)
	if changed != 1 {
		t.Fatalf("changed=%d, want 1", changed)
	}
}

// 12. Two held tracks in one file, each with its own track: and version:.
// Image_channel appears before track/version in the YAML — the scoping
// must find the correct values within each list item, not scan backwards
// past the item boundary.
func TestTwoHeldTracksOwnTrackAndVersion(t *testing.T) {
	newD1 := "sha256:" + strings.Repeat("cc", 32)
	newD2 := "sha256:" + strings.Repeat("dd", 32)
	f := newFakeRegistry(t, false, nil, map[string]string{
		"19.0": newD1,
		"18.0": newD2,
		"20.0": testDigest,
	}, 0)

	dir := t.TempDir()
	appDir := dir + "/odoo"
	bareRef := f.host() + "/acme/app"
	yaml := "version: \"20.0\"\nimage_channel: " + bareRef + ":20.0@" + testDigest + "\n" +
		"held_tracks:\n" +
		"  - image_channel: " + bareRef + ":19.0@" + sideDigest + "\n" +
		"    track: \"19\"\n" +
		"    version: \"19.0\"\n" +
		"  - image_channel: " + bareRef + ":18.0@" + sideDigest + "\n" +
		"    track: \"18\"\n" +
		"    version: \"18.0\"\n"
	if err := createApp(appDir, yaml); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	changed, hadErr, err := run(dir, false, testClient(), &out)
	if err != nil || hadErr {
		t.Fatalf("hadErr=%v err=%v\n%s", hadErr, err, out.String())
	}
	if changed < 2 {
		t.Fatalf("changed=%d, want >=2\n%s", changed, out.String())
	}

	got, _ := readFile(appDir + "/app.yaml")
	if !strings.Contains(got, ":19.0@"+newD1) {
		t.Fatalf("held track 19 digest not refreshed:\n%s", got)
	}
	if !strings.Contains(got, ":18.0@"+newD2) {
		t.Fatalf("held track 18 digest not refreshed:\n%s", got)
	}
	if !strings.Contains(got, `version: "19.0"`) || !strings.Contains(got, `version: "18.0"`) {
		t.Fatalf("held versions changed:\n%s", got)
	}
	if !strings.Contains(out.String(), "(held track 19)") || !strings.Contains(out.String(), "(held track 18)") {
		t.Fatalf("output missing held track labels:\n%s", out.String())
	}
}

// 13. An unwritable compose file: when the digest moved but the file can't
// be written, an error row is reported, hadErr is true, changed not
// incremented, and the file is untouched.
func TestSideImageUnwritableCompose(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root, file permissions test not applicable")
	}
	newD := "sha256:" + strings.Repeat("9a", 32)
	f := newFakeRegistry(t, false, nil, map[string]string{
		"17-alpine": newD,
	}, 0)

	dir := t.TempDir()
	appDir := dir + "/odoo"
	siRef := fakeRef(f, "17-alpine")
	compose := "services:\n  db:\n    image: " + siRef + "@" + sideDigest + "\n    env:\n      FOO: bar\n"
	if err := createApp(appDir, "version: \"1.0\"\nimage_channel: "+fakeRef(f, "1.0")+"@"+testDigest+"\n"); err != nil {
		t.Fatal(err)
	}
	if err := createCompose(appDir, compose); err != nil {
		t.Fatal(err)
	}

	composePath := appDir + "/compose.yml.tmpl"
	if err := os.Chmod(composePath, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(appDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		os.Chmod(appDir, 0o755)
		os.Chmod(composePath, 0o644)
	})

	var out strings.Builder
	changed, hadErr, err := run(dir, false, testClient(), &out)
	if err != nil {
		t.Fatal(err)
	}
	if !hadErr {
		t.Fatal("expected hadErr true")
	}
	if changed != 0 {
		t.Fatalf("changed=%d, want 0 (file was unwritable)", changed)
	}
	if !strings.Contains(out.String(), "❌ error") {
		t.Fatalf("output missing error row:\n%s", out.String())
	}

	got, _ := readFile(composePath)
	if got != compose {
		t.Fatalf("file was changed despite being unwritable:\n%s", got)
	}
}

// 14. rewriteImageChannelDigest with offsets that do not contain the old
// digest returns an error and the input is unchanged.
func TestRewriteImageChannelDigestWrongOffsets(t *testing.T) {
	raw := "services:\n  app:\n    image: acme/app:1.0@" + testDigest + "\n"
	newDigest := "sha256:" + strings.Repeat("ff", 32)

	// Offset of "services:" line — does not contain the digest.
	_, err := rewriteImageChannelDigest(raw, 0, 9, testDigest, newDigest)
	if err == nil {
		t.Fatal("expected error for offsets not containing the digest")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Fatalf("error = %q, want 'not found'", err.Error())
	}

	// Offset of line that contains {{ alongside the digest.
	rawTmpl := "services:\n  app:\n    image: {{ .ImageChannel }}@" + testDigest + "\n"
	_, err = rewriteImageChannelDigest(rawTmpl, 0, len(rawTmpl), testDigest, newDigest)
	if err == nil {
		t.Fatal("expected error for line containing template syntax")
	}
	if !strings.Contains(err.Error(), "template syntax") {
		t.Fatalf("error = %q, want 'template syntax'", err.Error())
	}
}
