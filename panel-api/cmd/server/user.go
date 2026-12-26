package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/crypto/bcrypt"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

func newUserCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "user",
		Short: "Manage panel users",
	}
	cmd.AddCommand(
		newUserListCmd(),
		newUserCheckOSAccountsCmd(),
		newUserCreateCmd(),
		newUserRenameCmd(),
		newUserDeleteCmd(),
		newUserPasswordCmd(),
		newUserReprovisionCmd(),
		newUser2FAResetCmd(),
		newUserSuspendCmd(),
		newUserUnsuspendCmd(),
		newUserSSHForwardingCmd(),
	)
	return cmd
}

func newUserCheckOSAccountsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "check-os-accounts",
		Short:   "Check panel users against their server accounts without changing anything",
		Args:    cobra.NoArgs,
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if sharedAgent == nil {
				return fmt.Errorf("agent client unavailable")
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
			defer cancel()
			users, err := listUsersDirect(ctx)
			if err != nil {
				return err
			}
			type finding struct {
				Username string  `json:"username"`
				UID      *uint32 `json:"linux_uid,omitempty"`
				Current  *uint32 `json:"current_uid,omitempty"`
				Issue    string  `json:"issue"`
			}
			findings := make([]finding, 0)
			for _, user := range users {
				if user.IsAdmin || user.Username == nil || *user.Username == "" {
					continue
				}
				username := *user.Username
				raw, callErr := sharedAgent.Call(ctx, "user.inspect", map[string]string{"username": username})
				if callErr != nil {
					var ae *agent.AgentError
					if errors.As(callErr, &ae) && ae.Code == agent.CodeNotFound {
						findings = append(findings, finding{Username: username, UID: user.LinuxUID, Issue: "missing_os_account"})
						continue
					}
					return fmt.Errorf("inspect OS account %q: %w", username, callErr)
				}
				var info struct {
					UID    uint32 `json:"uid"`
					Home   string `json:"home"`
					Shell  string `json:"shell"`
					UIDMin uint32 `json:"uid_min"`
				}
				if err := json.Unmarshal(raw, &info); err != nil {
					return fmt.Errorf("decode OS account %q: %w", username, err)
				}
				issue := osAccountIssue(user.LinuxUID, info.UID, info.UIDMin, info.Home, info.Shell, username)
				if issue != "" {
					current := info.UID
					findings = append(findings, finding{Username: username, UID: user.LinuxUID, Current: &current, Issue: issue})
				}
			}
			if jsonOutput {
				return printJSON(map[string]any{"findings": findings, "total": len(findings)})
			}
			if len(findings) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "All panel user OS accounts match their recorded ownership.")
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "USERNAME\tRECORDED UID\tCURRENT UID\tISSUE")
			for _, item := range findings {
				recorded, current := "—", "—"
				if item.UID != nil {
					recorded = fmt.Sprint(*item.UID)
				}
				if item.Current != nil {
					current = fmt.Sprint(*item.Current)
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", item.Username, recorded, current, item.Issue)
			}
			return w.Flush()
		},
	}
}

func osAccountIssue(recorded *uint32, current, uidMin uint32, home, shell, username string) string {
	switch {
	case home != "/home/"+username || shell != "/usr/local/bin/jabali-ssh-shell":
		return "not_panel_made"
	case current < uidMin:
		return "system_uid"
	case recorded != nil && *recorded != current:
		return "uid_mismatch"
	case recorded == nil:
		return "uid_not_recorded"
	default:
		return ""
	}
}

// ---- list ----

func newUserListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List all users (direct DB)",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
			defer cancel()

			users, err := listUsersDirect(ctx)
			if err != nil {
				return err
			}
			labels := userResellerLabels(ctx, users)

			if jsonOutput {
				rows := make([]map[string]any, 0, len(users))
				for i := range users {
					b, _ := json.Marshal(&users[i])
					row := map[string]any{}
					_ = json.Unmarshal(b, &row)
					row["reseller"] = labels[users[i].ID]
					rows = append(rows, row)
				}
				return printJSON(map[string]interface{}{
					"users": rows,
					"total": len(users),
				})
			}

			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "ID\tEMAIL\tUSERNAME\tNAME\tROLE\tRESELLER\tKRATOS\tCREATED")
			for _, u := range users {
				role := "user"
				if u.IsAdmin {
					role = "admin"
				}
				username := "—"
				if u.Username != nil && *u.Username != "" {
					username = *u.Username
				}
				name := strings.TrimSpace(u.NameFirst + " " + u.NameLast)
				if name == "" {
					name = "—"
				}
				kratos := "—"
				if u.KratosIdentityID != nil && *u.KratosIdentityID != "" {
					kratos = "✓"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					u.ID, u.Email, username, name, role, labels[u.ID], kratos, u.CreatedAt.Format(time.DateOnly))
			}
			return w.Flush()
		},
	}
}

