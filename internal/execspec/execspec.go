// Package execspec is the contract between the agent and jabali-ssh-shell.
// Cron jobs use the same root-only spec file as background workers. Both
// sides validate each command against the account's passwd home.
//
// Errors never quote argv or env values: env values are secrets, and argv
// often carries them too.
package execspec

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	// EnvVar is the variable the worker unit's EnvironmentFile= sets.
	EnvVar = "JABALI_EXEC_SPEC"

	Version    = 1
	MaxDecoded = 64 << 10
	// A 1024-byte cron line can hold up to 512 single-byte tokens.
	MaxArgs = 520
	// MaxWorkerArgs keeps the existing background worker limit.
	MaxWorkerArgs = 64
	MaxArgBytes   = 4096
	MaxEnv        = 64
	MaxEnvValue   = 8192
	MaxWorkdir    = 1024
)

// Spec is one sandboxed command: what to run, with which extra environment,
// from which directory inside the account's home.
type Spec struct {
	V       int               `json:"v"`
	Argv    []string          `json:"argv"`
	Env     map[string]string `json:"env"`
	Workdir string            `json:"workdir"`
}

var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// reservedEnv are the sandbox's identity; a worker may not override them.
var reservedEnv = map[string]bool{"HOME": true, "USER": true, "LOGNAME": true, "SHELL": true}

// Validate checks a spec against the bounds of GH #2878. home is the
// account's home from its passwd entry, never from the environment.
func Validate(s Spec, home string) error {
	return validate(s, home, MaxArgs)
}

// ValidateWorker checks the unindexed background worker spec.
func ValidateWorker(s Spec, home string) error {
	return validate(s, home, MaxWorkerArgs)
}

func validate(s Spec, home string, maxArgs int) error {
	if s.V != Version {
		return fmt.Errorf("unsupported spec version %d", s.V)
	}
	if len(s.Argv) == 0 || len(s.Argv) > maxArgs {
		return fmt.Errorf("argv must have 1 to %d entries, has %d", maxArgs, len(s.Argv))
	}
	for i, a := range s.Argv {
		if a == "" || len(a) > MaxArgBytes {
			return fmt.Errorf("argv[%d] must be 1 to %d bytes", i, MaxArgBytes)
		}
		if strings.IndexByte(a, 0) >= 0 {
			return fmt.Errorf("argv[%d] contains a NUL byte", i)
		}
	}
	if len(s.Env) > MaxEnv {
		return fmt.Errorf("env must have at most %d entries, has %d", MaxEnv, len(s.Env))
	}
	for name, value := range s.Env {
		if !envNameRe.MatchString(name) {
			// The name is not echoed: a mistyped "NAME=secret" would leak.
			return errors.New("env has an invalid variable name")
		}
		if reservedEnv[name] {
			return fmt.Errorf("env may not set %s", name)
		}
		if len(value) > MaxEnvValue {
			return fmt.Errorf("env %s value is longer than %d bytes", name, MaxEnvValue)
		}
		if strings.IndexByte(value, 0) >= 0 {
			return fmt.Errorf("env %s value contains a NUL byte", name)
		}
	}
	if home == "" || home == "/" || !filepath.IsAbs(home) || filepath.Clean(home) != home {
		return errors.New("account home is not a clean absolute path")
	}
	w := s.Workdir
	if len(w) > MaxWorkdir {
		return fmt.Errorf("workdir is longer than %d bytes", MaxWorkdir)
	}
	if strings.ContainsAny(w, "\x00\r\n") {
		return errors.New("workdir contains a NUL, CR or LF")
	}
	if !filepath.IsAbs(w) || filepath.Clean(w) != w {
		return errors.New("workdir must be a clean absolute path")
	}
	if w != home && !strings.HasPrefix(w, home+"/") {
		return errors.New("workdir must be inside the account's home")
	}
	return nil
}

// Encode returns the spec as base64 (std) of its JSON, refusing one whose
// JSON is over MaxDecoded, which Decode would refuse.
func Encode(s Spec) (string, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return "", fmt.Errorf("encode spec: %w", err)
	}
	if len(raw) > MaxDecoded {
		return "", fmt.Errorf("spec is %d bytes, over the %d byte limit", len(raw), MaxDecoded)
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

// Decode parses base64 (std) JSON into a Spec: at most MaxDecoded bytes once
// decoded, no unknown fields, nothing after the object. It does not Validate.
func Decode(b64 string) (Spec, error) {
	var s Spec
	if len(b64) > base64.StdEncoding.EncodedLen(MaxDecoded) {
		return s, fmt.Errorf("spec is over the %d byte limit", MaxDecoded)
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return s, errors.New("spec is not valid base64")
	}
	if len(raw) > MaxDecoded {
		return s, fmt.Errorf("spec is over the %d byte limit", MaxDecoded)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return Spec{}, fmt.Errorf("parse spec: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Spec{}, errors.New("parse spec: data after the JSON object")
	}
	return s, nil
}
