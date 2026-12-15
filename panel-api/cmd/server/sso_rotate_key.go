package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey/sealed"
	"github.com/spf13/cobra"
	"gorm.io/gorm"
)

var rotateServiceActive = func() bool {
	return exec.Command("systemctl", "is-active", "--quiet", "jabali-panel.service").Run() == nil
}

func newSSOCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "sso", Short: "SSO (Single Sign-On) management commands", Long: "Manage SSO key rotation and token cleanup."}
	cmd.AddCommand(newSSORotateKeyCmd(), newSSOPruneTokensCmd())
	return cmd
}

func newSSORotateKeyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "rotate-key", Short: "Rotate the SSO encryption key",
		Example: `systemctl stop jabali-panel
head -c 32 /dev/urandom > /root/new-sso-key
jabali sso rotate-key --new-key /root/new-sso-key
systemctl start jabali-panel
# Keep the .pre-rotate-* key while pre-rotation DB backups are retained.`,
		Long: `Rotate every database value sealed with the SSO key.

Stop the panel, rotate the database and key, then start the panel:
  systemctl stop jabali-panel
  head -c 32 /dev/urandom > /root/new-sso-key
  jabali sso rotate-key --new-key /root/new-sso-key
  systemctl start jabali-panel

The key is 32 raw bytes. Alternatively, use --generate to create one in
memory. --dry-run checks that every sealed value opens with the current key.
The configured key path defaults to /etc/jabali-panel/sso.key.
DB backups made before rotation contain values sealed with the old key; keep
the .pre-rotate-* key file as long as those backups are kept.
`,
		Args: cobra.NoArgs,
		RunE: runSSORotateKey,
	}
	cmd.Flags().String("current-key", "", "path to current key (defaults to the configured SSO key path)")
	cmd.Flags().String("new-key", "", "path to a new 32-byte raw key")
	cmd.Flags().Bool("generate", false, "generate a new 32-byte key")
	cmd.Flags().Bool("dry-run", false, "check all sealed values without writing")
	cmd.Flags().Bool("allow-running", false, "allow service-active check to be bypassed (tests only)")
	_ = cmd.Flags().MarkHidden("allow-running")
	return cmd
}

func runSSORotateKey(cmd *cobra.Command, args []string) error {
	if err := initConfig(); err != nil {
		return err
	}
	currentKeyOverride, _ := cmd.Flags().GetString("current-key")
	currentKeyPath := currentKeyOverride
	if currentKeyPath == "" {
		currentKeyPath = sharedCfg.SSO.KeyPath
	}
	configuredKeyPath := sharedCfg.SSO.KeyPath
	newKeyPath, _ := cmd.Flags().GetString("new-key")
	generate, _ := cmd.Flags().GetBool("generate")
	dryRun, _ := cmd.Flags().GetBool("dry-run")
	allowRunning, _ := cmd.Flags().GetBool("allow-running")
	if (newKeyPath != "" && generate) || (!dryRun && newKeyPath == "" && !generate) {
		return errors.New("specify exactly one of --new-key or --generate (dry-run needs neither)")
	}
	if err := validateRotationKeyPath(configuredKeyPath, currentKeyOverride, dryRun); err != nil {
		return err
	}
	currentKey, err := ssokey.Load(currentKeyPath)
	if err != nil {
		return fmt.Errorf("load current key: %w", err)
	}
	if err := initDB(); err != nil {
		return err
	}
	if dryRun {
		counts, err := sealed.DryRun(cmd.Context(), sharedDB, &currentKey)
		if err != nil {
			return err
		}
		printSealedCounts(counts)
		return nil
	}
	if err := checkRotationServiceForMode(false, allowRunning); err != nil {
		return err
	}
	var next ssokey.Key
	if generate {
		if _, err := rand.Read(next[:]); err != nil {
			return fmt.Errorf("generate new key: %w", err)
		}
	} else {
		next, err = ssokey.Load(newKeyPath)
		if err != nil {
			return fmt.Errorf("load new key: %w", err)
		}
	}
	counts, backup, err := rotateSSOKeyAndInstall(cmd.Context(), sharedDB, configuredKeyPath, &currentKey, &next)
	if err != nil {
		return err
	}
	printSealedCounts(counts)
	fmt.Fprintf(cmd.OutOrStdout(), "Installed new key at %s; saved old key at %s. Next: systemctl start jabali-panel\n", configuredKeyPath, backup)
	return nil
}

func validateRotationKeyPath(configuredPath, currentOverride string, dryRun bool) error {
	if dryRun || currentOverride == "" {
		return nil
	}
	configuredInfo, err := os.Stat(configuredPath)
	if err != nil {
		return fmt.Errorf("stat configured SSO key %s: %w", configuredPath, err)
	}
	currentInfo, err := os.Stat(currentOverride)
	if err != nil {
		return fmt.Errorf("stat current SSO key %s: %w", currentOverride, err)
	}
	if !os.SameFile(configuredInfo, currentInfo) {
		return fmt.Errorf("the panel reads its SSO key from %s; omit --current-key or point it at that file", configuredPath)
	}
	return nil
}

