package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
	"github.com/spf13/cobra"
)

func newResellerCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "reseller", Short: "Manage reseller accounts and allocations"}
	cmd.AddCommand(newResellerMakeCmd(), newResellerUnmakeCmd(), newResellerQuotaCmd(), newResellerPackagesCmd(), newResellerAttachCmd(), newResellerDetachCmd(), newResellerShowCmd(), newResellerListCmd())
	return cmd
}

func resellerRootDB(cmd *cobra.Command, _ []string) error {
	if os.Geteuid() != 0 {
		return errors.New("reseller commands require root")
	}
	if err := initConfig(); err != nil {
		return err
	}
	if err := initDB(); err != nil {
		return err
	}
	return nil
}

func resellerDeps() userops.Deps {
	return userops.Deps{Users: userRepo(), Packages: repository.NewPackageRepository(sharedDB), Resellers: repository.NewResellerRepository(sharedDB)}
}

// resellerOwnerDeps adds the notice queue to resellerDeps for attach and
// detach. Without Redis the owner change still happens and its tokens are still
// revoked; only the notice to the customer is skipped, with a warning.
func resellerOwnerDeps(cmd *cobra.Command) userops.Deps {
	d := resellerDeps()
	d.Log = slog.Default()
	if err := requireRedis(cmd, nil); err != nil || sharedRedis == nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: customers will not get the owner-change notice: %v\n", err)
		return d
	}
	d.Notify = notifications.NewQueue(sharedRedis)
	return d
}

func resellerUser(ctx context.Context, raw string) (*models.User, error) {
	if !cliValidUsername(raw) {
		return nil, fmt.Errorf("username %q is invalid (use lowercase letters, digits, - or _, starting with a letter or _) ", raw)
	}
	u, err := userRepo().FindByUsername(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("find account %q: %w", raw, err)
	}
	return u, nil
}

func newResellerMakeCmd() *cobra.Command {
	return &cobra.Command{Use: "make <username>", Args: cobra.ExactArgs(1), PreRunE: resellerRootDB, RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
		defer cancel()
		u, err := resellerUser(ctx, args[0])
		if err != nil {
			return err
		}
		if err = userops.MakeReseller(ctx, resellerDeps(), u); err != nil {
			cliAuditErr(ctx, "reseller.make", "user", args[0], &u.ID)
			return err
		}
		cliAuditOK(ctx, "reseller.make", "user", args[0], &u.ID)
		fmt.Fprintf(cmd.OutOrStdout(), "%s is a reseller. Set its quota and allowed packages before attaching customers.\n", args[0])
		return nil
	}}
}

func newResellerUnmakeCmd() *cobra.Command {
	return &cobra.Command{Use: "unmake <username>", Args: cobra.ExactArgs(1), PreRunE: resellerRootDB, RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
		defer cancel()
		u, err := resellerUser(ctx, args[0])
		if err != nil {
			return err
		}
		if err = userops.UnmakeReseller(ctx, resellerDeps(), u); err != nil {
			cliAuditErr(ctx, "reseller.unmake", "user", args[0], &u.ID)
			return err
		}
		cliAuditOK(ctx, "reseller.unmake", "user", args[0], &u.ID)
		fmt.Fprintf(cmd.OutOrStdout(), "%s is no longer a reseller.\n", args[0])
		return nil
	}}
}

func newResellerQuotaCmd() *cobra.Command {
	var accounts uint32
	var disk, bandwidth uint64
	cmd := &cobra.Command{Use: "quota <reseller> --accounts N --disk-mb N --bandwidth-mb N", Args: cobra.ExactArgs(1), PreRunE: resellerRootDB, RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
		defer cancel()
		u, err := resellerUser(ctx, args[0])
		if err != nil {
			return err
		}
		err = userops.SetResellerQuota(ctx, resellerDeps(), u, models.ResellerQuota{MaxAccounts: accounts, MaxDiskMB: disk, MaxBandwidthMB: bandwidth})
		if err != nil {
			cliAuditErr(ctx, "reseller.quota", "user", args[0], &u.ID)
			return err
		}
		cliAuditOK(ctx, "reseller.quota", "user", args[0], &u.ID)
		fmt.Fprintf(cmd.OutOrStdout(), "Updated quota for %s.\n", args[0])
		return nil
	}}
	cmd.Flags().Uint32Var(&accounts, "accounts", 0, "maximum customer accounts")
	cmd.Flags().Uint64Var(&disk, "disk-mb", 0, "maximum allocated disk in MB")
	cmd.Flags().Uint64Var(&bandwidth, "bandwidth-mb", 0, "maximum allocated monthly bandwidth in MB")
	_ = cmd.MarkFlagRequired("accounts")
	_ = cmd.MarkFlagRequired("disk-mb")
	_ = cmd.MarkFlagRequired("bandwidth-mb")
	return cmd
}

