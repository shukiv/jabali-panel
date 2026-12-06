package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// appsec_hostmode_cmd.go — GH #1641.
//
// Per-host AppSec mode. Where `appsec exclusion` drops ONE rule for ONE path,
// this is the coarse tool for a host that trips a rotating set of rules — a
// Flarum forum where users legitimately paste SQL/shell into post bodies.
// "detect" puts the host into detection-only: the CRS rules still evaluate, but
// the anomaly-score BLOCK is suppressed, so the host stops returning 403s from
// CRS. Native virtual-patches (direct deny) and the behavioural IP bouncer are
// unaffected. Note the trade: with no block, CrowdSec logs no AppSec event for
// that host, so `jabali appsec explain` (which reads blocks) shows nothing for
// it while it is in detect. See appseccfg.RenderHostModes.

func crsHostModeRepo() repository.CRSHostModeRepository {
	return repository.NewCRSHostModeRepository(sharedDB)
}

func newAppSecHostModeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "host-mode",
		Short: "Manage per-host AppSec mode (detection-only)",
		Long: "Put a host into detection-only, for a host whose ordinary traffic trips a\n" +
			"rotating set of CRS rules (e.g. a Flarum forum where users paste SQL/code).\n\n" +
			"'detect' suppresses only the CRS anomaly-score BLOCK for that host: the CRS\n" +
			"rules still evaluate, the native virtual-patch rules still block scanners, and\n" +
			"the behavioural IP bouncer is untouched. It is a deliberate, host-scoped\n" +
			"posture — not 'AppSec off'.\n\n" +
			"Trade-off: with the block gone, CrowdSec records no AppSec event for the host,\n" +
			"so `jabali appsec explain` (which reads blocks) shows nothing for it while it\n" +
			"is in detect. You gain: the host stops 403-ing on CRS false positives, without\n" +
			"losing virtual-patch protection or the IP bouncer.",
	}
	cmd.AddCommand(newAppSecHostModeSetCmd(), newAppSecHostModeListCmd(), newAppSecHostModeClearCmd())
	return cmd
}

func newAppSecHostModeSetCmd() *cobra.Command {
	var host, mode, note string
	cmd := &cobra.Command{
		Use:     "set",
		Short:   "Set a host's AppSec mode (host is required; mode defaults to detect)",
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()

			// Normalize once, here, so the stored row, the rendered @streq host and
			// a later `clear --host` key are byte-identical (RenderHostModes also
			// lowercases; without this the row could store mixed case that clear
			// then fails to match).
			host = strings.ToLower(strings.TrimSpace(host))
			mode = strings.TrimSpace(mode)

			m := appseccfg.HostMode{Host: host, Mode: mode, Note: note}
			if err := appseccfg.ValidateHostMode(m); err != nil {
				return err
			}
			row := &models.CRSHostMode{ID: ids.NewULID(), Host: host, Mode: mode, Note: note}
			if err := crsHostModeRepo().Upsert(ctx, row); err != nil {
				return fmt.Errorf("save host mode: %w", err)
			}
			cliAuditOK(ctx, "appsec.host_mode_set", "crs_host_mode", host, nil)
			if jsonOutput {
				return printJSON(map[string]any{"host": host, "mode": mode})
			}
			fmt.Fprintf(cmd.OutOrStdout(),
				"set %s → %s (detection-only: CRS stops blocking this host; native\n"+
					"  virtual-patches and the IP bouncer still block. Note: while in detect the\n"+
					"  host produces no CRS block events, so `jabali appsec explain` shows nothing\n"+
					"  for it.)\n"+
					"  apply with: jabali appsec render-config --reconcile --reload\n",
				host, mode)
			return nil
		},
	}
	cmd.Flags().StringVar(&host, "host", "", "hostname to set the mode for (required)")
	cmd.Flags().StringVar(&mode, "mode", appseccfg.HostModeDetect, "AppSec mode (only 'detect' is supported)")
	cmd.Flags().StringVar(&note, "note", "", "why this host is in this mode")
	_ = cmd.MarkFlagRequired("host")
	return cmd
}

func newAppSecHostModeListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List per-host AppSec modes",
		Args:    cobra.NoArgs,
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			repo := crsHostModeRepo()
			stored, err := repo.ListStored(ctx)
			if err != nil {
				return fmt.Errorf("list host modes: %w", err)
			}
			effective, err := repo.List(ctx)
			if err != nil {
				return fmt.Errorf("list effective host modes: %w", err)
			}
			var derived []models.CRSHostMode
			for _, r := range effective {
				if r.ID == "" {
					derived = append(derived, r)
				}
			}
			if jsonOutput {
				return printJSON(map[string]any{
					"host_modes":          stored,
					"domain_detect_hosts": derived,
					"total":               len(stored),
				})
			}
			if len(stored) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No per-host AppSec modes.")
			} else {
				w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
				fmt.Fprintln(w, "HOST\tMODE\tNOTE")
				for _, r := range stored {
					fmt.Fprintf(w, "%s\t%s\t%s\n", r.Host, r.Mode, r.Note)
				}
				if err := w.Flush(); err != nil {
					return err
				}
			}
			fmt.Fprintln(cmd.OutOrStdout(), "\nSet by a domain's detection-only switch:")
			if len(derived) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "(none)")
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "HOST\tMODE\tNOTE")
			for _, r := range derived {
				fmt.Fprintf(w, "%s\t%s\t%s\n", r.Host, r.Mode, r.Note)
			}
			return w.Flush()
		},
	}
}

func newAppSecHostModeClearCmd() *cobra.Command {
	var host string
	cmd := &cobra.Command{
		Use:     "clear",
		Short:   "Clear a host's mode, restoring full blocking",
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			// Same normalization as `set` so the key matches the stored/rendered host.
			host = strings.ToLower(strings.TrimSpace(host))
			repo := crsHostModeRepo()
			stored, err := repo.ListStored(ctx)
			if err != nil {
				return fmt.Errorf("list host modes: %w", err)
			}
			hasStored := false
			for _, r := range stored {
				if strings.EqualFold(r.Host, host) {
					hasStored = true
					break
				}
			}
			if !hasStored {
				effective, lerr := repo.List(ctx)
				if lerr != nil {
					return fmt.Errorf("list effective host modes: %w", lerr)
				}
				for _, r := range effective {
					if r.ID == "" && strings.EqualFold(r.Host, host) {
						return fmt.Errorf("%s is in detection-only through its domain's switch: turn it off under Edit Domain → Security", host)
					}
				}
				return fmt.Errorf("no AppSec mode set for host %q — nothing to clear (see `jabali appsec host-mode list`)", host)
			}
			if err := repo.DeleteByHost(ctx, host); err != nil {
				if errors.Is(err, repository.ErrNotFound) {
					return fmt.Errorf("no AppSec mode set for host %q — nothing to clear (see `jabali appsec host-mode list`)", host)
				}
				return fmt.Errorf("clear host mode: %w", err)
			}
			cliAuditOK(ctx, "appsec.host_mode_clear", "crs_host_mode", host, nil)
			if jsonOutput {
				return printJSON(map[string]any{"host": host, "cleared": true})
			}
			fmt.Fprintf(cmd.OutOrStdout(),
				"cleared %s (full blocking restored)\n"+
					"  apply with: jabali appsec render-config --reconcile --reload\n", host)
			return nil
		},
	}
	cmd.Flags().StringVar(&host, "host", "", "hostname to clear (required)")
	_ = cmd.MarkFlagRequired("host")
	return cmd
}
