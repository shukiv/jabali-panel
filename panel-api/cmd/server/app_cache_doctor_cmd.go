// app_cache_doctor_cmd.go — GH #605. Health-drift detection (+ optional
// auto-repair) for cache-enabled WordPress installs. `cache_enabled=true` in
// the DB is treated as truth, but the cache silently breaks when the plugin is
// deactivated, the object-cache drop-in or JABALI_CACHE_* constants are gone,
// the Redis ACL user/keyspace drifts, or the socket is unreachable. This sweeps
// every cache-enabled install, asks the agent to run `wp jabali-cache verify`
// (which exercises the whole stack as the tenant), and reports the drifted
// ones. With --repair it clears stale option cache entries and re-runs the panel's idempotent SetApplicationCache for health drift —
// the exact enable path — to re-stamp constants, re-provision the ACL, and
// re-verify. Operator-run (manual or a systemd timer); no reconciler hot-loop.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type cacheACLMigrationSummary struct {
	Accounts    int
	LegacyUsers int
	Reaped      int
	Skipped     int
	Failed      int
}

var cacheDoctorSetApplicationCache = api.SetApplicationCache
var cacheDoctorReapLegacySharedCacheACL = api.ReapLegacySharedCacheACL
var cacheDoctorCacheHealth = func(ctx context.Context, installPath, osUser string) (json.RawMessage, error) {
	raw, err := sharedAgent.Call(ctx, "wordpress.cache_health", map[string]any{
		"install_path": installPath,
		"os_user":      osUser,
	})
	return json.RawMessage(raw), err
}
var cacheDoctorStaleOptions = func(ctx context.Context, installPath, osUser string, repair bool) (json.RawMessage, error) {
	raw, err := sharedAgent.Call(ctx, "wordpress.cache_stale_options", map[string]any{
		"install_path": installPath,
		"os_user":      osUser,
		"repair":       repair,
	})
	return json.RawMessage(raw), err
}

func runCacheDoctorDriftScan(legacyOnly bool, scan func()) {
	if !legacyOnly {
		scan()
	}
}

func cacheDoctorUsernames(ctx context.Context, installs []models.ApplicationInstall, userRepo repository.UserRepository) map[string]string {
	usernames := make(map[string]string)
	for i := range installs {
		in := installs[i]
		if in.AppType != "wordpress" || !in.CacheEnabled || in.Status != "ready" {
			continue
		}
		u, err := userRepo.FindByID(ctx, in.UserID)
		if err != nil || u == nil || u.Username == nil || *u.Username == "" {
			continue
		}
		usernames[in.UserID] = *u.Username
	}
	return usernames
}

func migrateLegacyCacheACL(ctx context.Context, cfg api.ApplicationHandlerConfig, out io.Writer) error {
	installs, _, err := repository.NewApplicationInstallRepository(sharedDB).List(ctx, repository.ListOptions{Limit: 100000})
	if err != nil {
		return fmt.Errorf("list installs for legacy Redis user migration: %w", err)
	}
	usernames := cacheDoctorUsernames(ctx, installs, repository.NewUserRepository(sharedDB))
	if _, err := runCacheACLMigration(ctx, installs, usernames, cfg, true, out, cacheDoctorLegacySharedACLExists, cacheDoctorSetApplicationCache, cacheDoctorReapLegacySharedCacheACL); err != nil {
		return fmt.Errorf("migrate legacy Redis users: %w", err)
	}
	return nil
}

func cacheDoctorLegacySharedACLExists(ctx context.Context, rdb *redis.Client, osUser string) (bool, error) {
	if rdb == nil {
		return false, fmt.Errorf("Redis client is nil")
	}
	user, err := rdb.Do(ctx, "ACL", "GETUSER", "wp_"+osUser).Result()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check legacy Redis ACL user: %w", err)
	}
	if user == nil {
		return false, nil
	}
	return true, nil
}

