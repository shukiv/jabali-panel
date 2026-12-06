package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/nodeversions"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Node.js majors for apps (ADR-0182). The agent downloads, checks and
// installs them; this CLI is what the daily timer and the admin UI's
// background unit run.

const (
	// A download of about 50 MB, the signature check and the unpack.
	nodeInstallTimeout = 25 * time.Minute
	// update installs each installed major in turn.
	nodeUpdateTimeout = 60 * time.Minute
	// nodeRuntimeFailKind is the admin alert of a failed install or update:
	// one per failed run.
	nodeRuntimeFailKind = "node.runtime.update.fail"
)

func newNodeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "node",
		Short: "Node.js versions for apps (admin-only)",
	}
	cmd.AddCommand(newNodeVersionCmd())
	return cmd
}

func newNodeVersionCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "version",
		Short: "List, install, update and remove the Node.js majors apps can run on",
	}
	cmd.AddCommand(newNodeVersionListCmd(), newNodeVersionInstallCmd(), newNodeVersionUpdateCmd(), newNodeVersionRemoveCmd())
	return cmd
}

func newNodeVersionListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List the Node.js majors: the system's 22 and the installable ones",
		Args:    cobra.NoArgs,
		PreRunE: requireAgent,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			l, err := nodeversions.Fetch(ctx, sharedAgent)
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "MAJOR\tVERSION\tSTATE\tLAST ERROR")
			for _, m := range l.Majors {
				state := "not installed"
				switch {
				case m.System && m.Installed:
					state = "system"
				case m.Installed:
					state = "installed"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", m.Major, dashIfEmpty(m.Version), state, dashIfEmpty(m.LastError))
			}
			if err := w.Flush(); err != nil {
				return err
			}
			if l.OpState == "active" || l.OpState == "activating" {
				fmt.Fprintln(cmd.OutOrStdout(), "An install or update is running.")
			}
			return nil
		},
	}
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// checkInstallableMajor refuses 22 (the system's) and any major outside the
// allowlist before the agent is asked.
func checkInstallableMajor(major string) error {
	if major == nodeversions.System {
		return fmt.Errorf("Node.js %s is the system's; apt keeps it up to date", major)
	}
	for _, m := range nodeversions.Installable() {
		if m == major {
			return nil
		}
	}
	return fmt.Errorf("Node.js %q can't be installed; the majors are %s", major, strings.Join(nodeversions.Installable(), ", "))
}

func newNodeVersionInstallCmd() *cobra.Command {
	var version string
	c := &cobra.Command{
		Use:     "install <major>",
		Short:   "Install the latest release of a Node.js major (24 or 26)",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			major := args[0]
			if err := checkInstallableMajor(major); err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), nodeInstallTimeout)
			defer cancel()
			raw, err := sharedAgent.Call(ctx, "node.runtime.install", map[string]any{"major": major, "version": version})
			if err != nil {
				if !nodeRuntimeBusy(err) {
					publishNodeRuntimeFailure(ctx, cmd, "Node.js "+major+" install failed", err)
				}
				return err
			}
			var res struct {
				Version string `json:"version"`
				Changed bool   `json:"changed"`
			}
			_ = json.Unmarshal(raw, &res)
			if res.Changed {
				fmt.Fprintf(cmd.OutOrStdout(), "Installed Node.js %s.\n", res.Version)
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "Node.js %s is already installed.\n", res.Version)
			}
			return nil
		},
	}
	c.Flags().StringVar(&version, "version", "", "install this release of the major (like 24.22.0) instead of the latest; never one older than the installed release")
	return c
}

func newNodeVersionUpdateCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "update",
		Short:   "Install the newest patch of every installed major and restart its running apps",
		Args:    cobra.NoArgs,
		PreRunE: requireAgent,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(context.Background(), nodeUpdateTimeout)
			defer cancel()
			raw, err := sharedAgent.Call(ctx, "node.runtime.update", map[string]any{})
			if nodeRuntimeBusy(err) {
				fmt.Fprintln(cmd.OutOrStdout(), "Another Node.js install, update or remove is running; this update is skipped.")
				return nil
			}
			if err != nil {
				publishNodeRuntimeFailure(ctx, cmd, "Node.js update failed", err)
				return err
			}
			var res struct {
				Results []struct {
					Major     string   `json:"major"`
					Version   string   `json:"version"`
					Changed   bool     `json:"changed"`
					Restarted []string `json:"restarted"`
				} `json:"results"`
			}
			_ = json.Unmarshal(raw, &res)
			if len(res.Results) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No Node.js major besides the system's is installed; nothing to update.")
			}
			for _, r := range res.Results {
				if r.Changed {
					fmt.Fprintf(cmd.OutOrStdout(), "Node.js %s: now %s; restarted %d app(s).\n", r.Major, r.Version, len(r.Restarted))
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "Node.js %s: %s is the latest.\n", r.Major, r.Version)
				}
			}
			return nil
		},
	}
}

func newNodeVersionRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "remove <major>",
		Short:   "Remove an installed Node.js major no app uses",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			major := args[0]
			if err := checkInstallableMajor(major); err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if _, err := sharedAgent.Call(ctx, "node.runtime.remove", map[string]any{"major": major}); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Removed Node.js %s.\n", major)
			return nil
		},
	}
}

// nodeRuntimeBusy: the agent refused because another install, update or
// remove holds the lock. Not a failure to alert on: that run goes on.
func nodeRuntimeBusy(err error) bool {
	var ae *agentwire.AgentError
	return errors.As(err, &ae) && ae.Code == agentwire.CodeFailedPrecondition && ae.Message == agentwire.MsgNodeRuntimeBusy
}

// publishNodeRuntimeFailure raises the admin alert for a failed install or
// update, once per failed run. Best-effort: the command's own exit status and
// the error the admin's list shows stay the truth without Redis.
func publishNodeRuntimeFailure(ctx context.Context, cmd *cobra.Command, title string, cause error) {
	if requireRedis(cmd, nil) != nil || sharedRedis == nil {
		return
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := notifications.NewQueue(sharedRedis).Publish(pctx, notifications.Envelope{
		EventKind: nodeRuntimeFailKind,
		Severity:  "error",
		Title:     title,
		Body:      "Nothing changed: apps keep the release they run. " + cause.Error(),
		Deeplink:  "/jabali-admin/settings?tab=apps",
	}); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: failed to publish %s notification: %v\n", nodeRuntimeFailKind, err)
	}
}

// newPythonAppNodeVersionCmd moves a Node.js app to another major. The
// reconciler rebuilds and restarts it on its next pass.
func newPythonAppNodeVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "node-version <app-id> <major>",
		Short:   "Move a Node.js app to another Node.js major (22 or an installed one)",
		Args:    cobra.ExactArgs(2),
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			id, major := args[0], args[1]
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			apps := repository.NewPythonAppRepository(sharedDB)
			app, err := apps.FindByID(ctx, id)
			if err != nil {
				return fmt.Errorf("app %q: %w", id, err)
			}
			if app.Runtime != "node" {
				return fmt.Errorf("app %s is a Python app; only a Node.js app has a Node.js version", id)
			}
			if app.Status == models.PythonAppStatusBuilding {
				return fmt.Errorf("a build of app %s is running; change its Node.js version once it has finished", id)
			}
			if err := cliCheckNodeVersion(major); err != nil {
				return err
			}
			if app.PythonVersion == major {
				fmt.Fprintf(cmd.OutOrStdout(), "App %s already runs on Node.js %s.\n", id, major)
				return nil
			}
			if err := apps.SetPythonVersion(ctx, id, major); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "App %s moves to Node.js %s on the next reconcile: it is rebuilt and restarted.\n", id, major)
			return nil
		},
	}
}

// cliCheckNodeVersion is nodeversions.Check for the CLI: 22 needs no agent;
// another major asks it (fail closed).
func cliCheckNodeVersion(major string) error {
	if major == nodeversions.System {
		return nil
	}
	if sharedAgent == nil {
		if err := initAgent(); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := nodeversions.Check(ctx, sharedAgent, major); err != nil {
		avail, _ := nodeversions.Installed(ctx, sharedAgent)
		return fmt.Errorf("Node.js %s: %s", major, nodeversions.Describe(err, avail))
	}
	return nil
}
