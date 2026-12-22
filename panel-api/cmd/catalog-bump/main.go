package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
)

// result is the outcome of checking one app against its registry.
type result struct {
	appEntry
	NewTag     string // tag to pin (may equal the current tag on a digest refresh)
	NewVersion string
	NewDigest  string
	Major      bool
	Refresh    bool   // same tag, upstream re-pushed it (new digest)
	Unresolved bool   // track digest moved but no concrete tag matched it
	HeldMajor  string // newer tag off the entry's release track, left alone
	Truncated  bool   // tag listing hit the page cap
	Err        string // registry-side failure (kept per-app, run continues)
}

func (r result) action() string {
	var s string
	switch {
	case r.Err != "":
		return "❌ error: " + r.Err
	case r.Mode == modeDigestOnly && r.NewTag != "" && r.Refresh:
		s = "↻ digest refresh — ⚠ unversioned tag: check upstream changes before merging"
	case r.Skip != "":
		if r.Mode == modeDigestOnly {
			return "✅ up to date (unversioned tag: digest checked)"
		}
		return "⏭ skipped: " + r.Skip
	case r.NewTag == "":
		s = "✅ up to date"
	case r.Major:
		s = "⚠ MAJOR bump — re-validate ports/env/volumes before merging"
	case r.Refresh:
		s = "↻ digest refresh (tag re-pushed upstream)"
	default:
		s = "⬆ bumped"
	}
	if r.Unresolved {
		s += " — ⚠ resolved version unknown, version field left as-is; verify manually"
	}
	if r.HeldMajor != "" {
		s += " — ⏸ new major `" + r.HeldMajor + "` held: the entry has a release track; moving it needs a reviewed change"
	}
	return s
}

func run(catalogDir string, dryRun bool, client *regClient, out *strings.Builder) (changed int, hadErr bool, err error) {
	entries, err := loadCatalog(catalogDir)
	if err != nil {
		return 0, false, err
	}

	var results []result
	for _, e := range entries {
		r := result{appEntry: e}
		switch {
		case e.Skip == "":
			r = checkApp(e, client, dryRun)
		case e.Mode == modeDigestOnly:
			r = checkAppDigest(e, client, dryRun)
		}
		if r.Err != "" {
			hadErr = true
		}
		if r.NewTag != "" {
			changed++
		}
		results = append(results, r)
	}

	sideRows, sideChanged, sideErr := processSideImages(client, entries, dryRun)
	if sideErr {
		hadErr = true
	}
	changed += sideChanged

	heldRows, heldChanged, heldErr := processHeldTracks(client, entries, dryRun)
	if heldErr {
		hadErr = true
	}
	changed += heldChanged

	fmt.Fprintf(out, "| App | Image tag | Version | Status |\n|---|---|---|---|\n")
	for _, r := range results {
		tagCol, verCol := "—", "—"
		if r.Ref.Tag != "" {
			tagCol = "`" + r.Ref.Tag + "`"
			verCol = r.Version
		}
		if r.NewTag != "" && r.NewTag != r.Ref.Tag {
			tagCol += " → `" + r.NewTag + "`"
		}
		if r.NewVersion != "" && r.NewVersion != r.Version {
			verCol += " → " + r.NewVersion
		}
		fmt.Fprintf(out, "| %s | %s | %s | %s |\n", r.Slug, tagCol, verCol, r.action())
		if r.Truncated {
			fmt.Fprintf(out, "| | | | ⚠ tag listing truncated at page cap — newest tag may be missed |\n")
		}
	}

	if len(sideRows)+len(heldRows) > 0 {
		fmt.Fprintf(out, "\n| App | Side / held image | Status |\n|---|---|---|\n")
		for _, row := range sideRows {
			status := row.Status
			if row.Err != "" {
				status = "❌ error: " + row.Err
			}
			fmt.Fprintf(out, "| %s | %s | %s |\n", row.App, row.Image, status)
		}
		for _, row := range heldRows {
			status := row.Status
			if row.Err != "" {
				status = "❌ error: " + row.Err
			}
			fmt.Fprintf(out, "| %s | %s | %s |\n", row.App, row.Image, status)
		}
	}

	return changed, hadErr, nil
}

