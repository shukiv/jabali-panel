package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// jabali python-app — admin CLI for the Python Application Manager
// (ADR-0131 / GH #203). Reads the DB directly + dispatches the agent, like the
// docker-app CLI. App creation stays in the panel UI/API (it allocates a port
// + attaches the nginx proxy rule); the CLI covers list/control/logs/delete.
func newPythonAppCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "python-app",
		Short: "Manage Python and Node.js apps (admin-only)",
	}
	cmd.AddCommand(
		newPythonAppListCmd(),
		newPythonAppControlCmd("start", "Start an app"),
		newPythonAppControlCmd("stop", "Stop an app"),
		newPythonAppControlCmd("restart", "Restart an app"),
		newPythonAppControlCmd("rebuild", "Build an app again on the next pass (npm or pip) and restart it when done"),
		newPythonAppLogsCmd(),
		newPythonAppDeleteCmd(),
		newPythonAppCreateCmd(),
		newPythonAppEnvCmd(),
		newPythonAppFrameworksCmd(),
		newPythonAppNodeVersionCmd(),
	)
	return cmd
}

// newPythonAppFrameworksCmd lists the JAB-164 framework marketplace entries
// usable with `python-app create --framework <slug>`.
func newPythonAppFrameworksCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "frameworks",
		Short: "List the Python frameworks installable via --framework",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cat := loadPyFrameworkCatalogCLI()
			if jsonOutput {
				return printJSON(cat.All())
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "%-12s %-8s %-9s %s\n", "SLUG", "TYPE", "SERVER", "DESCRIPTION")
			for _, e := range cat.All() {
				fmt.Fprintf(out, "%-12s %-8s %-9s %s\n", e.Slug, e.AppType, e.Server, e.Description)
			}
			return nil
		},
	}
}

func pythonAppRepoFromDB() repository.PythonAppRepository {
	return repository.NewPythonAppRepository(sharedDB)
}

func newPythonAppListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List Python and Node.js apps",
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			apps, err := pythonAppRepoFromDB().ListAll(ctx)
			if err != nil {
				return err
			}
			if jsonOutput {
				return printJSON(apps)
			}
			var userIDs, domainIDs []string
			for _, a := range apps {
				userIDs = append(userIDs, a.UserID)
				domainIDs = append(domainIDs, a.DomainID)
			}
			users, err := repository.NewUserRepository(sharedDB).FindByIDs(ctx, userIDs)
			if err != nil {
				return fmt.Errorf("load app owners: %w", err)
			}
			domains, err := repository.NewDomainRepository(sharedDB).FindByIDs(ctx, domainIDs)
			if err != nil {
				return fmt.Errorf("load app domains: %w", err)
			}
			return writePythonAppList(cmd.OutOrStdout(), apps, users, domains)
		},
	}
}

// writePythonAppList prints the `python-app list` table. USER and DOMAIN say
// whose app a row is (GH #2626); an owner or domain that can't be found shows
// its id.
func writePythonAppList(out io.Writer, apps []*models.PythonApp, users []models.User, domains []models.Domain) error {
	userName := make(map[string]string, len(users))
	for _, u := range users {
		if u.Username != nil && *u.Username != "" {
			userName[u.ID] = *u.Username
		} else {
			userName[u.ID] = u.Email
		}
	}
	domainName := make(map[string]string, len(domains))
	for _, d := range domains {
		domainName[d.ID] = d.Name
	}
	orID := func(m map[string]string, id string) string {
		if v := m[id]; v != "" {
			return v
		}
		return id
	}
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tUSER\tDOMAIN\tNAME\tRUNTIME\tMOUNT\tPORT\tSTATUS")
	for _, a := range apps {
		port := "-"
		if a.LoopbackPort != nil {
			port = fmt.Sprintf("%d", *a.LoopbackPort)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			a.ID, orID(userName, a.UserID), orID(domainName, a.DomainID), a.Name,
			pythonAppRuntimeLabel(a), a.BaseURI, port, a.Status)
	}
	return w.Flush()
}

// pythonAppRuntimeLabel is an app's RUNTIME column in `python-app list`.
func pythonAppRuntimeLabel(a *models.PythonApp) string {
	if a.Runtime == "node" {
		return fmt.Sprintf("node%s/%s", a.PythonVersion, a.AppType)
	}
	return fmt.Sprintf("py%s/%s", a.PythonVersion, a.AppType)
}

func newPythonAppControlCmd(verb, short string) *cobra.Command {
	return &cobra.Command{
		Use:     verb + " <app-id>",
		Short:   short,
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			// A suspended account's apps stay stopped until the suspension
			// is lifted.
			if verb != "stop" {
				app, err := repository.NewPythonAppRepository(sharedDB).FindByID(ctx, args[0])
				if err != nil {
					return fmt.Errorf("app %s: %w", args[0], err)
				}
				if u, err := userRepo().FindByID(ctx, app.UserID); err == nil && u != nil && u.Suspended {
					return fmt.Errorf("app %s belongs to a suspended account: its apps stay stopped until the suspension is lifted", args[0])
				}
				if err := containops.CheckAppStart(ctx, repository.NewAccountContainmentRepository(sharedDB), app); err != nil {
					return fmt.Errorf("app %s: %w", args[0], err)
				}
			}
			raw, err := sharedAgent.Call(ctx, "app.python.control",
				map[string]any{"app_id": args[0], "action": verb})
			if err != nil {
				return err
			}
			fmt.Println(string(raw))
			return nil
		},
	}
}

func newPythonAppLogsCmd() *cobra.Command {
	var lines int
	c := &cobra.Command{
		Use:     "logs <app-id>",
		Short:   "Show an app's recent logs",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			raw, err := sharedAgent.Call(ctx, "app.python.logs",
				map[string]any{"app_id": args[0], "lines": lines})
			if err != nil {
				return err
			}
			var r struct {
				Logs string `json:"logs"`
			}
			_ = json.Unmarshal(raw, &r)
			fmt.Print(r.Logs)
			return nil
		},
	}
	c.Flags().IntVar(&lines, "lines", 200, "number of log lines")
	return c
}

func newPythonAppDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "delete <app-id>",
		Short:   "Stop + remove an app (app files are kept)",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()
			repo := pythonAppRepoFromDB()
			app, err := repo.FindByID(ctx, args[0])
			if err != nil {
				return fmt.Errorf("app not found: %w", err)
			}
			// GH #2289: the row goes first, as in the API's delete, so a
			// reconciler apply can't write back the unit the remove takes down.
			if err := repo.Delete(ctx, app.ID); err != nil {
				return err
			}
			callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			if _, err := sharedAgent.Call(callCtx, "app.python.remove", map[string]any{"app_id": app.ID}); err != nil {
				fmt.Fprintf(os.Stderr, "warning: agent remove failed: %v (the reconciler removes the unit later)\n", err)
			}
			detachPythonRulesCLI(ctx, app)
			cliAuditOK(ctx, "python_app.delete", "python_app", app.ID, &app.UserID)
			fmt.Printf("deleted %s (%s)\n", app.Name, app.ID)
			return nil
		},
	}
}
