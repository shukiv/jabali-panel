package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// rsyncPartialNote returns a summary line when migration.rsync_remote_home
// reports a partial copy or leaves out entries. The agent returns success
// for rsync exit 23 (some files could not be read or transferred) and 24
// (source files vanished during the copy, e.g. a live Maildir), so without
// this line a partial copy would read as complete.
func rsyncPartialNote(label string, raw json.RawMessage) string {
	var r struct {
		Partial  bool     `json:"partial"`
		ExitCode int      `json:"exit_code"`
		Errors   []string `json:"errors"`
		LeftOut  []string `json:"left_out"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return ""
	}
	var notes []string
	if r.Partial {
		why := "some files could not be read or transferred"
		if r.ExitCode == 24 {
			why = "some source files changed or vanished during the copy; a re-run picks them up"
		}
		msg := fmt.Sprintf("%s: partial copy (rsync exit %d: %s)", label, r.ExitCode, why)
		if len(r.Errors) > 0 {
			msg += ": " + strings.Join(r.Errors, "; ")
		}
		notes = append(notes, msg)
	}
	if len(r.LeftOut) > 0 {
		notes = append(notes, fmt.Sprintf("%s: %d item(s) left out (links, device files, FIFOs or sockets are not copied): %s",
			label, len(r.LeftOut), strings.Join(r.LeftOut, "; ")))
	}
	return strings.Join(notes, "; ")
}