// checkApp queries the registry for one bumpable entry and, unless dryRun,
// rewrites its app.yaml in place. Two update signals are checked for every
// app: a newer matching tag (pickBestTag), and the current tag's digest
// having moved upstream (rolling tracks like ghost:6-alpine, odoo:18.0).
func checkApp(e appEntry, client *regClient, dryRun bool) result {
	r := result{appEntry: e}
	tags, truncated, err := client.tags(e.Ref.Host, e.Ref.Repo)
	r.Truncated = truncated
	if err != nil {
		r.Err = err.Error()
		return r
	}

	// A tracked entry (GH #1956) only moves within its track. Update takes
	// existing installs to the catalog's version, so crossing a major is a
	// reviewed change; the newer major is only reported.
	if e.Track != "" {
		if heldTag, _, ok := pickBestTag(e.TagP, tags); ok && !tagOnTrack(heldTag, e.Track) {
			r.HeldMajor = heldTag
		}
		var own []string
		for _, t := range tags {
			if tagOnTrack(t, e.Track) {
				own = append(own, t)
			}
		}
		tags = own
	}

	targetTag, targetParts := e.Ref.Tag, e.TagP
	bestTag, bestParts, advance := pickBestTag(e.TagP, tags)
	if advance {
		targetTag, targetParts = bestTag, bestParts
	}
	liveDigest, err := client.digest(e.Ref.Host, e.Ref.Repo, targetTag)
	if err != nil {
		r.Err = err.Error()
		return r
	}
	if !advance && liveDigest == e.Ref.Digest {
		return r // up to date
	}

	newVersion := e.Version
	switch e.Mode {
	case modePinned:
		if advance {
			newVersion = targetParts.coreString()
		}
	case modeTrack:
		if v := resolveConcrete(client, e.Ref.Host, e.Ref.Repo, targetParts, tags, liveDigest); v != "" {
			newVersion = v
		} else {
			r.Unresolved = true
		}
	}

	r.NewTag = targetTag
	r.NewVersion = newVersion
	r.NewDigest = liveDigest
	r.Major = targetParts.Core[0] != e.TagP.Core[0]
	r.Refresh = !advance
	if dryRun {
		return r
	}
	rewritten, err := rewriteAppYaml(e.Raw, e, targetTag, newVersion, liveDigest)
	if err == nil {
		err = os.WriteFile(e.Path, []byte(rewritten), 0o644)
	}
	if err != nil {
		r.Err = err.Error()
		r.NewTag, r.NewVersion, r.NewDigest = "", "", ""
	}
	return r
}

// checkAppDigest handles modeDigestOnly entries: same-tag digest refresh
// for unversioned tag schemes (latest, stable, version-YYYY-MM-DD).
func checkAppDigest(e appEntry, client *regClient, dryRun bool) result {
	r := result{appEntry: e}
	liveDigest, err := client.digest(e.Ref.Host, e.Ref.Repo, e.Ref.Tag)
	if err != nil {
		r.Err = err.Error()
		return r
	}
	if liveDigest == e.Ref.Digest {
		return r
	}
	r.NewTag = e.Ref.Tag
	r.NewVersion = e.Version
	r.NewDigest = liveDigest
	r.Refresh = true
	if dryRun {
		return r
	}
	rewritten, err := rewriteAppYaml(e.Raw, e, e.Ref.Tag, e.Version, liveDigest)
	if err == nil {
		err = os.WriteFile(e.Path, []byte(rewritten), 0o644)
	}
	if err != nil {
		r.Err = err.Error()
		r.NewTag, r.NewVersion, r.NewDigest = "", "", ""
	}
	return r
}

