package commands

// docker_app.update — pull a newer image + restart the container,
// with a restic snapshot taken just before for rollback. Two
// terminal outcomes:
//
//   updated    : new image is running and healthcheck reports
//                healthy within the budget.
//   rolled_back: new image failed healthcheck OR docker compose
//                refused to come up; we restored the snapshot and
//                brought the previous compose back up.
//
// Backup integration (Phase 8) will replace the placeholder restic
// invocation here with a real per-app restic backend. For Phase 7
// we shell out to `restic snapshot` against the operator's existing
// destination via the M30 wrapper — when restic isn't configured
// the update still runs, just without a rollback safety net (we
// surface that to the operator as a notification).
//
// See ADR-0116 Decision 9 (manual + auto modes; Phase 7 ships both
// dispatch paths — the auto-update poller belongs to a follow-up).
import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/tenantcompose"
)

type dockerAppUpdateParams struct {
	Slug              string `json:"slug"`
	HealthcheckTOSecs int    `json:"healthcheck_timeout_seconds,omitempty"`
	// ComposeYML / EnvFile re-render the install from the current catalog
	// template before the pull. Empty = keep the on-disk files (back-compat
	// + the path taken when panel-api can't read the env back). Written
	// atomically BEFORE pull so a catalog fix (e.g. a healthcheck) reaches
	// existing installs on update.
	ComposeYML string `json:"compose_yml,omitempty"`
	EnvFile    string `json:"env_file,omitempty"`
	// TenantValidate / TenantCaps mirror the install path (Gitea #480): when a
	// tenant-owned app is re-rendered on update/env-edit, run the same agent-side
	// compose safety gate so a re-render cannot bring up an unhardened compose.
	TenantValidate bool     `json:"tenant_validate,omitempty"`
	TenantCaps     []string `json:"tenant_caps,omitempty"`
	TenantCgroup   string   `json:"tenant_cgroup,omitempty"`
	// TenantServices is the service set panel-api rendered (GH #1903).
	// Required with TenantValidate whenever ComposeYML re-renders the install;
	// panel-api never sends it for an image-only update of the on-disk file.
	TenantServices tenantcompose.Services `json:"tenant_services,omitempty"`
	// StopFirst (the catalog's stop_before_recreate) stops the old
	// containers between pull and up; see recreatePrep.
	StopFirst bool `json:"stop_first,omitempty"`
}

type dockerAppUpdateResponse struct {
	Slug      string `json:"slug"`
	Outcome   string `json:"outcome"`              // "updated" | "no_change" | "rolled_back"
	NewImage  string `json:"new_image,omitempty"`
	OldImage  string `json:"old_image,omitempty"`
	SnapshotID string `json:"snapshot_id,omitempty"` // restic id when one was taken
	Detail    string `json:"detail,omitempty"`
}

func dockerAppUpdateHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p dockerAppUpdateParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse: %v", err)}
	}
	if err := validateSlug(p.Slug); err != nil {
		return nil, err
	}
	if p.TenantValidate && p.ComposeYML != "" && p.TenantServices == nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "tenant compose rejected: " + errNoTenantServices.Error()}
	}
	dir := filepath.Join(dockerAppDataRoot, p.Slug)
	if _, err := os.Stat(filepath.Join(dir, "compose.yml")); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeNotFound, Message: fmt.Sprintf("%s/compose.yml not found", dir)}
	}

	// Keep the files this update replaces, so a rollback brings the previous
	// compose, and so the previous image, back up (GH #1956).
	prev := readPriorComposeFiles(dir, p.ComposeYML != "", p.EnvFile != "")

	// Re-render from the catalog: write the fresh compose.yml (+ .env) the
	// panel rendered from the CURRENT template, so catalog fixes + version
	// bumps reach this install. Atomic tmp+rename; .env stays 0600. Empty
	// params keep the existing files (back-compat).
	if p.ComposeYML != "" {
		if err := writeAtomicDockerApp(filepath.Join(dir, "compose.yml"), []byte(p.ComposeYML), 0o640); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("write compose.yml: %v", err)}
		}
	}
	if p.EnvFile != "" {
		if err := writeAtomicDockerApp(filepath.Join(dir, ".env"), []byte(p.EnvFile), 0o600); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("write .env: %v", err)}
		}
	}

	// Tenant safety gate on the RE-RENDERED compose (Gitea #480): refuse to
	// recreate a tenant app whose compose lost its sandbox (privileged
	// container, foreign capability, host bind-mount), mirroring the install
	// path's M49 validation.
	if p.TenantValidate {
		if err := runTenantComposeValidation(ctx, dir, p.TenantCaps, p.TenantCgroup, p.TenantServices); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "tenant compose rejected: " + err.Error()}
		}
	}

	timeout := time.Duration(p.HealthcheckTOSecs) * time.Second
	if timeout <= 0 {
		timeout = 120 * time.Second
	}

	// 1. Snapshot (best-effort). When restic isn't configured we
	//    proceed without a snapshot but flag it in the response so
	//    the panel can surface a "no rollback available" toast.
	snapshotID, snapshotErr := resticSnapshotIfConfigured(ctx, dir, p.Slug)

	// 2. Capture the current image SHA so we can rollback if needed.
	oldImage := currentImage(ctx, p.Slug)

	// 3. docker compose pull, and (StopFirst) stop the old containers
	if step, out, err := recreatePrep(ctx, dir, p.StopFirst); err != nil {
		if step == "pull" {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInternal,
				Message: fmt.Sprintf("docker compose pull failed: %v", err),
				Details: json.RawMessage(fmt.Sprintf(`{"stderr": %q}`, out)),
			}
		}
		_ = rollback(ctx, dir, oldImage, prev)
		return dockerAppUpdateResponse{
			Slug:       p.Slug,
			Outcome:    "rolled_back",
			OldImage:   oldImage,
			SnapshotID: snapshotID,
			Detail:     fmt.Sprintf("docker compose %s failed: %v; stderr=%s", step, err, out),
		}, nil
	}

	// 4. docker compose up -d (rolls forward to the new image)
	if out, err := runDockerCompose(ctx, dir, "up", "-d"); err != nil {
		// Compose refused. Try to rollback by re-pulling the old
		// image (if we have a SHA) and bringing it back up.
		_ = rollback(ctx, dir, oldImage, prev)
		return dockerAppUpdateResponse{
			Slug:       p.Slug,
			Outcome:    "rolled_back",
			OldImage:   oldImage,
			SnapshotID: snapshotID,
			Detail:     fmt.Sprintf("docker compose up failed: %v; stderr=%s", err, out),
		}, nil
	}

	// 5. Wait for healthy.
	status, _ := waitHealthy(ctx, dir, p.Slug, timeout)
	if status != "running" {
		_ = rollback(ctx, dir, oldImage, prev)
		return dockerAppUpdateResponse{
			Slug:       p.Slug,
			Outcome:    "rolled_back",
			OldImage:   oldImage,
			SnapshotID: snapshotID,
			Detail:     fmt.Sprintf("healthcheck did not converge to healthy within %s", timeout),
		}, nil
	}

	newImage := currentImage(ctx, p.Slug)

	// GH #794: distinguish "nothing changed" from a real upgrade. The catalog
	// pins each image to a digest (post-#458), so an update only carries a
	// newer version when the catalog itself was bumped. When it hasn't, the
	// re-rendered compose is identical, `pull` is a no-op, and the container
	// image is unchanged — the user pressed Update and rightly saw "no update
	// happened". Report that as its own outcome so the panel can say the app
	// is already on the latest catalog version instead of implying an upgrade.
	if oldImage != "" && oldImage == newImage {
		return dockerAppUpdateResponse{
			Slug:       p.Slug,
			Outcome:    "no_change",
			OldImage:   oldImage,
			NewImage:   newImage,
			SnapshotID: snapshotID,
			Detail:     "already on the latest catalog version; nothing to update",
		}, nil
	}

	detail := ""
	if snapshotErr != nil {
		detail = fmt.Sprintf("update succeeded; pre-update snapshot was NOT taken (restic: %v)", snapshotErr)
	}
	return dockerAppUpdateResponse{
		Slug:       p.Slug,
		Outcome:    "updated",
		OldImage:   oldImage,
		NewImage:   newImage,
		SnapshotID: snapshotID,
		Detail:     detail,
	}, nil
}

// recreatePrep pulls the re-rendered compose's images and, when stopFirst
// (the catalog's stop_before_recreate), then stops the old containers. An app
// whose new compose runs one-shots on its data before its database starts
// (Rocket.Chat's MongoDB 6.0 → 8.0 move) needs this: compose recreates a
// service only when it reaches it, so until then the old database holds the
// data files and the old app goes on writing. The pull comes first, so the
// app is down for the recreate only. It returns the step that failed.
func recreatePrep(ctx context.Context, dir string, stopFirst bool) (string, string, error) {
	if out, err := runDockerCompose(ctx, dir, "pull"); err != nil {
		return "pull", out, err
	}
	if stopFirst {
		if out, err := runDockerCompose(ctx, dir, "stop"); err != nil {
			return "stop", out, err
		}
	}
	return "", "", nil
}