func userResellerLabels(ctx context.Context, users []models.User) map[string]string {
	labels := make(map[string]string, len(users))
	repo := userRepo()
	for i := range users {
		u := &users[i]
		switch {
		case u.IsReseller:
			labels[u.ID] = "reseller"
		case u.ParentUserID != nil:
			parent, err := repo.FindByID(ctx, *u.ParentUserID)
			if err == nil && parent.Username != nil {
				labels[u.ID] = "customer of " + *parent.Username
			}
		}
	}
	return labels
}

// ---- create ----

func newUserCreateCmd() *cobra.Command {
	var (
		username  string
		email     string
		password  string
		viaStdin  bool
		nameFirst string
		nameLast  string
		isAdmin   bool
	)

	cmd := &cobra.Command{
		Use:   "create [username]",
		Short: "Create a new user (direct DB + Kratos; bypasses HTTP auth)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// A bare positional is the username, matching `user delete <…>`.
			if len(args) == 1 && username == "" {
				username = args[0]
			}
			// 30s timeout covers the worst-case path: Kratos create (loopback,
			// sub-100ms) + agent user.create (adduser + home-dir perms, low
			// seconds). Generous so a cold Kratos doesn't spuriously fail.
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()

			// Resolve password — same precedence as `user password`:
			// explicit --password wins; --password-stdin reads one line
			// from stdin (for automation pipes); both empty falls
			// through to createUserDirect's "required" check.
			if password != "" && viaStdin {
				return fmt.Errorf("--password and --password-stdin are mutually exclusive")
			}
			if viaStdin {
				p, err := readPasswordStdin()
				if err != nil {
					return err
				}
				password = p
			}

			u, warn, err := createUserDirect(ctx, cliUserInput{
				Username:  username,
				Email:     email,
				Password:  password,
				NameFirst: nameFirst,
				NameLast:  nameLast,
				IsAdmin:   isAdmin,
			})
			if err != nil {
				return err
			}

			if jsonOutput {
				out := map[string]interface{}{"user": u}
				if warn != "" {
					out["warning"] = warn
				}
				return printJSON(out)
			}
			fmt.Printf("Created user %s (%s)\n", u.ID, u.Email)
			if u.KratosIdentityID != nil {
				fmt.Printf("Kratos identity: %s\n", *u.KratosIdentityID)
			}
			if warn != "" {
				fmt.Fprintf(os.Stderr, "warning: %s\n", warn)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&username, "username", "", "login username — the identifier users sign in with (required unless --email is given to derive one)")
	cmd.Flags().StringVar(&email, "email", "", "user email (optional; a placeholder is synthesized from the username if omitted)")
	cmd.Flags().StringVar(&password, "password", "", "user password (required, min 10 chars)")
	cmd.Flags().BoolVar(&viaStdin, "password-stdin", false, "read password from stdin (no prompt, no echo)")
	cmd.Flags().StringVar(&nameFirst, "name-first", "", "first name")
	cmd.Flags().StringVar(&nameLast, "name-last", "", "last name")
	cmd.Flags().BoolVar(&isAdmin, "admin", false, "grant admin role")

	return cmd
}

// ---- delete ----
//
// user edit + user login are intentionally absent. edit is rare + easier
// from the web UI; login was M5b-era (JWT cli_token flow, removed). For
// recovery, use `curl -X POST http://127.0.0.1:4434/admin/recovery/code` —
// runbook documents the full flow.

func newUserDeleteCmd() *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:   "delete <email|username|user-id>",
		Short: "Delete a user — removes owned data and any server account created by the panel.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			lookup := strings.TrimSpace(args[0])
			if lookup == "" {
				return fmt.Errorf("user identifier is required")
			}

			ctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()

			if err := initConfig(); err != nil {
				return err
			}
			if err := initDB(); err != nil {
				return err
			}
			target, err := resolveUser(ctx, lookup)
			if err != nil {
				return err
			}
			userID := target.ID

			if !force {
				home := "/home/" + strOr(target.Username, "<no-home>")
				msg := fmt.Sprintf("Delete user %s (%s)? This will permanently remove %s, all owned domains, databases, mailboxes, and cron jobs. The server account and home are removed only if created by the panel.",
					target.ID, target.Email, home)
				if err := confirmOrAbort(cmd, os.Stdin, msg, "--force"); err != nil {
					return err
				}
			}

			osAccountLeftInPlace, err := deleteUserDirect(ctx, userID, true)
			if err != nil {
				return err
			}

			if jsonOutput {
				out := map[string]any{"deleted": userID, "os_account_left_in_place": osAccountLeftInPlace}
				if osAccountLeftInPlace {
					out["warning"] = "server account left in place (not created by the panel)"
				}
				return printJSON(out)
			}
			fmt.Println(userDeleteSuccessMessage(target, osAccountLeftInPlace))
			return nil
		},
	}

	cmd.Flags().BoolVar(&force, "force", false, "skip confirmation prompt")

	return cmd
}

