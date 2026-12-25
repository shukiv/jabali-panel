// docker_app.logs + docker_app.exec — diagnostics verbs for the M48
// marketplace.
//
// Why one file: they share the same slug-validation + dir-lookup
// pattern; splitting would just duplicate the prelude.
//
// logs is a one-shot snapshot of the compose project's logs, with no
// streaming. The UI calls it every 5s for a near-live view.
//
// exec runs one admin-only command in the first service container. It is
// not a TTY or shell. The blueprint defers interactive shells (xterm.js and
// a websocket) to a later phase, because the agent's NDJSON UDS transport
// is one-shot request/response and adapting it to a bidirectional stream is
// a separate design task. For now the operator pipes commands one at a time.
package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
	"unicode/utf8"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

type dockerAppLogsParams struct {
	Slug    string `json:"slug"`
	Lines   int    `json:"lines,omitempty"`   // default 200, max 10000
	Service string `json:"service,omitempty"` // optional; empty = all services
}

type dockerAppLogsResponse struct {
	Slug      string `json:"slug"`
	Logs      string `json:"logs"`
	Truncated bool   `json:"truncated,omitempty"`
}

const (
	// dockerAppLogsMaxBytes caps the log text one call returns.
	dockerAppLogsMaxBytes = 8 << 20
	// dockerAppExecMaxBytes caps each of stdout and stderr of one exec.
	dockerAppExecMaxBytes = 8 << 20
)

// runDockerComposeLogs runs `docker compose <args...>` in dir with stdout and
// stderr in one buffer capped at dockerAppLogsMaxBytes. At the cap compose is
// stopped, not drained; the output so far is returned with truncated=true and
// no error. It never refreshes the port firewall (logs never did).
func runDockerComposeLogs(ctx context.Context, dir string, args ...string) (out string, truncated bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := composeCommand(ctx, dir, args...)
	buf := &limitedBuffer{max: dockerAppLogsMaxBytes, onFull: cancel}
	cmd.Stdout, cmd.Stderr = buf, buf // same writer: os/exec shares one pipe
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Run()
	out = trimPartialRune(buf.buf.String())
	if buf.Truncated() {
		return out, true, nil
	}
	return out, false, err
}

// trimPartialRune drops an incomplete UTF-8 sequence from the end of s.
func trimPartialRune(s string) string {
	for i := 0; i < utf8.UTFMax && len(s) > 0; i++ {
		if r, size := utf8.DecodeLastRuneInString(s); r == utf8.RuneError && size <= 1 {
			s = s[:len(s)-1]
			continue
		}
		break
	}
	return s
}

func dockerAppLogsHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p dockerAppLogsParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse: %v", err)}
	}
	if err := validateSlug(p.Slug); err != nil {
		return nil, err
	}
	dir := filepath.Join(dockerAppDataRoot, p.Slug)
	if _, err := os.Stat(filepath.Join(dir, "compose.yml")); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeNotFound, Message: fmt.Sprintf("%s/compose.yml not found", dir)}
	}
	if p.Lines <= 0 {
		p.Lines = 200
	}
	if p.Lines > 10000 {
		p.Lines = 10000
	}

	args := []string{"logs", "--tail", strconv.Itoa(p.Lines), "--timestamps", "--no-color"}
	if p.Service != "" {
		// Defensive: same charset rule as slug. Service names come
		// from the compose project, themselves catalog-defined.
		if !dockerAppSlugRE.MatchString(p.Service) {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("invalid service %q", p.Service)}
		}
		args = append(args, p.Service)
	}
	out, truncated, err := runDockerComposeLogs(ctx, dir, args...)
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("docker compose logs failed: %v", err),
			Details: json.RawMessage(fmt.Sprintf(`{"stderr": %q}`, out)),
		}
	}
	return dockerAppLogsResponse{Slug: p.Slug, Logs: out, Truncated: truncated}, nil
}

type dockerAppExecParams struct {
	Slug    string `json:"slug"`
	Service string `json:"service,omitempty"` // empty = first service in compose
	Command string `json:"command"`           // single-shell-string command
}

type dockerAppExecResponse struct {
	Slug     string `json:"slug"`
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	// Set when that stream was cut at dockerAppExecMaxBytes.
	StdoutTruncated bool `json:"stdout_truncated,omitempty"`
	StderrTruncated bool `json:"stderr_truncated,omitempty"`
}

func dockerAppExecHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p dockerAppExecParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse: %v", err)}
	}
	if err := validateSlug(p.Slug); err != nil {
		return nil, err
	}
	if p.Command == "" {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "command is required"}
	}
	dir := filepath.Join(dockerAppDataRoot, p.Slug)
	if _, err := os.Stat(filepath.Join(dir, "compose.yml")); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeNotFound, Message: fmt.Sprintf("%s/compose.yml not found", dir)}
	}

	// service= empty -> docker compose exec uses the FIRST service.
	// We pass --no-TTY so the agent UDS doesn't try to allocate one.
	args := []string{"exec", "-T"}
	if p.Service != "" {
		if !dockerAppSlugRE.MatchString(p.Service) {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("invalid service %q", p.Service)}
		}
		args = append(args, p.Service)
	} else {
		// First service inferred via `docker compose ps --services`.
		out, err := runDockerCompose(ctx, dir, "ps", "--services")
		if err != nil || out == "" {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: "could not enumerate services"}
		}
		first := splitLines(out)[0]
		args = append(args, first)
	}
	args = append(args, "sh", "-c", p.Command)

	cmd := composeCommand(ctx, dir, args...)
	res := runWithStdoutStderr(cmd)
	return dockerAppExecResponse{
		Slug:            p.Slug,
		ExitCode:        res.ExitCode,
		Stdout:          res.Stdout,
		Stderr:          res.Stderr,
		StdoutTruncated: res.StdoutTruncated,
		StderrTruncated: res.StderrTruncated,
	}, nil
}

type execResult struct {
	Stdout, Stderr                   string
	ExitCode                         int
	StdoutTruncated, StderrTruncated bool
}

// runWithStdoutStderr runs the command with stdout and stderr each captured
// into a buffer capped at dockerAppExecMaxBytes (the child is never blocked or
// killed for being talkative). ExitCode is -1 when the process couldn't be
// started or ended without an exit status.
func runWithStdoutStderr(cmd *exec.Cmd) execResult {
	stdout := &limitedBuffer{max: dockerAppExecMaxBytes}
	stderr := &limitedBuffer{max: dockerAppExecMaxBytes}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	res := execResult{
		Stdout:          trimPartialRune(stdout.buf.String()),
		Stderr:          trimPartialRune(stderr.buf.String()),
		StdoutTruncated: stdout.Truncated(),
		StderrTruncated: stderr.Truncated(),
	}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			res.ExitCode = ee.ExitCode()
		} else {
			res.ExitCode = -1
			res.Stderr = err.Error()
		}
	}
	return res
}

func init() {
	Default.Register("docker_app.logs", dockerAppLogsHandler)
	Default.Register("docker_app.exec", dockerAppExecHandler)
}