// rollback re-pulls and re-ups the previous image. Best-effort —
// we already have one failure path open by the time this runs.
// priorComposeFiles are the compose.yml and .env an update replaced; nil
// when the update kept that file.
type priorComposeFiles struct {
	compose, env []byte
}

func readPriorComposeFiles(dir string, compose, env bool) priorComposeFiles {
	var prev priorComposeFiles
	if compose {
		prev.compose, _ = os.ReadFile(filepath.Join(dir, "compose.yml"))
	}
	if env {
		prev.env, _ = os.ReadFile(filepath.Join(dir, ".env"))
	}
	return prev
}

// rollback brings the install back up on the compose it ran before the
// update. Catalog images are digest-pinned, so the previous compose names the
// previous image, which is still on the host. Re-upping the new compose, as
// rollback did, left the new image running behind a "rolled_back" outcome:
// the panel kept the old version label on an install that had moved, and
// rendered the old track's image over it on the next edit (GH #1956).
//
// Data the new version already migrated stays migrated; undoing that needs
// the snapshot path (restic restore), which isn't wired yet.
func rollback(ctx context.Context, dir, oldImage string, prev priorComposeFiles) error {
	if prev.compose != nil {
		if err := writeAtomicDockerApp(filepath.Join(dir, "compose.yml"), prev.compose, 0o640); err != nil {
			return err
		}
	}
	if prev.env != nil {
		if err := writeAtomicDockerApp(filepath.Join(dir, ".env"), prev.env, 0o600); err != nil {
			return err
		}
	}
	if oldImage == "" && prev.compose == nil {
		// Nothing to roll back to; the operator gets a manual-fix
		// situation. The caller surfaces this in the response detail.
		return nil
	}
	// The caller's deadline may be what failed the update (an env edit
	// waits for it), and after a stop_first the old containers are down,
	// so the rollback gets a deadline of its own. --remove-orphans removes
	// the services only the new compose had, such as a one-shot still
	// working on the app's data, so they do not hold it while the old
	// version starts.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dockerAppRollbackTimeout)
	defer cancel()
	_, _ = runDockerCompose(rctx, dir, "up", "-d", "--remove-orphans")
	return nil
}

// dockerAppRollbackTimeout bounds the compose up that brings the previous
// version back.
const dockerAppRollbackTimeout = 10 * time.Minute

// resticSnapshotIfConfigured runs `restic snapshot <dir>` against
// the operator's configured repo. When restic isn't installed or
// no JABALI_RESTIC_REPO env is set, returns ("", err) with a
// non-fatal explanation.
func resticSnapshotIfConfigured(ctx context.Context, dir, slug string) (string, error) {
	if _, err := exec.LookPath("restic"); err != nil {
		return "", fmt.Errorf("restic binary not present")
	}
	if os.Getenv("JABALI_RESTIC_REPO") == "" {
		return "", fmt.Errorf("JABALI_RESTIC_REPO not set")
	}
	// Through the no-link-follow helper (dir is the app's data dir, validated
	// by the caller). A helper refusal is an error here, so the update goes on
	// without a snapshot.
	cmd := nsexecCommand(ctx, dir, "restic", "backup", dir,
		"--tag", "docker-app",
		"--tag", "slug:"+slug,
		"--tag", "reason:pre-update",
		"--json")
	var outb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &outb, &outb
	if err := nsexecRun(cmd); err != nil {
		return "", fmt.Errorf("restic backup: %w (%s)", err, outb.String())
	}
	// Restic JSON output is multi-line; we extract the snapshot_id
	// from the `summary` message.
	for _, line := range splitLines(outb.String()) {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			continue
		}
		if t, _ := m["message_type"].(string); t == "summary" {
			if id, ok := m["snapshot_id"].(string); ok {
				return id, nil
			}
		}
	}
	return "", nil
}

// currentImage returns the repo digest (sha256:...) of the primary
// container for this install. Uses the SAME helper that
// docker_app.check_update uses to compute "available_digest", so the
// two SHAs land in the same space and the "update available" chip
// clears once image_sha catches up.
//
// The old implementation walked `docker compose ps` + `docker inspect
// --format {{.Image}}` which returned the LOCAL IMAGE ID (config
// hash) -- a different SHA from the repo digest stored in
// available_digest, so the diff never resolved to "no drift" and the
// chip stayed lit forever after a successful update.
func currentImage(ctx context.Context, slug string) string {
	return dockerContainerImageDigest(ctx, "jabali-app-"+slug)
}

func init() {
	Default.Register("docker_app.update", dockerAppUpdateHandler)
}
