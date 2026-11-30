package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/freehostname"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// jabali free-hostname — the free jabalihosted.com hostname from the CLI: what
// the server holds, and releasing it (the same calls as Server Settings).
// Claiming stays in the panel, which walks through the emailed code.
func newFreeHostnameCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "free-hostname",
		Short: "Show or release this server's free jabalihosted.com hostname",
	}
	cmd.AddCommand(newFreeHostnameStatusCmd(), newFreeHostnameReleaseCmd())
	return cmd
}

func freeHostnameStatusNow(ctx context.Context) (freehostname.Status, error) {
	cred, err := freehostname.Stored(ctx, sharedAgent)
	if err != nil && !errors.Is(err, freehostname.ErrNoCredential) {
		return freehostname.Status{}, err
	}
	s, err := repository.NewServerSettingsRepository(sharedDB).Get(ctx)
	if err != nil {
		return freehostname.Status{}, fmt.Errorf("read server settings: %w", err)
	}
	return freehostname.StatusOf(cred, s), nil
}

func newFreeHostnameStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "status",
		Short:   "Show the free hostname, whether the panel uses it, and whether the server's IP moved",
		Args:    cobra.NoArgs,
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()
			st, err := freeHostnameStatusNow(ctx)
			if err != nil {
				return err
			}
			if jsonOutput {
				return printJSON(st)
			}
			out := cmd.OutOrStdout()
			if !st.Registered {
				fmt.Fprintf(out, "No free hostname. The panel hostname is %s.\n", st.Hostname)
				return nil
			}
			use := "not used by the panel (the panel uses " + st.Hostname + ")"
			if st.InUse {
				use = "the panel's hostname"
			}
			fmt.Fprintf(out, "Free hostname: %s, %s\n", st.FQDN, use)
			if st.IPMoved {
				fmt.Fprintf(out, "It was claimed from %s, but the server's public IPv4 is now %s. "+
					"The hostname service removes it 7 days after the move. Claim a new one in "+
					"Server Settings → General (the old one is then released), or switch the panel "+
					"hostname and run: jabali free-hostname release\n", st.LabelIPv4, st.PublicIPv4)
			}
			return nil
		},
	}
}

func newFreeHostnameReleaseCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "release",
		Short: "Give the free hostname back and remove its credential (the panel must use another hostname first)",
		Long: "Releases this server's free jabalihosted.com hostname: the hostname service deletes its DNS\n" +
			"records, and the local credential and daily heartbeat are removed. It is refused while the\n" +
			"panel hostname is still that name; set another one first:\n" +
			"  jabali settings set hostname=<your.fqdn>",
		Args:    cobra.NoArgs,
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 45*time.Second)
			defer cancel()
			s, err := repository.NewServerSettingsRepository(sharedDB).Get(ctx)
			if err != nil {
				return fmt.Errorf("read server settings: %w", err)
			}
			fqdn, err := freehostname.ReleaseStored(ctx, sharedAgent, freehostname.HTTPClient(), s.Hostname)
			switch {
			case errors.Is(err, freehostname.ErrNoCredential):
				return errors.New("this server has no free hostname")
			case errors.Is(err, freehostname.ErrInUse):
				return fmt.Errorf("the panel still uses %s; set another hostname first (jabali settings set hostname=<your.fqdn>)", fqdn)
			case err != nil:
				return fmt.Errorf("release %s: %w", fqdn, err)
			}
			cliAuditOK(ctx, "settings.free_hostname_release", "server_settings", fqdn, nil)
			if jsonOutput {
				return printJSON(map[string]any{"released": fqdn})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "released %s\n", fqdn)
			return nil
		},
	}
}