func newResellerPackagesCmd() *cobra.Command {
	return &cobra.Command{Use: "packages <reseller> <package-name-or-id>...", Args: cobra.MinimumNArgs(2), PreRunE: resellerRootDB, RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
		defer cancel()
		u, err := resellerUser(ctx, args[0])
		if err != nil {
			return err
		}
		ids := make([]string, 0, len(args)-1)
		pkgs := repository.NewPackageRepository(sharedDB)
		for _, raw := range args[1:] {
			p, e := resolveResellerPackage(ctx, pkgs, raw)
			if e != nil {
				cliAuditErr(ctx, "reseller.packages", "user", args[0], &u.ID)
				return e
			}
			ids = append(ids, p.ID)
		}
		if err = userops.SetResellerPackages(ctx, resellerDeps(), u, ids); err != nil {
			cliAuditErr(ctx, "reseller.packages", "user", args[0], &u.ID)
			return err
		}
		cliAuditOK(ctx, "reseller.packages", "user", args[0], &u.ID)
		fmt.Fprintf(cmd.OutOrStdout(), "Replaced allowed packages for %s (%d package(s)).\n", args[0], len(ids))
		return nil
	}}
}

func resolveResellerPackage(ctx context.Context, pkgs repository.PackageRepository, raw string) (*models.HostingPackage, error) {
	p, err := pkgs.FindByID(ctx, raw)
	if err == nil {
		// An allowed package is always an admin package (no chains).
		if p.OwnerResellerID != nil {
			return nil, errResellerOwnedPackage(p)
		}
		return p, nil
	}
	p, err = pkgs.FindByName(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("unknown package %q", raw)
	}
	return p, nil
}

func newResellerAttachCmd() *cobra.Command {
	return &cobra.Command{Use: "attach <reseller> <username>...", Args: cobra.MinimumNArgs(2), PreRunE: resellerRootDB, RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
		defer cancel()
		reseller, err := resellerUser(ctx, args[0])
		if err != nil {
			return err
		}
		deps := resellerOwnerDeps(cmd)
		failed := 0
		for _, raw := range args[1:] {
			customer, e := resellerUser(ctx, raw)
			if e == nil {
				e = userops.AttachCustomer(ctx, deps, reseller, customer)
			}
			if e != nil {
				failed++
				var subject *string
				if customer != nil {
					subject = &customer.ID
				}
				cliAuditErr(ctx, "reseller.attach", "user", raw, subject)
				fmt.Fprintf(cmd.ErrOrStderr(), "failed %s: %v\n", raw, e)
				continue
			}
			cliAuditOK(ctx, "reseller.attach", "user", raw, &customer.ID)
			fmt.Fprintf(cmd.OutOrStdout(), "attached %s to %s\n", raw, args[0])
		}
		if failed != 0 {
			return fmt.Errorf("%d account(s) failed; see messages above", failed)
		}
		return nil
	}}
}

func newResellerDetachCmd() *cobra.Command {
	return &cobra.Command{Use: "detach <username>...", Args: cobra.MinimumNArgs(1), PreRunE: resellerRootDB, RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
		defer cancel()
		deps := resellerOwnerDeps(cmd)
		failed := 0
		for _, raw := range args {
			u, err := resellerUser(ctx, raw)
			if err == nil {
				err = userops.DetachCustomer(ctx, deps, u)
			}
			if err != nil {
				failed++
				var subject *string
				if u != nil {
					subject = &u.ID
				}
				cliAuditErr(ctx, "reseller.detach", "user", raw, subject)
				fmt.Fprintf(cmd.ErrOrStderr(), "failed %s: %v\n", raw, err)
				continue
			}
			cliAuditOK(ctx, "reseller.detach", "user", raw, &u.ID)
			fmt.Fprintf(cmd.OutOrStdout(), "detached %s from its reseller\n", raw)
		}
		if failed != 0 {
			return fmt.Errorf("%d account(s) failed; see messages above", failed)
		}
		return nil
	}}
}

type resellerReport struct {
	Username             string               `json:"username"`
	Quota                models.ResellerQuota `json:"quota"`
	AllowedPackages      []string             `json:"allowed_packages"`
	Customers            []string             `json:"customers"`
	AllocatedAccounts    int64                `json:"allocated_accounts"`
	AllocatedDiskMB      uint64               `json:"allocated_disk_mb"`
	AllocatedBandwidthMB uint64               `json:"allocated_bandwidth_mb"`
	// OwnPackages are the packages the reseller made from its allowed ones.
	OwnPackages []resellerOwnPackageReport `json:"own_packages"`
}

type resellerOwnPackageReport struct {
	Name        string `json:"name"`
	Base        string `json:"base_package"`
	DiskMB      uint32 `json:"disk_quota_mb"`
	BandwidthMB uint32 `json:"bandwidth_quota_mb"`
	Customers   int64  `json:"customers"`
}

func resellerOwnPackageReports(own []repository.OwnedPackage) []resellerOwnPackageReport {
	out := make([]resellerOwnPackageReport, 0, len(own))
	for i := range own {
		out = append(out, resellerOwnPackageReport{Name: own[i].Package.Name, Base: own[i].BaseName,
			DiskMB: own[i].Package.DiskQuotaMB, BandwidthMB: own[i].Package.BandwidthQuotaMB, Customers: own[i].Customers})
	}
	return out
}