func userDeleteSuccessMessage(target *models.User, osAccountLeftInPlace bool) string {
	if osAccountLeftInPlace {
		return fmt.Sprintf("Deleted user %s (%s) — panel data removed; server account left in place (not created by the panel).", target.ID, target.Email)
	}
	if target.Username == nil || *target.Username == "" {
		return fmt.Sprintf("Deleted user %s (%s) — panel data removed.", target.ID, target.Email)
	}
	return fmt.Sprintf("Deleted user %s (%s) — /home + DB + mail + OS account removed.", target.ID, target.Email)
}

// ---- password ----
//
// `jabali user password <email|username|user-id>` resets the password on the
// user's Kratos identity. Works for both admins and regular users — the panel
// users table has no separate admin-password path since M20. Safe to run on a
// host with no live user session: this talks to the Kratos admin API directly
// (unix socket via sharedCfg) and doesn't need an HTTP self-service flow.
//
// Password resolution order:
//   --password <pwd>    explicit value (visible in shell history; convenience
//                       for one-shot operator use, mirrors `mailbox create
//                       --password`)
//   --password-stdin    piped password, no prompt — for automation
//   --link              emit a Kratos recovery URL; user picks their own
//   (none of the above) auto-generate a strong password (ULID, 26 chars) and
//                       print it once on stdout — mirrors `mailbox create`
//                       and `mailbox rotate-password` behavior
//
// The legacy TTY twice-prompt was removed — auto-generate is friendlier for
// the common operator case ("reset this user's password and tell me what it
// is") and matches the mailbox CLI affordance the user already knows.

