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
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"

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
		if !credsKeyAllowed(k) {
			return nil, fmt.Errorf("invalid_arg: env key %q is not allowed", k)
		}
		if k == "GOOGLE_APPLICATION_CREDENTIALS" {
			if err := gcsCredsFileOK(v); err != nil {
				return nil, fmt.Errorf("invalid_arg: %v", err)
			}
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

var (
	// credsFileOwnerUID is the uid that must own a GOOGLE_APPLICATION_CREDENTIALS
	// file and every parent directory. Tests set it to os.Getuid().
	credsFileOwnerUID = 0

	// credsFileWalkStop is the directory at which the parent-directory walk
	// stops. Default "/". Tests set it to t.TempDir() so the sticky /tmp
	// doesn't break the check.
	credsFileWalkStop = "/"
)

var _allowedCredsKeys = map[string]bool{
	"AWS_ACCESS_KEY_ID":              true,
	"AWS_SECRET_ACCESS_KEY":          true,
	"AWS_SESSION_TOKEN":              true,
	"AWS_DEFAULT_REGION":             true,
	"AWS_REGION":                     true,
	"B2_ACCOUNT_ID":                  true,
	"B2_ACCOUNT_KEY":                 true,
	"AZURE_ACCOUNT_NAME":             true,
	"AZURE_ACCOUNT_KEY":              true,
	"AZURE_ACCOUNT_SAS":              true,
	"AZURE_ENDPOINT_SUFFIX":          true,
	"GOOGLE_PROJECT_ID":              true,
	"GOOGLE_APPLICATION_CREDENTIALS": true,
	"GOOGLE_ACCESS_TOKEN":            true,
	"RESTIC_REST_USERNAME":           true,
	"RESTIC_REST_PASSWORD":           true,
	"SSHPASS":                        true,
}

func credsKeyAllowed(k string) bool {
	return _allowedCredsKeys[k]
}

func gcsCredsFileOK(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("GOOGLE_APPLICATION_CREDENTIALS must be an absolute, clean path")
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("GOOGLE_APPLICATION_CREDENTIALS file lstat: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("GOOGLE_APPLICATION_CREDENTIALS must not be a symlink")
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("GOOGLE_APPLICATION_CREDENTIALS must be a regular file")
	}
	uid := fi.Sys().(*syscall.Stat_t).Uid
	if uid != uint32(credsFileOwnerUID) {
		return fmt.Errorf("GOOGLE_APPLICATION_CREDENTIALS must be owned by uid %d", credsFileOwnerUID)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("GOOGLE_APPLICATION_CREDENTIALS must not be group- or other-writable")
	}
	if fi.Size() > 64*1024 {
		return fmt.Errorf("GOOGLE_APPLICATION_CREDENTIALS is too large (max 64 KiB)")
	}

	dir := filepath.Dir(path)
	for {
		di, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("GOOGLE_APPLICATION_CREDENTIALS parent %s lstat: %w", dir, err)
		}
		if di.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("GOOGLE_APPLICATION_CREDENTIALS parent %s must not be a symlink", dir)
		}
		if !di.IsDir() {
			return fmt.Errorf("GOOGLE_APPLICATION_CREDENTIALS parent %s must be a directory", dir)
		}
		duid := di.Sys().(*syscall.Stat_t).Uid
		if duid != uint32(credsFileOwnerUID) {
			return fmt.Errorf("GOOGLE_APPLICATION_CREDENTIALS parent %s must be owned by uid %d", dir, credsFileOwnerUID)
		}
		if di.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("GOOGLE_APPLICATION_CREDENTIALS parent %s must not be group- or other-writable", dir)
		}
		if dir == credsFileWalkStop {
			break
		}
		next := filepath.Dir(dir)
		if next == dir {
			break
		}
		dir = next
	}

	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("GOOGLE_APPLICATION_CREDENTIALS open: %w", err)
	}
	defer f.Close()
	var parsed struct {
		Type string `json:"type"`
	}
	if err := json.NewDecoder(io.LimitReader(f, 64*1024+1)).Decode(&parsed); err != nil {
		return fmt.Errorf("GOOGLE_APPLICATION_CREDENTIALS is not a valid JSON key file")
	}
	switch parsed.Type {
	case "":
		return fmt.Errorf(`GOOGLE_APPLICATION_CREDENTIALS has no "type" field`)
	case "service_account":
		return nil
	default:
		return fmt.Errorf("GOOGLE_APPLICATION_CREDENTIALS type is not allowed (only service_account)")
	}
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
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		if k == "GOOGLE_APPLICATION_CREDENTIALS" {
			if err := gcsCredsFileOK(v); err != nil {
				return nil, fmt.Errorf("load credentials: %v", err)
			}
		}
		if !credsKeyAllowed(k) {
			slog.Warn("backup credentials: ignored a variable that is not on the allowed list", "key", k, "path", path)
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
