// M30.1 follow-up — agent-side write of backup_destinations creds env
// files. /etc/jabali-panel/restic-remotes/<id>.env is created at
// install time with root:root 0700; panel-api (jabali user) cannot
// write into /etc under ProtectSystem=strict, so writes go via this
// agent command.
//
// Commands:
//
//	backup.dest.creds_write   — atomic write of <id>.env (0600 root:root)
//	backup.dest.creds_delete  — remove <id>.env
package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

// A var so tests can move it.
var credsDir = "/etc/jabali-panel/restic-remotes"

type credsWriteParams struct {
	DestID string            `json:"dest_id"`
	Env    map[string]string `json:"env"`
}

type credsWriteResult struct {
	Path string `json:"path"`
}

func backupDestCredsWriteHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var p credsWriteParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("invalid_arg: %w", err)
	}
	if !isValidULID(p.DestID) {
		return nil, fmt.Errorf("invalid_arg: dest_id must be a 26-char ULID")
	}
	if len(p.Env) == 0 {
		return nil, fmt.Errorf("invalid_arg: env map empty")
	}
	for k, v := range p.Env {
		if !validCredsKey(k) {
			return nil, fmt.Errorf("invalid_arg: bad env key %q", k)
		}
		if credsKeyDenied(k) {
			return nil, fmt.Errorf("invalid_arg: env key %q is not allowed", k)
		}
		if strings.ContainsAny(v, "\n\r") {
			return nil, fmt.Errorf("invalid_arg: env value for %q contains newline", k)
		}
	}
	if err := os.MkdirAll(credsDir, 0o700); err != nil {
		return nil, fmt.Errorf("mkdir %s: %w", credsDir, err)
	}
	final := filepath.Join(credsDir, p.DestID+".env")
	tmp, err := os.CreateTemp(credsDir, p.DestID+".env.*")
	if err != nil {
		return nil, fmt.Errorf("create temp: %w", err)
	}
	cleanup := func() { _ = os.Remove(tmp.Name()) }
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return nil, fmt.Errorf("chmod: %w", err)
	}
	for k, v := range p.Env {
		if _, err := fmt.Fprintf(tmp, "%s=%s\n", k, v); err != nil {
			_ = tmp.Close()
			cleanup()
			return nil, fmt.Errorf("write: %w", err)
		}
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return nil, fmt.Errorf("close: %w", err)
	}
	if err := os.Rename(tmp.Name(), final); err != nil {
		cleanup()
		return nil, fmt.Errorf("rename: %w", err)
	}
	return credsWriteResult{Path: final}, nil
}

type credsDeleteParams struct {
	DestID string `json:"dest_id"`
}

func backupDestCredsDeleteHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var p credsDeleteParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("invalid_arg: %w", err)
	}
	if !isValidULID(p.DestID) {
		return nil, fmt.Errorf("invalid_arg: dest_id must be a 26-char ULID")
	}
	path := filepath.Join(credsDir, p.DestID+".env")
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("remove %s: %w", path, err)
	}
	return map[string]string{"path": path, "status": "deleted"}, nil
}

func isValidULID(s string) bool {
	if len(s) != 26 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'A' && r <= 'Z':
		default:
			return false
		}
	}
	return true
}

func validCredsKey(k string) bool {
	if k == "" {
		return false
	}
	for i, r := range k {
		switch {
		case r >= 'A' && r <= 'Z':
		case r == '_':
		case i > 0 && r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return true
}

var deniedCredsKeys = map[string]bool{
	"PATH":                    true,
	"HOME":                    true,
	"IFS":                     true,
	"ENV":                     true,
	"BASH_ENV":                true,
	"SHELLOPTS":               true,
	"PS4":                     true,
	"GCONV_PATH":              true,
	"TMPDIR":                  true,
	"XDG_CACHE_HOME":          true,
	"XDG_CONFIG_HOME":         true,
	"RESTIC_PASSWORD":         true,
	"RESTIC_PASSWORD_FILE":    true,
	"RESTIC_PASSWORD_COMMAND": true,
	"RESTIC_REPOSITORY":       true,
	"RESTIC_REPOSITORY_FILE":  true,
	"RESTIC_CACHE_DIR":        true,
}

func credsKeyDenied(k string) bool {
	if deniedCredsKeys[k] {
		return true
	}
	if strings.HasPrefix(k, "LD_") {
		return true
	}
	return false
}

func bkLoadCredsEnv(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	base := filepath.Base(path)
	if !strings.HasSuffix(base, ".env") {
		return nil, fmt.Errorf("credentials_ref is not a destination credentials file")
	}
	id := base[:len(base)-4]
	if !isValidULID(id) {
		return nil, fmt.Errorf("credentials_ref is not a destination credentials file")
	}
	want := filepath.Join(credsDir, id+".env")
	if path != want {
		return nil, fmt.Errorf("credentials_ref is not a destination credentials file")
	}
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("credentials_ref is not a destination credentials file")
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("credentials_ref is not a destination credentials file")
	}
	lines, err := backup.LoadEnvFile(path)
	if err != nil {
		return nil, fmt.Errorf("load credentials: %w", err)
	}
	var out []string
	for _, l := range lines {
		k, _, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		if credsKeyDenied(k) {
			slog.Warn("backup credentials: ignored a variable that changes how programs run", "key", k, "path", path)
			continue
		}
		out = append(out, l)
	}
	return out, nil
}

func init() {
	Default.Register("backup.dest.creds_write", backupDestCredsWriteHandler)
	Default.Register("backup.dest.creds_delete", backupDestCredsDeleteHandler)
}