func runCacheACLMigration(
	ctx context.Context,
	installs []models.ApplicationInstall,
	usernames map[string]string,
	cfg api.ApplicationHandlerConfig,
	legacyOnly bool,
	out io.Writer,
	lookup func(context.Context, *redis.Client, string) (bool, error),
	setCache func(context.Context, api.ApplicationHandlerConfig, string, bool, bool, string) error,
	reap func(context.Context, *redis.Client, string) error,
) (cacheACLMigrationSummary, error) {
	accounts := make(map[string][]models.ApplicationInstall)
	for _, in := range installs {
		if in.AppType != "wordpress" || !in.CacheEnabled || in.Status != "ready" {
			continue
		}
		osUser := usernames[in.UserID]
		if osUser == "" {
			continue
		}
		accounts[osUser] = append(accounts[osUser], in)
	}

	var summary cacheACLMigrationSummary
	summary.Accounts = len(accounts)
	perUserOK := make(map[string]int, len(accounts))
	eligible := make(map[string]bool, len(accounts))
	for osUser, sites := range accounts {
		if legacyOnly {
			exists, err := lookup(ctx, cfg.Redis, osUser)
			if err != nil {
				summary.Failed++
				fmt.Fprintf(out, "MIGRATE-ACL FAILED legacy-user lookup %s: %v\n", osUser, err)
				continue
			}
			if !exists {
				continue
			}
			summary.LegacyUsers++
		}
		eligible[osUser] = true
		for _, in := range sites {
			if err := setCache(ctx, cfg, in.ID, true, true, ""); err != nil {
				summary.Failed++
				fmt.Fprintf(out, "MIGRATE-ACL FAILED %s (%s): %v\n", in.ID, osUser, err)
			} else {
				perUserOK[osUser]++
			}
		}
	}

	for osUser, sites := range accounts {
		if !eligible[osUser] {
			continue
		}
		if perUserOK[osUser] == len(sites) {
			if err := reap(ctx, cfg.Redis, osUser); err != nil {
				fmt.Fprintf(out, "reap wp_%s: %v\n", osUser, err)
			} else {
				summary.Reaped++
				cliAuditOK(ctx, "cache_acl_reap_shared", "cache_acl", "wp_"+osUser, nil)
			}
		} else {
			summary.Skipped++
			fmt.Fprintf(out, "SKIP reap wp_%s: %d/%d installs migrated (leaving shared user for un-migrated sibling)\n", osUser, perUserOK[osUser], len(sites))
		}
	}
	if legacyOnly {
		fmt.Fprintf(out, "migrate-acl: %d users, %d accounts with legacy user, %d reaped, %d skipped, %d migration failures\n", summary.Accounts, summary.LegacyUsers, summary.Reaped, summary.Skipped, summary.Failed)
	} else {
		fmt.Fprintf(out, "migrate-acl: %d users, %d reaped, %d skipped, %d install re-provision failures\n", summary.Accounts, summary.Reaped, summary.Skipped, summary.Failed)
	}
	if summary.Failed > 0 {
		if legacyOnly {
			return summary, fmt.Errorf("%d account(s) or install(s) failed ACL migration", summary.Failed)
		}
		return summary, fmt.Errorf("%d install(s) failed ACL migration", summary.Failed)
	}
	return summary, nil
}

