package commands

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// vhostConvergeDir is the directory whose vhost files the startup converger
// reads. A variable so tests can point it at a temp dir.
var vhostConvergeDir = "/etc/nginx/sites-available"

// vhostConvergeExecTimeout bounds every command the converger runs: it runs
// before the agent serves its socket, so a hung nginx must not hold startup.
// A variable so tests can shorten it.
var vhostConvergeExecTimeout = 2 * time.Minute

// convergeChown sets a rewritten file's owner. Replaced by tests.
var convergeChown = os.Chown

const (
	linkCheckOld  = "disable_symlinks if_not_owner from=$document_root;"
	linkCheckNew  = "disable_symlinks if_not_owner;"
	acmeLocation  = "location ^~ /.well-known/acme-challenge/ {"
	acmeDocrootLn = "location @acme_docroot {"
)

func lineIndent(ln string) string { return ln[:len(ln)-len(strings.TrimLeft(ln, " \t"))] }

func lineEnding(ln string) string { return ln[len(strings.TrimRight(ln, "\r\n")):] }

// convergeLinkChecks applies the two vhost edits to one file's text and
// returns the new text. It touches nothing else: the old site-wide line loses
// its from= argument, and a /home/ ACME location without a disable_symlinks
// line gets one right after its try_files line.
func convergeLinkChecks(text string) string {
	lines := strings.SplitAfter(text, "\n")
	var out strings.Builder
	for i := 0; i < len(lines); i++ {
		ln := lines[i]
		trim := strings.TrimSpace(ln)
		if trim == linkCheckOld {
			out.WriteString(lineIndent(ln) + linkCheckNew + lineEnding(ln))
			continue
		}
		if trim != acmeLocation && trim != acmeDocrootLn {
			out.WriteString(ln)
			continue
		}
		// The block runs up to its closing brace.
		end := i + 1
		for end < len(lines) && strings.TrimSpace(lines[end]) != "}" {
			end++
		}
		block := lines[i:end]
		insertAfter := -1
		underHome, hasCheck := false, false
		for j, bl := range block {
			bt := strings.TrimSpace(bl)
			switch {
			case strings.HasPrefix(bt, "root "):
				underHome = strings.HasPrefix(strings.TrimSuffix(strings.TrimSpace(bt[len("root "):]), ";"), "/home/")
			case strings.HasPrefix(bt, "try_files ") && insertAfter < 0:
				insertAfter = j
			case strings.HasPrefix(bt, "disable_symlinks "):
				hasCheck = true
			}
		}
		for j, bl := range block {
			out.WriteString(bl)
			if j == insertAfter && underHome && !hasCheck {
				nl := lineEnding(bl)
				if nl == "" {
					nl = "\n"
					out.WriteString(nl)
				}
				out.WriteString(lineIndent(bl) + linkCheckNew + nl)
			}
		}
		i = end - 1
	}
	return out.String()
}

// writeFileKeepingOwner replaces path atomically (temp file in the same dir,
// then rename) with the given mode and owner.
func writeFileKeepingOwner(path string, data []byte, mode os.FileMode, uid, gid int) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".converge-*")
	if err != nil {
		return fmt.Errorf("temp file for %s: %w", path, err)
	}
	tmp := f.Name()
	fail := func(err error) error { f.Close(); os.Remove(tmp); return err }
	if _, err := f.Write(data); err != nil {
		return fail(fmt.Errorf("write %s: %w", tmp, err))
	}
	if err := f.Chmod(mode); err != nil {
		return fail(fmt.Errorf("chmod %s: %w", tmp, err))
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("close %s: %w", tmp, err)
	}
	if err := convergeChown(tmp, uid, gid); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("chown %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("rename %s: %w", path, err)
	}
	return nil
}

// ConvergeVhostLinkChecks brings vhost files already on disk up to the current
// link-owner checks, at agent start, without waiting for a re-render (a
// domain whose docroot step fails never re-renders its vhost). Best-effort:
// every failure is logged and the agent carries on.
// Every command it runs shares one timeout; hitting it fails that command
// like any other error (baseline: change nothing; second nginx -t: restore).
func ConvergeVhostLinkChecks(ctx context.Context, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, vhostConvergeExecTimeout)
	defer cancel()
	convergeVhostLinkChecks(ctx, log)
}

type convergedFile struct {
	path     string
	orig     []byte
	mode     os.FileMode
	uid, gid int
}

// convergeVhostLinkChecks returns the sorted names of the files it changed
// and kept.
func convergeVhostLinkChecks(ctx context.Context, log *slog.Logger) []string {
	nginxOpMu.Lock()
	defer nginxOpMu.Unlock()

	entries, err := os.ReadDir(vhostConvergeDir)
	if err != nil {
		log.Warn("vhost link-check converge: read dir", "dir", vhostConvergeDir, "err", err)
		return nil
	}
	type pending struct {
		convergedFile
		next []byte
	}
	var todo []pending
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".conf") {
			continue
		}
		path := filepath.Join(vhostConvergeDir, e.Name())
		fi, err := os.Lstat(path)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		orig, err := os.ReadFile(path)
		if err != nil {
			log.Warn("vhost link-check converge: read", "file", e.Name(), "err", err)
			continue
		}
		next := convergeLinkChecks(string(orig))
		if next == string(orig) {
			continue
		}
		cf := convergedFile{path: path, orig: orig, mode: fi.Mode().Perm()}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			cf.uid, cf.gid = int(st.Uid), int(st.Gid)
		}
		todo = append(todo, pending{cf, []byte(next)})
	}
	if len(todo) == 0 {
		return nil
	}

	// A baseline that already fails is someone else's breakage: change nothing.
	if err := execCommandContext(ctx, "nginx", "-t").Run(); err != nil {
		log.Warn("nginx -t fails before any change; link checks not applied", "err", err)
		return nil
	}
	var changed []convergedFile
	var names []string
	for _, p := range todo {
		if err := writeFileKeepingOwner(p.path, p.next, p.mode, p.uid, p.gid); err != nil {
			log.Warn("vhost link-check converge: write", "file", filepath.Base(p.path), "err", err)
			continue
		}
		changed = append(changed, p.convergedFile)
		names = append(names, filepath.Base(p.path))
	}
	if len(changed) == 0 {
		return nil
	}
	sort.Strings(names)

	var out bytes.Buffer
	test := execCommandContext(ctx, "nginx", "-t")
	test.Stdout, test.Stderr = &out, &out
	if err := test.Run(); err != nil {
		for _, cf := range changed {
			if rerr := writeFileKeepingOwner(cf.path, cf.orig, cf.mode, cf.uid, cf.gid); rerr != nil {
				log.Error("vhost link-check converge: restore", "file", filepath.Base(cf.path), "err", rerr)
			}
		}
		log.Error("vhost link-check converge: nginx -t failed, files restored",
			"files", strings.Join(names, ","), "err", err, "output", strings.TrimSpace(out.String()))
		return nil
	}
	out.Reset()
	reload := execCommandContext(ctx, "systemctl", "reload", "nginx")
	reload.Stdout, reload.Stderr = &out, &out
	if err := reload.Run(); err != nil {
		log.Warn("vhost link-check converge: reload nginx", "err", err, "output", strings.TrimSpace(out.String()))
	}
	log.Info(fmt.Sprintf("vhost link-check converge: %d vhost file(s) updated: %s", len(names), strings.Join(names, ", ")))
	return names
}
