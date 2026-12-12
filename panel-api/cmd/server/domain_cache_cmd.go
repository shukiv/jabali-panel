package main

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"
)

var domainCacheAgentCall = func(ctx context.Context, command string, params any) error {
	if sharedAgent == nil {
		return fmt.Errorf("agent is unavailable")
	}
	_, err := sharedAgent.Call(ctx, command, params)
	return err
}

func newDomainCacheCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "cache", Short: "Page cache"}
	cmd.AddCommand(newDomainCachePurgeCmd())
	return cmd
}

func newDomainCachePurgeCmd() *cobra.Command {
	paths := []string{}
	cmd := &cobra.Command{
		Use:     "purge <domain-name|domain-id>",
		Short:   "Purge a domain's page cache",
		Example: "jabali domain cache purge example.test\njabali domain cache purge example.test --path /about",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			for _, path := range paths {
				if err := validateDomainCachePath(path); err != nil {
					return err
				}
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			dom, err := resolveDomainCLI(ctx, args[0])
			if err != nil {
				return err
			}
			if err := domainCacheAgentCall(ctx, "nginx.cache.purge", map[string]any{"domain": dom.Name, "paths": paths}); err != nil {
				return fmt.Errorf("purge page cache for %s: %w", dom.Name, err)
			}
			if jsonOutput {
				return printJSON(map[string]any{"domain": dom.Name, "paths": paths, "purged": true})
			}
			target := "whole domain"
			if len(paths) > 0 {
				target = strings.Join(paths, ", ")
			}
			fmt.Printf("purged page cache for %s (%s)\n", dom.Name, target)
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&paths, "path", []string{}, "URL path to purge (repeat for multiple paths)")
	return cmd
}

func validateDomainCachePath(path string) error {
	if len(path) > 1024 {
		return fmt.Errorf("cache path must be at most 1024 bytes")
	}
	if !strings.HasPrefix(path, "/") || strings.Contains(path, "..") {
		return fmt.Errorf("cache path %q must start with / and contain no ..", path)
	}
	for _, r := range path {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("cache path %q must not contain whitespace or control characters", path)
		}
	}
	return nil
}
