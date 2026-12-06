// Package nodeversions is the panel's one check of a Node.js app's major
// (ADR-0182): 22, the system's, or an allowlisted major the agent has
// installed under /opt/jabali/node. The API create, the app's version
// change and the CLI all go through Check, which fails closed: when the
// agent can't say what is installed, only 22 passes.
package nodeversions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// System is the system's Node.js major.
const System = agentwire.NodeSystemMajor

// Installable are the majors an admin can install.
func Installable() []string { return append([]string(nil), agentwire.NodeRuntimeMajors...) }

var (
	ErrNotAllowed   = errors.New("nodeversions: not a Node.js major apps can run on")
	ErrNotInstalled = errors.New("nodeversions: Node.js major not installed")
	ErrUnavailable  = errors.New("nodeversions: installed Node.js versions unavailable")
)

// Agent is the one call this package makes.
type Agent interface {
	Call(ctx context.Context, method string, params any) (json.RawMessage, error)
}

// Major is one entry of the agent's node.runtime.list.
type Major struct {
	Major       string   `json:"major"`
	System      bool     `json:"system,omitempty"`
	Installed   bool     `json:"installed"`
	Version     string   `json:"version,omitempty"`
	Versions    []string `json:"versions,omitempty"`
	LastError   string   `json:"last_error,omitempty"`
	LastErrorAt string   `json:"last_error_at,omitempty"`
}

// List is the agent's node.runtime.list.
type List struct {
	Arch     string  `json:"arch,omitempty"`
	Majors   []Major `json:"majors"`
	OpState  string  `json:"op_state,omitempty"`
	OpResult string  `json:"op_result,omitempty"`
}

// Fetch asks the agent what is installed.
func Fetch(ctx context.Context, ag Agent) (List, error) {
	var l List
	if ag == nil {
		return l, ErrUnavailable
	}
	raw, err := ag.Call(ctx, "node.runtime.list", map[string]any{})
	if err != nil {
		return l, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if err := json.Unmarshal(raw, &l); err != nil {
		return l, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return l, nil
}

// Allowed reports whether apps may run on major at all.
func Allowed(major string) bool {
	if major == System {
		return true
	}
	for _, m := range agentwire.NodeRuntimeMajors {
		if m == major {
			return true
		}
	}
	return false
}

// Installed are the majors an app can use now: 22, then each installed
// allowlisted major. On an agent error it is 22 alone, with the error.
func Installed(ctx context.Context, ag Agent) ([]string, error) {
	out := []string{System}
	l, err := Fetch(ctx, ag)
	if err != nil {
		return out, err
	}
	for _, m := range l.Majors {
		if m.Installed && !m.System && m.Major != System && Allowed(m.Major) {
			out = append(out, m.Major)
		}
	}
	return out, nil
}

// Check is the one check of an app's major: 22 always passes; any other
// must be allowlisted and installed.
func Check(ctx context.Context, ag Agent, major string) error {
	if major == System {
		return nil
	}
	if !Allowed(major) {
		return ErrNotAllowed
	}
	installed, err := Installed(ctx, ag)
	if err != nil {
		return err
	}
	for _, m := range installed {
		if m == major {
			return nil
		}
	}
	return ErrNotInstalled
}

// Describe is the message for a Check error, naming what can be used.
func Describe(err error, available []string) string {
	switch {
	case errors.Is(err, ErrNotAllowed):
		return "Node.js apps run on Node.js " + System + " or " + strings.Join(agentwire.NodeRuntimeMajors, ", ")
	case errors.Is(err, ErrNotInstalled):
		return "that Node.js version is not installed on this server; available: " + strings.Join(available, ", ")
	case errors.Is(err, ErrUnavailable):
		return "the installed Node.js versions could not be read; try again"
	}
	return err.Error()
}