// processSideImages checks every side image in compose.yml.tmpl files and,
// on a moved digest, rewrites the compose line. Results are cached by
// host/repo/tag so the same ref in many apps is looked up once.
func processSideImages(client *regClient, entries []appEntry, dryRun bool) (rows []sideHeldRow, changed int, hadErr bool) {
	images, readErrs := collectSideImages(entries)
	for _, re := range readErrs {
		rows = append(rows, re)
		hadErr = true
	}
	digestCache := map[string]string{}
	composeContent := map[string]string{}
	composeDirty := map[string]bool{}
	fileContent := map[string]string{}
	type pendingRefresh struct {
		app   string
		image string
	}
	filePending := map[string][]pendingRefresh{}

	for _, img := range images {
		if img.ParseErr != "" {
			rows = append(rows, sideHeldRow{App: img.AppSlug, Image: img.Ref.Tag, Err: img.ParseErr})
			hadErr = true
			continue
		}
		displayName := img.Ref.Host + "/" + img.Ref.Repo + ":" + img.Ref.Tag
		key := displayName
		newDigest, ok := digestCache[key]
		if !ok {
			d, err := client.digest(img.Ref.Host, img.Ref.Repo, img.Ref.Tag)
			if err != nil {
				rows = append(rows, sideHeldRow{App: img.AppSlug, Image: displayName, Err: err.Error()})
				hadErr = true
				continue
			}
			newDigest = d
			digestCache[key] = d
		}
		if newDigest == img.Ref.Digest {
			rows = append(rows, sideHeldRow{App: img.AppSlug, Image: displayName, Status: "✅ up to date"})
			continue
		}
		if dryRun {
			rows = append(rows, sideHeldRow{App: img.AppSlug, Image: displayName, Status: "↻ digest refresh"})
			changed++
			continue
		}
		raw, ok := fileContent[img.ComposePath]
		if !ok {
			raw, ok = composeContent[img.ComposePath]
			if !ok {
				b, err := os.ReadFile(img.ComposePath)
				if err != nil {
					rows = append(rows, sideHeldRow{App: img.AppSlug, Image: displayName, Err: err.Error()})
					hadErr = true
					continue
				}
				raw = string(b)
				composeContent[img.ComposePath] = raw
			}
		}
		newRaw, err := rewriteImageChannelDigest(raw, img.LineStart, img.LineEnd, img.Ref.Digest, newDigest)
		if err != nil {
			rows = append(rows, sideHeldRow{App: img.AppSlug, Image: displayName, Err: err.Error()})
			hadErr = true
			continue
		}
		fileContent[img.ComposePath] = newRaw
		composeDirty[img.ComposePath] = true
		filePending[img.ComposePath] = append(filePending[img.ComposePath], pendingRefresh{img.AppSlug, displayName})
	}

	for p := range composeDirty {
		if dryRun {
			continue
		}
		if err := os.WriteFile(p, []byte(fileContent[p]), 0o644); err != nil {
			for _, pr := range filePending[p] {
				rows = append(rows, sideHeldRow{App: pr.app, Image: pr.image, Err: err.Error()})
			}
			hadErr = true
		} else {
			for _, pr := range filePending[p] {
				rows = append(rows, sideHeldRow{App: pr.app, Image: pr.image, Status: "↻ digest refresh"})
				changed++
			}
		}
	}
	return rows, changed, hadErr
}

