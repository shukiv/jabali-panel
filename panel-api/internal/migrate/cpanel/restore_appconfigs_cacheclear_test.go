package cpanel

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
)

// deleteOnlyAgent mirrors the agent's files.delete handler: the path is
// confined to the scope, a non-recursive delete refuses a non-empty
// directory, and a recursive delete walks via held directory fds.
type deleteOnlyAgent struct {
	scope *filesafe.Scope
}

func (a *deleteOnlyAgent) Call(ctx context.Context, command string, params any) (json.RawMessage, error) {
	if command != "files.delete" {
		return nil, &agent.AgentError{Code: agent.CodeUnknownCommand, Message: command}
	}
	p, ok := params.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("unexpected params %T", params)
	}
	path, _ := p["path"].(string)
	recursive, _ := p["recursive"].(bool)
	clean, err := a.scope.Clean(path)
	if err != nil {
		return nil, err
	}
	if recursive {
		err = a.scope.RemoveAllInScope(ctx, clean)
	} else {
		info, serr := a.scope.ExistsInScope(clean)
		if serr != nil {
			err = serr
		} else if info != nil {
			err = a.scope.RemoveInScope(clean, info.IsDir)
		}
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return json.RawMessage(`{"deleted":true}`), nil
}

func TestImportAppConfigs_CacheClear_DoesNotFollowSymlinks(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	docroot := filepath.Join(home, "domains", "example.test", "public_html")

	// Outside tree reachable only through a symlinked intermediate component.
	outsidePHP := filepath.Join(outside, "php")
	if err := os.MkdirAll(outsidePHP, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(outsidePHP, "keep.txt")
	if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(docroot, "sites", "default"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(docroot, "sites", "default", "files")); err != nil {
		t.Fatal(err)
	}

	// A real cache directory inside the docroot, non-empty.
	realCache := filepath.Join(docroot, "wp-content", "cache")
	if err := os.MkdirAll(filepath.Join(realCache, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realCache, "sub", "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	ag := &deleteOnlyAgent{scope: filesafe.NewScopeForTest("u1", "tester", home)}
	creds := map[string]DBCredential{"db": {}}
	res, err := ImportAppConfigs(context.Background(), ag, "u1", "tester", creds, []string{docroot})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("content behind a symlinked component was removed: %v", err)
	}
	if _, err := os.Stat(realCache); !os.IsNotExist(err) {
		t.Fatalf("real cache dir still present (err=%v); skipped=%v", err, res.Skipped)
	}
}
