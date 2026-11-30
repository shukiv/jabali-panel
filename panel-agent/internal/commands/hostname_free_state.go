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
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// hostname.free.read and hostname.free.clear: the local side of releasing a
// free jabalihosted.com hostname. The credential file is root-only, so
// panel-api reads it through the agent and makes the release call to the
// service itself (ADR-0050: the agent never talks to third parties).

// hostnameEnvMaxBytes bounds a read; the real file is a few hundred bytes.
const hostnameEnvMaxBytes = 64 << 10

type hostnameFreeReadResult struct {
	Present bool   `json:"present"`
	Content string `json:"content,omitempty"`
}

// hostnameFreeRead returns the credential file. It holds the bearer token,
// which panel-api needs for the release call; panel-api received that token
// at claim time in the first place. A symlink or non-regular file is refused.
func hostnameFreeRead(_ context.Context, _ json.RawMessage) (any, error) {
	b, err := readHostnameEnv()
	if errors.Is(err, os.ErrNotExist) {
		return hostnameFreeReadResult{Present: false}, nil
	}
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}
	return hostnameFreeReadResult{Present: true, Content: string(b)}, nil
}

func readHostnameEnv() ([]byte, error) {
	fi, err := os.Lstat(hostnameEnvPathVar)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", hostnameEnvPathVar)
	}
	f, err := os.Open(hostnameEnvPathVar)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, hostnameEnvMaxBytes))
}

type hostnameFreeClearParams struct {
	Label string `json:"label"`
}

// hostnameFreeClear removes the credential and turns off the heartbeat, but
// only while the file still names params.label: a claim that wrote a newer
// credential since the caller read it is left alone.
func hostnameFreeClear(ctx context.Context, params json.RawMessage) (any, error) {
	var p hostnameFreeClearParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse params: %v", err)}
	}
	if !freeLabelRegex.MatchString(p.Label) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "invalid label"}
	}
	b, err := readHostnameEnv()
	if errors.Is(err, os.ErrNotExist) {
		return okBody{Ok: true}, nil
	}
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}
	if got := hostnameEnvValue(b, "LABEL"); got != p.Label {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition,
			Message: "the stored free hostname changed since it was read; nothing removed"}
	}
	if os.Getenv("JABALI_HOSTNAME_SKIP_SYSTEMD") == "" {
		_ = execCommandContext(ctx, "systemctl", "disable", "--now", "jabali-hostname-heartbeat.timer").Run()
	}
	if err := os.Remove(hostnameEnvPathVar); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("remove %s: %v", hostnameEnvPathVar, err)}
	}
	return okBody{Ok: true}, nil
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

func init() {
	Default.Register("hostname.free.read", hostnameFreeRead)
	Default.Register("hostname.free.clear", hostnameFreeClear)
}