// processHeldTracks checks each held track's image_channel for a moved
// digest and rewrites only the indented image_channel line.
func processHeldTracks(client *regClient, entries []appEntry, dryRun bool) (rows []sideHeldRow, changed int, hadErr bool) {
	digestCache := map[string]string{}
	appFiles := map[string]struct{}{}

	type heldPending struct {
		app   string
		image string
		track string
	}

	for _, e := range entries {
		if _, seen := appFiles[e.Path]; seen {
			continue
		}
		appFiles[e.Path] = struct{}{}

		b, err := os.ReadFile(e.Path)
		if err != nil {
			rows = append(rows, sideHeldRow{App: e.Slug, Err: err.Error()})
			hadErr = true
			continue
		}
		raw := string(b)
		tracks := collectHeldTracks(e.Slug, e.Path, raw)
		if len(tracks) == 0 {
			continue
		}

		orig := raw
		var filePending []heldPending
		for _, ht := range tracks {
			displayName := ht.Ref.Host + "/" + ht.Ref.Repo + ":" + ht.Ref.Tag
			if ht.Ref.Digest == "" {
				rows = append(rows, sideHeldRow{App: ht.AppSlug, Image: ht.Ref.Tag, Err: "held track image not digest-pinned"})
				hadErr = true
				continue
			}
			key := displayName
			newDigest, ok := digestCache[key]
			if !ok {
				d, err := client.digest(ht.Ref.Host, ht.Ref.Repo, ht.Ref.Tag)
				if err != nil {
					rows = append(rows, sideHeldRow{App: ht.AppSlug, Image: displayName, Err: err.Error()})
					hadErr = true
					continue
				}
				newDigest = d
				digestCache[key] = d
			}
			label := displayName + " (held track " + ht.Track + ")"
			if newDigest == ht.Ref.Digest {
				rows = append(rows, sideHeldRow{App: ht.AppSlug, Image: label, Status: "✅ up to date"})
				continue
			}
			if dryRun {
				rows = append(rows, sideHeldRow{App: ht.AppSlug, Image: label, Status: "↻ digest refresh (held track " + ht.Track + ") — version field left as-is; verify manually"})
				changed++
				continue
			}
			newRaw, err := rewriteImageChannelDigest(raw, ht.LineStart, ht.LineEnd, ht.Ref.Digest, newDigest)
			if err != nil {
				rows = append(rows, sideHeldRow{App: ht.AppSlug, Image: label, Err: err.Error()})
				hadErr = true
				continue
			}
			raw = newRaw
			filePending = append(filePending, heldPending{ht.AppSlug, label, ht.Track})
		}
		if raw != orig {
			if dryRun {
				for _, hp := range filePending {
					rows = append(rows, sideHeldRow{App: hp.app, Image: hp.image, Status: "↻ digest refresh (held track " + hp.track + ") — version field left as-is; verify manually"})
					changed++
				}
			} else {
				if err := os.WriteFile(e.Path, []byte(raw), 0o644); err != nil {
					for _, hp := range filePending {
						rows = append(rows, sideHeldRow{App: hp.app, Image: hp.image, Err: err.Error()})
					}
					hadErr = true
				} else {
					for _, hp := range filePending {
						rows = append(rows, sideHeldRow{App: hp.app, Image: hp.image, Status: "↻ digest refresh (held track " + hp.track + ") — version field left as-is; verify manually"})
						changed++
					}
				}
			}
		}
	}
	return rows, changed, hadErr
}

// tagOnTrack reports whether a tag's version core is on the track.
func tagOnTrack(tag, track string) bool {
	p, ok := parseTag(tag)
	return ok && onTrack(p.coreString(), track)
}

func main() {
	catalogDir := flag.String("catalog", "../install/docker-apps", "path to the docker-apps catalog")
	dryRun := flag.Bool("dry-run", false, "report only; do not rewrite app.yaml files")
	flag.Parse()

	var out strings.Builder
	changed, hadErr, err := run(*catalogDir, *dryRun, newRegClient(), &out)
	if err != nil {
		fmt.Fprintln(os.Stderr, "catalog-bump:", err)
		os.Exit(1)
	}
	fmt.Print(out.String())
	fmt.Printf("\n%d app(s) with updates.\n", changed)
	if hadErr {
		// Per-app registry failures are visible in the table; a non-zero
		// exit here would kill the whole weekly PR over one flaky registry.
		fmt.Fprintln(os.Stderr, "catalog-bump: some apps failed — see table")
	}
}