func newUserPasswordCmd() *cobra.Command {
	var (
		password string
		viaStdin bool
		viaLink  bool
		ttl      string
	)

	cmd := &cobra.Command{
		Use:     "password <email|username|user-id>",
		Short:   "Reset a user's password (auto-generates one if --password is omitted)",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			lookup := strings.TrimSpace(args[0])
			if lookup == "" {
				return fmt.Errorf("user identifier is required")
			}

			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()

			target, err := resolveUser(ctx, lookup)
			if err != nil {
				return err
			}
			if target.KratosIdentityID == nil || *target.KratosIdentityID == "" {
				return fmt.Errorf("user %s (%s) has no kratos_identity_id — cannot reset password (run `jabali admin rebuild-kratos` to provision)", target.ID, target.Email)
			}

			kratosCfg := sharedCfg.Auth.Kratos
			if kratosCfg.AdminURL == "" {
				return fmt.Errorf("auth.kratos.admin_url not configured — cannot reset password without admin API access")
			}
			kc := kratosclient.NewClient(kratosCfg.PublicURL, kratosCfg.AdminURL)

			if viaLink {
				rc, err := kc.CreateRecoveryCode(ctx, *target.KratosIdentityID, ttl)
				if err != nil {
					return fmt.Errorf("generate recovery link: %w", err)
				}
				if jsonOutput {
					return printJSON(map[string]string{
						"user_id":       target.ID,
						"email":         target.Email,
						"recovery_link": rc.RecoveryLink,
						"recovery_code": rc.RecoveryCode,
						"expires_at":    rc.ExpiresAt,
					})
				}
				fmt.Printf("Recovery link for %s (%s):\n", target.ID, target.Email)
				fmt.Printf("  URL:        %s\n", rc.RecoveryLink)
				fmt.Printf("  Code:       %s\n", rc.RecoveryCode)
				fmt.Printf("  Expires at: %s\n", rc.ExpiresAt)
				fmt.Println("\nSend this link to the user — they'll pick their own password.")
				return nil
			}

			// Resolve the new password. Explicit --password wins; --password-stdin
			// reads one line; otherwise auto-generate. Keep the conflict check
			// strict — silently ignoring one of two contradictory flags hides
			// scripting bugs.
			if password != "" && viaStdin {
				return fmt.Errorf("--password and --password-stdin are mutually exclusive")
			}

			generated := ""
			newPwd := password
			switch {
			case viaStdin:
				p, err := readPasswordStdin()
				if err != nil {
					return err
				}
				newPwd = p
			case newPwd == "":
				newPwd = ids.NewULID()
				generated = newPwd
			}
			if len(newPwd) < 10 {
				return fmt.Errorf("password must be at least 10 characters")
			}
			if err := userops.CheckPasswordLength(newPwd); err != nil {
				return err
			}

			hash, err := bcrypt.GenerateFromPassword([]byte(newPwd), 12)
			if err != nil {
				return fmt.Errorf("bcrypt hash: %w", err)
			}
			// Heal M54-schema drift before setting the password. The v2 schema
			// requires traits.username; Kratos re-validates the FULL identity on
			// ANY update, so a password-only JSON-patch 400s ("missing username")
			// on an identity whose username trait was never backfilled. Re-assert
			// it first (idempotent `add`) so the identity is valid, then the
			// password patch passes. Skips admins (no linux username).
			if target.Username != nil && *target.Username != "" {
				if err := kc.UpdateUsernameTrait(ctx, *target.KratosIdentityID, *target.Username); err != nil {
					fmt.Fprintln(os.Stderr, "warning: could not assert Kratos username trait (password set may fail if the trait was missing):", err)
				}
			}
			if err := kc.SetPassword(ctx, *target.KratosIdentityID, string(hash)); err != nil {
				return fmt.Errorf("kratos set password: %w", err)
			}

			// Mirror to the panel DB row so the bcrypt-hash column matches
			// Kratos. Login is via Kratos but several legacy paths
			// (BootstrapAdmin idempotency check, password_hash audit columns)
			// still read the DB hash.
			// JAB-280: update the FULLY-LOADED target row, not a partial
			// &User{ID,Email,PasswordHash}. userRepo().Update carries a
			// Select-allowlist (name_first, name_last, linux_uid, package_id,
			// webmail_enabled, …) that force-writes those columns even at zero
			// value — so the old partial-model call nulled the user's Linux UID
			// and package and wiped their names/webmail on every password reset.
			// `target` came from resolveUser (a full SELECT *), so writing it back
			// keeps every unrelated field at its current value; only the hash
			// changes.
			target.PasswordHash = string(hash)
			if err := userRepo().Update(ctx, target); err != nil {
				fmt.Fprintln(os.Stderr, "warning: kratos updated but DB hash sync failed:", err)
			}

			// Sync to the OS account for non-admin users so SSH / SFTP /
			// chage all see the new password too. The agent's user.password
			// command runs `chpasswd <user>:<pass>` as root.
			if !target.IsAdmin && target.Username != nil && *target.Username != "" {
				if target.LinuxUID == nil && sharedAgent != nil {
					userops.BackfillLinuxUID(ctx, userops.Deps{Users: userRepo(), Agent: sharedAgent}, target)
				}
				if target.LinuxUID == nil {
					fmt.Fprintln(os.Stderr, "warning: OS password sync skipped; account is not recorded as created by the panel")
				} else if sharedAgent != nil {
					if _, agentErr := sharedAgent.Call(ctx, "user.password", map[string]any{
						"username":     *target.Username,
						"password":     newPwd,
						"expected_uid": *target.LinuxUID,
					}); agentErr != nil {
						fmt.Fprintln(os.Stderr, "warning: kratos updated but OS password sync failed:", agentErr)
					}
					// chpasswd drops the lock of a suspended account: lock it again.
					if lockErr := userops.RelockSuspended(ctx, userops.Deps{Agent: sharedAgent}, target); lockErr != nil {
						return fmt.Errorf("password reset, but the suspended account could not be locked again: %w", lockErr)
					}
				} else {
					fmt.Fprintln(os.Stderr, "warning: agent client unavailable, OS password not synced")
				}
			}

			if jsonOutput {
				out := map[string]string{
					"user_id": target.ID,
					"email":   target.Email,
					"kratos":  *target.KratosIdentityID,
					"status":  "password_reset",
				}
				if generated != "" {
					out["password"] = generated
				}
				return printJSON(out)
			}
			if generated != "" {
				fmt.Printf("Password reset for %s (%s)\n", target.ID, target.Email)
				fmt.Printf("New password: %s\n", generated)
				fmt.Fprintln(os.Stderr, "(shown once — record it now)")
			} else {
				fmt.Printf("Password reset for %s (%s)\n", target.ID, target.Email)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&password, "password", "", "explicit new password (omit to auto-generate)")
	cmd.Flags().BoolVar(&viaStdin, "password-stdin", false, "read new password from stdin (no prompt, no echo)")
	cmd.Flags().BoolVar(&viaLink, "link", false, "emit a one-click recovery URL instead of setting the password directly")
	cmd.Flags().StringVar(&ttl, "expires-in", "24h", "TTL for recovery link (only with --link)")
	return cmd
}

// resolveUser accepts email, username, or user UUID — tries each in the order
// most likely to be unambiguous. Email is primary (an address held by more
// than one account is refused); username is unique per M20; UUID is the ID
// column lookup. The first hit wins.
func resolveUser(ctx context.Context, lookup string) (*models.User, error) {
	users := userRepo()

	if strings.Contains(lookup, "@") {
		rows, err := users.FindAllByEmail(ctx, lookup, 10)
		if err != nil {
			return nil, fmt.Errorf("lookup by email: %w", err)
		}
		if len(rows) == 1 {
			return &rows[0], nil
		}
		if len(rows) > 1 {
			names := make([]string, 0, len(rows))
			for _, r := range rows {
				if r.Username != nil {
					names = append(names, *r.Username)
				} else {
					names = append(names, r.ID)
				}
			}
			return nil, fmt.Errorf("more than one account has the email %q (%s); use the username", lookup, strings.Join(names, ", "))
		}
	}
	if u, err := users.FindByUsername(ctx, lookup); err == nil {
		return u, nil
	} else if !errors.Is(err, repository.ErrNotFound) {
		return nil, fmt.Errorf("lookup by username: %w", err)
	}
	if u, err := users.FindByID(ctx, lookup); err == nil {
		return u, nil
	} else if !errors.Is(err, repository.ErrNotFound) {
		return nil, fmt.Errorf("lookup by id: %w", err)
	}
	return nil, fmt.Errorf("no user found matching %q", lookup)
}

// readPasswordStdin reads a single line from stdin, stripping the trailing
// newline. Used by the --password-stdin path; explicit --password and
// auto-generate paths bypass this.
func readPasswordStdin() (string, error) {
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read password from stdin: %w", err)
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// strOr returns *s when non-nil + non-empty, else fallback. Tiny helper so
// the confirmation prompt doesn't render "<nil>" for admins without a
// username.
func strOr(s *string, fallback string) string {
	if s == nil || *s == "" {
		return fallback
	}
	return *s
}

// ---- 2fa reset ----

// newUser2FAResetCmd is the operator break-glass for a user whose
// authenticator or security key is lost AND recovery codes are exhausted.
// Strips totp, lookup_secret and webauthn (security key) credentials from
// their Kratos identity (kratosclient.RemoveSecondFactor). The password
// and passkeys stay intact; on next sign-in the user is back at aal1
// and can re-enrol from the profile page.
//
// Mirrors the panel-side admin REST endpoint
// (POST /admin/users/:id/2fa/reset) but works without a logged-in
// admin session — the use case is "every admin is locked out, ssh
// to host, run this".
func newUser2FAResetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "2fa-reset <email|username|user-id>",
		Short:   "Strip TOTP, security keys and recovery codes from a user (CLI escape hatch when locked out)",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			lookup := strings.TrimSpace(args[0])
			if lookup == "" {
				return fmt.Errorf("user identifier is required")
			}

			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()

			target, err := resolveUser(ctx, lookup)
			if err != nil {
				return err
			}
			if target.KratosIdentityID == nil || *target.KratosIdentityID == "" {
				return fmt.Errorf("user %s (%s) has no kratos_identity_id — run `jabali admin rebuild-kratos` to provision one before retrying", target.ID, target.Email)
			}

			kratosCfg := sharedCfg.Auth.Kratos
			if kratosCfg.AdminURL == "" {
				return fmt.Errorf("auth.kratos.admin_url not configured — cannot reach Kratos admin API")
			}
			kc := kratosclient.NewClient(kratosCfg.PublicURL, kratosCfg.AdminURL)

			if err := kc.RemoveSecondFactor(ctx, *target.KratosIdentityID); err != nil {
				if errors.Is(err, kratosclient.ErrIdentityNotFound) {
					return fmt.Errorf("kratos identity %s not found — DB row may be orphaned", *target.KratosIdentityID)
				}
				return fmt.Errorf("kratos admin patch failed: %w", err)
			}

			fmt.Printf("Two-factor authentication reset for %s (%s).\n", target.ID, target.Email)
			fmt.Printf("Password unchanged. User can sign in normally and re-enrol from /profile.\n")
			return nil
		},
	}
}
