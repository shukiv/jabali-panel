package commands

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/textcut"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// hostname.free.read and hostname.free.release: what free jabalihosted.com
// hostname the server holds, and giving it back. The credential's token stays
// root-side: read returns the name only, and release runs the root CLI
// (`jabali free-hostname release`), which reads the file itself and makes the
// call to the hostname service (the agent never talks to third parties).

// hostnameEnvMaxBytes bounds a read; the real file is a few hundred bytes.
const hostnameEnvMaxBytes = 64 << 10

// freeHostnameCLI is the panel CLI carrying `free-hostname release`.
var freeHostnameCLI = "/usr/local/bin/jabali"

// issuedLabelRegex is every label the hostname service issues (hostedsvc
// labelRe): a dash-encoded IPv4 with an optional single-letter suffix.
var issuedLabelRegex = regexp.MustCompile(`^\d{1,3}-\d{1,3}-\d{1,3}-\d{1,3}(-[a-z])?$`)

type hostnameFreeHeld struct {
	Label string `json:"label"`
	FQDN  string `json:"fqdn"`
}

type hostnameFreeReadResult struct {
	Current  *hostnameFreeHeld `json:"current,omitempty"`
	Previous *hostnameFreeHeld `json:"previous,omitempty"`
}

func hostnameEnvPrevPath() string { return hostnameEnvPathVar + ".prev" }

// hostnameFreeRead names the current credential and a previous one a claim
// replaced. Never the token or the email. A file whose name is malformed, a
// symlink or not a regular file reads as an error, not as "none".
func hostnameFreeRead(_ context.Context, _ json.RawMessage) (any, error) {
	var out hostnameFreeReadResult
	for _, slot := range []struct {
		path string
		dst  **hostnameFreeHeld
	}{{hostnameEnvPathVar, &out.Current}, {hostnameEnvPrevPath(), &out.Previous}} {
		held, err := readHeldName(slot.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
		}
		*slot.dst = held
	}
	return out, nil
}

func readHeldName(path string) (*hostnameFreeHeld, error) {
	b, err := readHostnameEnvFile(path)
	if err != nil {
		return nil, err
	}
	h := &hostnameFreeHeld{Label: hostnameEnvValue(b, "LABEL"), FQDN: hostnameEnvValue(b, "FQDN")}
	if !freeLabelRegex.MatchString(h.Label) || !freeFQDNRegex.MatchString(h.FQDN) {
		return nil, fmt.Errorf("%s: LABEL/FQDN malformed", path)
	}
	return h, nil
}

func readHostnameEnvFile(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, hostnameEnvMaxBytes))
}

// hostnameEnvValue is the first KEY= line's value, as the other readers take it.
func hostnameEnvValue(b []byte, key string) string {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok && k == key {
			return v
		}
	}
	return ""
}

type hostnameFreeReleaseParams struct {
	Previous bool   `json:"previous"`
	Label    string `json:"label"`
}

// hostnameFreeRelease runs `jabali free-hostname release --json` as root and
// returns what it prints: {"released": fqdn} or {"error": code, ...}.
func hostnameFreeRelease(ctx context.Context, params json.RawMessage) (any, error) {
	var p hostnameFreeReleaseParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse params: %v", err)}
	}
	// Only the shape the service issues (a dashed IPv4, optional -a..-z
	// suffix): never something that starts with "-" and reads as a flag.
	if !issuedLabelRegex.MatchString(p.Label) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "invalid label"}
	}
	args := []string{"free-hostname", "release", "--json", "--label=" + p.Label}
	if p.Previous {
		args = append(args, "--previous")
	}
	cmd := execCommandContext(ctx, freeHostnameCLI, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	// The CLI exits 1 on a refusal and still prints its JSON outcome.
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("run free-hostname release: %v", err)}
	}
	if !json.Valid(bytes.TrimSpace(out)) || len(bytes.TrimSpace(out)) == 0 {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 300 {
			msg = textcut.Bytes(msg, 300)
		}
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: "free-hostname release: " + msg}
	}
	return json.RawMessage(bytes.TrimSpace(out)), nil
}

func init() {
	Default.Register("hostname.free.read", hostnameFreeRead)
	Default.Register("hostname.free.release", hostnameFreeRelease)
}