// writeResellerOwnPackages prints the reseller's own packages as a table, or
// one line when it has none.
func writeResellerOwnPackages(out io.Writer, pkgs []resellerOwnPackageReport) error {
	if len(pkgs) == 0 {
		_, err := fmt.Fprintln(out, "Own packages: none")
		return err
	}
	fmt.Fprintln(out, "Own packages:")
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "  NAME\tBASE\tDISK MB\tBANDWIDTH MB\tCUSTOMERS")
	for _, p := range pkgs {
		fmt.Fprintf(w, "  %s\t%s\t%d\t%d\t%d\n", p.Name, p.Base, p.DiskMB, p.BandwidthMB, p.Customers)
	}
	return w.Flush()
}

func makeResellerReport(ctx context.Context, u *models.User) (resellerReport, error) {
	r := repository.NewResellerRepository(sharedDB)
	pkgs := repository.NewPackageRepository(sharedDB)
	q, err := r.GetQuota(ctx, u.ID)
	if err != nil {
		return resellerReport{}, err
	}
	ids, err := r.AllowedPackages(ctx, u.ID)
	if err != nil {
		return resellerReport{}, err
	}
	customers, err := r.CustomerIDs(ctx, u.ID)
	if err != nil {
		return resellerReport{}, err
	}
	own, err := repository.NewResellerPackageStore(sharedDB).ListOwned(ctx, u.ID)
	if err != nil {
		return resellerReport{}, err
	}
	report := resellerReport{Username: argsUsername(u), Quota: q, AllowedPackages: []string{}, Customers: []string{}, OwnPackages: resellerOwnPackageReports(own)}
	for _, id := range ids {
		p, e := pkgs.FindByID(ctx, id)
		if e != nil {
			return report, e
		}
		report.AllowedPackages = append(report.AllowedPackages, p.Name)
	}
	users := userRepo()
	for _, id := range customers {
		c, e := users.FindByID(ctx, id)
		if e != nil {
			return report, e
		}
		report.Customers = append(report.Customers, argsUsername(c))
		report.AllocatedAccounts++
		if c.PackageID != nil {
			p, e := pkgs.FindByID(ctx, *c.PackageID)
			if e != nil {
				return report, e
			}
			report.AllocatedDiskMB += uint64(p.DiskQuotaMB)
			report.AllocatedBandwidthMB += uint64(p.BandwidthQuotaMB)
		}
	}
	return report, nil
}

func argsUsername(u *models.User) string {
	if u.Username == nil {
		return ""
	}
	return *u.Username
}

func newResellerShowCmd() *cobra.Command {
	return &cobra.Command{Use: "show <reseller>", Args: cobra.ExactArgs(1), PreRunE: resellerRootDB, RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
		defer cancel()
		u, err := resellerUser(ctx, args[0])
		if err != nil {
			return err
		}
		r, err := makeResellerReport(ctx, u)
		if err != nil {
			return err
		}
		if jsonOutput {
			b, _ := json.MarshalIndent(r, "", "  ")
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(b))
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s: %d/%d accounts, %d/%d MB disk, %d/%d MB bandwidth\nAllowed packages: %s\nCustomers: %s\n", r.Username, r.AllocatedAccounts, r.Quota.MaxAccounts, r.AllocatedDiskMB, r.Quota.MaxDiskMB, r.AllocatedBandwidthMB, r.Quota.MaxBandwidthMB, strings.Join(r.AllowedPackages, ", "), strings.Join(r.Customers, ", "))
		return writeResellerOwnPackages(cmd.OutOrStdout(), r.OwnPackages)
	}}
}

func newResellerListCmd() *cobra.Command {
	return &cobra.Command{Use: "list", Args: cobra.NoArgs, PreRunE: resellerRootDB, RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
		defer cancel()
		users, _, err := userRepo().List(ctx, repository.ListOptions{Limit: 10000})
		if err != nil {
			return err
		}
		reports := make([]resellerReport, 0)
		for i := range users {
			if users[i].IsReseller {
				r, e := makeResellerReport(ctx, &users[i])
				if e != nil {
					return e
				}
				reports = append(reports, r)
			}
		}
		if jsonOutput {
			b, _ := json.MarshalIndent(map[string]any{"resellers": reports, "total": len(reports)}, "", "  ")
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(b))
			return err
		}
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "RESELLER\tCUSTOMERS\tALLOCATED ACCOUNTS\tDISK MB\tBANDWIDTH MB")
		for _, r := range reports {
			fmt.Fprintf(w, "%s\t%d\t%d/%d\t%d/%d\t%d/%d\n", r.Username, len(r.Customers), r.AllocatedAccounts, r.Quota.MaxAccounts, r.AllocatedDiskMB, r.Quota.MaxDiskMB, r.AllocatedBandwidthMB, r.Quota.MaxBandwidthMB)
		}
		return w.Flush()
	}}
}