func checkRotationService(allowRunning bool) error {
	if !allowRunning && rotateServiceActive() {
		return errors.New("stop jabali-panel first: systemctl stop jabali-panel")
	}
	return nil
}

func checkRotationServiceForMode(dryRun, allowRunning bool) error {
	if dryRun {
		return nil
	}
	return checkRotationService(allowRunning)
}

func rotateSSOKeyAndInstall(ctx context.Context, db *gorm.DB, keyPath string, oldKey, newKey *ssokey.Key) (map[string]int, string, error) {
	backup, info, err := stageRotationKeyFiles(keyPath, newKey)
	if err != nil {
		return nil, backup, fmt.Errorf("stage rotation keys: %w", err)
	}
	counts, err := sealed.Rotate(ctx, db, oldKey, newKey)
	if err != nil {
		_ = os.Remove(keyPath + ".new")
		return nil, backup, fmt.Errorf("rotate sealed values: %w", err)
	}
	if err := installStagedKey(keyPath, info, newKey); err != nil {
		owner := strconv.Itoa(fileUID(info))
		return nil, backup, fmt.Errorf("DATABASE ROTATION COMMITTED but key installation failed; recovery key is %s.new; recovery: install -m 0600 -o %s %s.new %s before starting jabali-panel: %w", keyPath, owner, keyPath, keyPath, err)
	}
	return counts, backup, nil
}

func printSealedCounts(counts map[string]int) {
	for _, entry := range sealed.Registry {
		fmt.Printf("%s.%s: %d\n", entry.Table, entry.Column, counts[entry.Table+"."+entry.Column])
	}
}

var writeRecoveryKeyFile = writeRecoveryKey

func stageRotationKeyFiles(path string, key *ssokey.Key) (string, os.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", nil, fmt.Errorf("stat current key: %w", err)
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	backup := path + ".pre-rotate-" + stamp
	if err := writeRecoveryKeyFile(path+".new", key[:], info); err != nil {
		return backup, info, fmt.Errorf("write recovery key %s.new: %w", path, err)
	}
	old, err := os.ReadFile(path)
	if err != nil {
		_ = os.Remove(path + ".new")
		return backup, info, fmt.Errorf("read current key: %w", err)
	}
	if err := writePrivateFile(backup, old, info); err != nil {
		_ = os.Remove(path + ".new")
		_ = os.Remove(backup)
		return backup, info, fmt.Errorf("write old-key backup %s: %w", backup, err)
	}
	if err := syncKeyDirectory(filepath.Dir(path)); err != nil {
		_ = os.Remove(path + ".new")
		return backup, info, fmt.Errorf("sync staged key directory: %w", err)
	}
	return backup, info, nil
}

func installStagedKey(path string, info os.FileInfo, key *ssokey.Key) error {
	staged := path + ".new"
	if err := os.Rename(staged, path); err != nil {
		return fmt.Errorf("rename staged key: %w", err)
	}
	if err := syncKeyDirectory(filepath.Dir(path)); err != nil {
		_ = writeRecoveryKeyFile(staged, key[:], info)
		return fmt.Errorf("sync key directory after install: %w", err)
	}
	return nil
}

func syncKeyDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func writeRecoveryKey(path string, data []byte, info os.FileInfo) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".sso-key-recovery-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if err := f.Chown(fileUID(info), fileGID(info)); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func writePrivateFile(path string, data []byte, info os.FileInfo) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if err := f.Chown(fileUID(info), fileGID(info)); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func fileUID(info os.FileInfo) int { return int(info.Sys().(*syscall.Stat_t).Uid) }
func fileGID(info os.FileInfo) int { return int(info.Sys().(*syscall.Stat_t).Gid) }

func newSSOPruneTokensCmd() *cobra.Command {
	return &cobra.Command{Use: "prune-tokens", Short: "Manually purge expired SSO tokens", Long: "Purge expired phpMyAdmin SSO tokens from the database.", RunE: runSSOPruneTokens}
}

func runSSOPruneTokens(cmd *cobra.Command, args []string) error {
	if err := initConfig(); err != nil {
		return err
	}
	if err := initDB(); err != nil {
		return err
	}
	tokenRepo := repository.NewPhpMyAdminSSOTokenRepository(sharedDB)
	count, err := tokenRepo.PurgeExpired(cmd.Context())
	if err != nil {
		return fmt.Errorf("purge expired tokens: %w", err)
	}
	fmt.Printf("Purged %d expired token(s)\n", count)
	return nil
}