func newAppCacheDoctorCmd() *cobra.Command {
	var repair, jsonOut, migrateACL, legacyOnly bool
	cmd := &cobra.Command{
		Use:   "cache-doctor",
		Short: "Detect (and optionally --repair) drift on cache-enabled WordPress installs",
		Args:  cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if legacyOnly && !migrateACL {
				return fmt.Errorf("--legacy-only needs --migrate-acl")
			}
			return requireDBAndAgent(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if legacyOnly && !migrateACL {
				return fmt.Errorf("--legacy-only needs --migrate-acl")
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Minute)
			defer cancel()

			instRepo := repository.NewApplicationInstallRepository(sharedDB)
			domRepo := domainRepoFromDB()
			userRepo := repository.NewUserRepository(sharedDB)

			installs, _, err := instRepo.List(ctx, repository.ListOptions{Limit: 100000})
			if err != nil {
				return fmt.Errorf("list installs: %w", err)
			}

			type report struct {
				InstallID           string   `json:"install_id"`
				Path                string   `json:"path"`
				Healthy             bool     `json:"healthy"`
				Detail              string   `json:"detail,omitempty"`
				StaleOptions        int      `json:"stale_options"`
				StaleOptionNames    []string `json:"stale_option_names"`
				StaleRepaired       bool     `json:"stale_repaired"`
				StaleOptionsChecked bool     `json:"stale_options_checked"`
				Repaired            bool     `json:"repaired,omitempty"`
				RepairErr           string   `json:"repair_error,omitempty"`
			}
			var reports []report
			checked, drifted, repaired, failed := 0, 0, 0, 0

			// cfg is only needed for --repair; build it lazily so a plain check
			// never requires Redis/secret wiring.
			var repairCfg api.ApplicationHandlerConfig
			if repair || migrateACL {
				repairCfg, err = buildAppDeps()
				if err != nil {
					return fmt.Errorf("wire app deps for --repair: %w", err)
				}
			}

			runCacheDoctorDriftScan(legacyOnly, func() {
				for i := range installs {
					in := installs[i]
					if in.AppType != "wordpress" || !in.CacheEnabled || in.Status != "ready" {
						continue
					}
					dom, dErr := domRepo.FindByID(ctx, in.DomainID)
					if dErr != nil || dom == nil || dom.DocRoot == "" {
						continue
					}
					u, uErr := userRepo.FindByID(ctx, in.UserID)
					if uErr != nil || u == nil || u.Username == nil || *u.Username == "" {
						continue
					}
					installPath := dom.DocRoot
					if in.Subdirectory != "" {
						installPath = path.Join(dom.DocRoot, in.Subdirectory)
					}
					checked++

					callCtx, callCancel := context.WithTimeout(ctx, 90*time.Second)
					raw, hErr := cacheDoctorCacheHealth(callCtx, installPath, *u.Username)
					callCancel()

					r := report{InstallID: in.ID, Path: installPath, Healthy: true, StaleOptionNames: []string{}}
					if hErr != nil {
						// Agent transport failure — can't determine health; flag it.
						r.Healthy = false
						r.Detail = "health check failed: " + hErr.Error()
					} else {
						var hv struct {
							Healthy bool   `json:"healthy"`
							Detail  string `json:"detail"`
						}
						_ = json.Unmarshal(raw, &hv)
						r.Healthy = hv.Healthy
						r.Detail = hv.Detail
					}
					healthDrift := !r.Healthy

					staleCtx, staleCancel := context.WithTimeout(ctx, 90*time.Second)
					staleRaw, staleErr := cacheDoctorStaleOptions(staleCtx, installPath, *u.Username, repair)
					staleCancel()
					if staleErr != nil {
						r.Detail = appendDoctorDetail(r.Detail, "stale-options check failed: "+staleErr.Error())
					} else {
						var stale struct {
							Checked  bool     `json:"checked"`
							Stale    int      `json:"stale"`
							Names    []string `json:"names"`
							Repaired bool     `json:"repaired"`
							Detail   string   `json:"detail"`
						}
						if err := json.Unmarshal(staleRaw, &stale); err != nil {
							r.Detail = appendDoctorDetail(r.Detail, "stale-options response was invalid")
						} else {
							r.StaleOptionsChecked = stale.Checked
							r.StaleOptions = stale.Stale
							r.StaleOptionNames = stale.Names
							if r.StaleOptionNames == nil {
								r.StaleOptionNames = []string{}
							}
							r.StaleRepaired = stale.Repaired
							if !stale.Checked && stale.Detail != "" {
								r.Detail = appendDoctorDetail(r.Detail, "stale-options check failed: "+stale.Detail)
							}
							if stale.Stale > 0 {
								msg := "wp stale options found"
								if stale.Repaired {
									msg = "wp stale options repaired"
								}
								attrs := []any{"install_id", in.ID}
								if dom.Name != "" {
									attrs = append(attrs, "host", dom.Name)
								}
								attrs = append(attrs, "stale", stale.Stale, "names", r.StaleOptionNames, "repaired", stale.Repaired)
								slog.InfoContext(ctx, msg, attrs...)
							}
						}
					}

					if r.StaleOptions > 0 {
						r.Healthy = false
					}
					if !r.Healthy {
						drifted++
						if repair {
							if !healthDrift {
								r.Repaired = r.StaleRepaired
								if r.Repaired {
									repaired++
								}
							} else if rErr := cacheDoctorSetApplicationCache(ctx, repairCfg, in.ID, true, true, ""); rErr != nil {
								r.RepairErr = rErr.Error()
								failed++
							} else {
								r.Repaired = true
								repaired++
							}
						}
					}
					reports = append(reports, r)
				}

				if jsonOut {
					_ = printJSON(map[string]any{
						"checked": checked, "drifted": drifted,
						"repaired": repaired, "repair_failed": failed,
						"installs": reports,
					})
				} else {
					for _, r := range reports {
						if r.Healthy && r.StaleOptions == 0 {
							continue
						}
						line := fmt.Sprintf("DRIFT %s (%s): %s", r.InstallID, r.Path, r.Detail)
						if r.StaleOptions > 0 {
							line += fmt.Sprintf(" stale cached options: %d (%s)", r.StaleOptions, strings.Join(r.StaleOptionNames, ", "))
						}
						if repair {
							if r.Repaired {
								line += "  -> REPAIRED"
							} else {
								line += "  -> REPAIR FAILED: " + r.RepairErr
							}
						}
						fmt.Println(line)
					}
					fmt.Printf("done: %d checked, %d drifted, %d repaired, %d repair-failed\n",
						checked, drifted, repaired, failed)
				}
			})

			if migrateACL {
				// JAB-62: force re-provision EVERY cache-enabled install to a per-install
				// ACL user (drift-repair only touches unhealthy installs; a healthy
				// install on the legacy shared user must still migrate). Then reap the
				// orphaned shared user, but ONLY after ALL of that user's installs
				// re-provisioned this run — else a not-yet-migrated sibling loses cache.
				usernames := cacheDoctorUsernames(ctx, installs, userRepo)
				if _, err := runCacheACLMigration(ctx, installs, usernames, repairCfg, legacyOnly, cmd.OutOrStdout(), cacheDoctorLegacySharedACLExists, cacheDoctorSetApplicationCache, cacheDoctorReapLegacySharedCacheACL); err != nil {
					return err
				}
			}

			cliAuditOK(ctx, "app.cache_doctor", "app_install", "*", nil)
			if failed > 0 {
				return fmt.Errorf("%d install(s) failed to repair", failed)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&repair, "repair", false, "clear stale cached options and re-provision drifted installs (re-stamp constants, re-provision ACL, re-verify)")
	cmd.Flags().BoolVar(&migrateACL, "migrate-acl", false, "re-provision every cache-enabled install to a per-install Redis ACL user, then reap orphaned legacy shared users (safe/idempotent)")
	cmd.Flags().BoolVar(&legacyOnly, "legacy-only", false, "with --migrate-acl, only migrate accounts that still have a legacy shared Redis user")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "emit a JSON report")
	return cmd
}

func appendDoctorDetail(current, next string) string {
	if current == "" {
		return next
	}
	return current + "; " + next
}
