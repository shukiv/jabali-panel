package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

// jabali domain xmlrpc <domain> [on|off] — the admin's per-domain choice to
// block xmlrpc.php (never a default). Without on/off it shows the state.
func newDomainXmlrpcCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "xmlrpc <domain-name|domain-id> [on|off]",
		Short: "Show, block (on) or allow (off) xmlrpc.php for a domain",
		Long: "Blocks or allows xmlrpc.php on a domain with an nginx deny. A WordPress\n" +
			"site installed through the panel starts blocked; any other domain\n" +
			"starts allowed. Nothing turns it on by itself.",
		Args:    cobra.RangeArgs(1, 2),
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			action := "status"
			if len(args) == 2 {
				switch args[1] {
				case "on":
					action = "block"
				case "off":
					action = "allow"
				default:
					return fmt.Errorf("expected on or off, got %q", args[1])
				}
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()
			d, err := resolveDomainCLI(ctx, args[0])
			if err != nil {
				return err
			}
			raw, err := sharedAgent.Call(ctx, "domain.xmlrpc_block", map[string]string{"domain": d.Name, "action": action})
			if err != nil {
				if action != "status" {
					cliAuditErr(ctx, "domain.xmlrpc_block", "domain", d.ID, &d.UserID)
				}
				return fmt.Errorf("domain.xmlrpc_block: %w", err)
			}
			var resp struct {
				Blocked bool `json:"blocked"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil {
				return fmt.Errorf("decode agent reply: %w", err)
			}
			if action != "status" {
				cliAuditOK(ctx, "domain.xmlrpc_block", "domain", d.ID, &d.UserID)
			}
			state := "allowed"
			if resp.Blocked {
				state = "blocked"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: xmlrpc.php %s\n", d.Name, state)
			return nil
		},
	}
}
