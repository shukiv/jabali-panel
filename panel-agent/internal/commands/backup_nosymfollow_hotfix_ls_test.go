package commands

// Hotfix branch only: stable's backup.Client has no LsPaths (added on main with
// #2889). The integration test lists the snapshot through this instead. Drop
// this file and its one caller's change in the merge-back to main.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

type hotfixLsNode struct {
	Path       string `json:"path"`
	Type       string `json:"type"`
	StructType string `json:"struct_type"`
}

// hotfixLsPaths runs `restic ls --json <snapshot> <paths...>` against cfg's repo
// and returns the node lines.
func hotfixLsPaths(ctx context.Context, cfg backup.ResticConfig, snapshot string, paths []string) ([]hotfixLsNode, error) {
	args := append([]string{"--repo", cfg.Repo, "--password-file", cfg.PasswordFile, "ls", "--json", snapshot}, paths...)
	cmd := exec.CommandContext(ctx, "restic", args...)
	cmd.Env = append(os.Environ(), cfg.ExtraEnv...)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var nodes []hotfixLsNode
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var n hotfixLsNode
		if json.Unmarshal(sc.Bytes(), &n) == nil && n.StructType == "node" {
			nodes = append(nodes, n)
		}
	}
	return nodes, sc.Err()
}
