package commands

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/textcut"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

//go:embed wp_stale_options.php
var staleOptionsFS embed.FS

const maxStaleOptionsOutput = 64 * 1024

type staleOptionsParams struct {
	OSUser      string `json:"os_user"`
	InstallPath string `json:"install_path"`
	Repair      bool   `json:"repair"`
}

type staleOptionsResult struct {
	Checked  bool     `json:"checked"`
	Ext      bool     `json:"ext"`
	Stale    int      `json:"stale"`
	Names    []string `json:"names"`
	Repaired bool     `json:"repaired"`
	Detail   string   `json:"detail,omitempty"`
}

var runStaleOptionsWP = runWPAsTenantOut

func staleOptionsPHP(repair bool) (string, error) {
	code, err := staleOptionsFS.ReadFile("wp_stale_options.php")
	if err != nil {
		return "", fmt.Errorf("read stale-options PHP: %w", err)
	}
	script := strings.TrimSpace(string(code))
	script = strings.TrimPrefix(script, "<?php")
	if repair {
		return "if (true) { $jabali_repair = true; }\n" + strings.TrimSpace(script), nil
	}
	return strings.TrimSpace(script), nil
}

func wordpressCacheStaleOptionsHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var p staleOptionsParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse params: %v", err)}
	}
	if p.OSUser == "" || p.InstallPath == "" {
		return nil, csInvalidArg("os_user and install_path are required")
	}
	code, err := staleOptionsPHP(p.Repair)
	if err != nil {
		return map[string]any{"checked": false, "detail": err.Error()}, nil
	}
	out, err := runStaleOptionsWP(ctx, p.OSUser, p.InstallPath, "eval", code, "--skip-plugins", "--skip-themes")
	if err != nil {
		return map[string]any{"checked": false, "detail": staleOptionsDetail(out, err)}, nil
	}
	if len(out) > maxStaleOptionsOutput {
		return map[string]any{"checked": false, "detail": "stale-options output exceeded limit"}, nil
	}
	var result staleOptionsResult
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &result); err != nil {
		return map[string]any{"checked": false, "detail": "invalid stale-options JSON output"}, nil
	}
	result.Checked = true
	if result.Names == nil {
		result.Names = []string{}
	}
	if result.Stale > 0 {
		msg := "wp stale options found"
		if result.Repaired {
			msg = "wp stale options repaired"
		}
		slog.InfoContext(ctx, msg,
			"os_user", p.OSUser,
			"install_path", p.InstallPath,
			"stale", result.Stale,
			"names", result.Names,
		)
	}
	return result, nil
}

func staleOptionsDetail(out string, err error) string {
	detail := strings.TrimSpace(out)
	if detail == "" {
		detail = err.Error()
	}
	if len(detail) > 512 {
		detail = textcut.Bytes(detail, 512)
	}
	return detail
}

func init() {
	Default.Register("wordpress.cache_stale_options", wordpressCacheStaleOptionsHandler)
}
