package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"time"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/freehostname"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// jabali free-hostname — the free jabalihosted.com hostname from the CLI: what
// the server holds, and releasing it. Run as root: the credential (and its
// token) is a root-only file, and this is the only place a release reads it.
// The panel's Release goes through the agent, which runs this command.
// Claiming stays in the panel, which walks through the emailed code.
func newFreeHostnameCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "free-hostname",
		Short: "Show or release this server's free jabalihosted.com hostname",
	}
	cmd.AddCommand(newFreeHostnameStatusCmd(), newFreeHostnameReleaseCmd())
	return cmd
}

// heldOnDisk names what the credential files hold (root only).
func heldOnDisk() (freehostname.HeldState, error) {
	var st freehostname.HeldState
	for _, slot := range []struct {
		path string
		dst  **freehostname.Held
	}{{freehostname.EnvPath, &st.Current}, {freehostname.PrevPath(), &st.Previous}} {
		cred, err := freehostname.ReadCredential(slot.path)
		if errors.Is(err, freehostname.ErrNoCredential) {
			continue
		}
		if err != nil {
			return st, err
		}
		*slot.dst = &freehostname.Held{Label: cred.Label, FQDN: cred.FQDN}
	}
	return st, nil
}

func newFreeHostnameStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "status",
		Short:   "Show the free hostname, what uses it, and whether the server's IP moved",
		Args:    cobra.NoArgs,
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			held, err := heldOnDisk()
			if err != nil {
				return err
			}
			s, err := repository.NewServerSettingsRepository(sharedDB).Get(ctx)
			if err != nil {
				return fmt.Errorf("read server settings: %w", err)
			}
			st := freehostname.StatusOf(held, s)
			if jsonOutput {
				return printJSON(st)
			}
			out := cmd.OutOrStdout()
			if !st.Registered {
				fmt.Fprintf(out, "No free hostname. The panel hostname is %s.\n", st.Hostname)
			} else {
				fmt.Fprintf(out, "Free hostname: %s\n", st.FQDN)
				if len(st.UsedBy) > 0 {
					fmt.Fprintf(out, "  in use by: %v\n", st.UsedBy)
				} else {
					fmt.Fprintf(out, "  not in use (the panel uses %s): jabali free-hostname release\n", st.Hostname)
				}
				if st.IPMoved {
					fmt.Fprintf(out, "  claimed from %s, but the server's public IPv4 is now %s: claim a new one in "+
						"Server Settings → General (the old one is then released)\n", st.LabelIPv4, st.PublicIPv4)
				}
			}
			if p := st.Previous; p != nil {
				fmt.Fprintf(out, "Previous free hostname, not released yet: %s\n", p.FQDN)
				if len(p.UsedBy) > 0 {
					fmt.Fprintf(out, "  still in use by: %v\n", p.UsedBy)
				} else {
					fmt.Fprintln(out, "  release it: jabali free-hostname release --previous")
				}
			}
			return nil
		},
	}
}

var cliIssuedLabel = regexp.MustCompile(`^\d{1,3}-\d{1,3}-\d{1,3}-\d{1,3}(-[a-z])?$`)

func newFreeHostnameReleaseCmd() *cobra.Command {
	var previous bool
	var label string
	cmd := &cobra.Command{
		Use:   "release",
		Short: "Give the free hostname back and remove its credential (nothing may still use it)",
		Long: "Releases this server's free jabalihosted.com hostname: the hostname service deletes its DNS\n" +
			"records, and the local credential and daily heartbeat are removed. It is refused while the panel\n" +
			"hostname, the mail hostname or the preview URLs are still under that name; move them first:\n" +
			"  jabali settings set hostname=<your.fqdn>\n" +
			"--previous releases a name a claim replaced (after an IP move).",
		Args:         cobra.NoArgs,
		PreRunE:      requireDB,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if label != "" && !cliIssuedLabel.MatchString(label) {
				return errors.New("--label must be a free-hostname label such as 203-0-113-7")
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 45*time.Second)
			defer cancel()
			s, err := repository.NewServerSettingsRepository(sharedDB).Get(ctx)
			if err != nil {
				return fmt.Errorf("read server settings: %w", err)
			}
			out := freehostname.ReleaseLocal(ctx, freehostname.HTTPClient(), s, previous, label, func() {
				_ = exec.CommandContext(ctx, "systemctl", "disable", "--now", "jabali-hostname-heartbeat.timer").Run()
			})
			if out.Released != "" {
				cliAuditOK(ctx, "settings.free_hostname_release", "server_settings", out.Released, nil)
			}
			if jsonOutput {
				if err := printJSON(out); err != nil {
					return err
				}
			} else if out.Error == "" {
				fmt.Fprintf(cmd.OutOrStdout(), "released %s\n", out.Released)
			}
			if out.Error != "" {
				return fmt.Errorf("%s: %s", out.Error, out.Message)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&previous, "previous", false, "release the name a claim replaced, not the current one")
	cmd.Flags().StringVar(&label, "label", "", "release only if the stored name is still this label")
	return cmd
}
