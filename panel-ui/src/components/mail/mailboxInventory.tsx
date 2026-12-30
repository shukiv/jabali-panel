// Mailbox Inventory module (JAB-333) — the one owner for the presentation and
// webmail-launch behavior the three mailbox inventories used to each copy:
//
//   - admin/mail/AdminMailPage.tsx          (server-wide)
//   - user/mail/tabs/MailboxesTab.tsx       (tenant, cross-domain)
//   - admin/domains/DomainMailboxesSection.tsx (per-domain)
//
// Adapters still own their data source and their role-specific columns (admin
// owner filter, tenant groups + autoresponders, domain enable-email + create
// wizard). This module owns what MUST stay identical: the quota / status
// presentation, the safe webmail launcher (JAB-354), and the password rotate →
// reveal-once → toast/error core (useMailboxPasswordReset). All three surfaces
// now trigger a rotate the same way — a one-click action that auto-generates
// and reveals the new password exactly once — so a one-shot generated password
// is surfaced through a single tested path no matter which surface produced it.

import { useCallback, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Button, Input, Modal, Progress, Radio, Space, Tag, Tooltip, Typography } from "antd";

import { useMintMailboxSSO, useRotateMailboxPassword } from "../../hooks/useMailboxes";
import { feedback } from "../../lib/feedback";
import { openSsoTab, sendSsoTab } from "../../lib/ssoTab";
import { DatabaseUserPasswordModal } from "../DatabaseUserPasswordModal";

// ---- byte formatting ----------------------------------------------------

// The three inventories each rolled their own formatBytes; AdminMailPage always
// printed a decimal ("500.0 MiB") while the others dropped it for values >= 10
// ("500 MiB"). This is the single owner — KiB/MiB (binary, matching the byte
// columns the API returns). (utils/bytes.ts `humanBytes` uses SI labels KB/MB
// on binary math; unifying the ~10 formatBytes copies across the app is a
// separate cleanup and intentionally out of scope here.)
export function formatMailboxBytes(n: number | null | undefined): string {
  if (!n || n <= 0) return "0 B";
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  const i = Math.floor(Math.log(n) / Math.log(1024));
  const v = n / Math.pow(1024, i);
  return `${v.toFixed(v >= 10 || i === 0 ? 0 : 1)} ${units[i]}`;
}

// ---- column renderers ---------------------------------------------------

// Structural row shapes — AdminMailbox / MailboxRow / Mailbox all satisfy these
// without a forced canonical row type (TS structural typing keeps the adapters'
// own row types intact).
export interface MailboxQuotaRow {
  quota_bytes: number;
  last_usage_bytes?: number | null;
}

// renderMailboxQuota — the quota progress bar + "used / quota" tooltip, shared
// verbatim so the >=90%-is-exception threshold and the byte formatting can't
// drift between screens.
export function renderMailboxQuota(row: MailboxQuotaRow) {
  const quota = row.quota_bytes ?? 0;
  const used = row.last_usage_bytes ?? 0;
  const pct = quota > 0 ? Math.min(100, Math.round((used / quota) * 100)) : 0;
  return (
    <Tooltip title={`${formatMailboxBytes(used)} of ${formatMailboxBytes(quota)}`}>
      <Progress
        percent={pct}
        size="small"
        status={pct >= 90 ? "exception" : "normal"}
        format={() => `${formatMailboxBytes(used)} / ${formatMailboxBytes(quota)}`}
      />
    </Tooltip>
  );
}

// renderMailboxStatus — the active/disabled tag.
export function renderMailboxStatus(isDisabled: boolean | undefined | null) {
  return isDisabled ? (
    <Tag color="red">disabled</Tag>
  ) : (
    <Tag color="green">active</Tag>
  );
}

// ---- safe webmail launcher (JAB-354) ------------------------------------

// useMailboxWebmail is the single owner of the open-blank-popup ->
// sever-opener -> mint -> navigate flow. Keeping it in one place is the point:
// JAB-330 shipped the opener-severing fix by hand into each of the three
// copies, and a fourth copy is exactly how the security fix was originally
// forgotten. It also unifies the two behaviors that had drifted between the
// copies:
//
//   - Blocked popup: warn and DO NOT mint. Admin/tenant used to call the mint
//     even when window.open returned null, silently burning a one-shot SSO URL
//     the user could never see.
//   - Mint failure: surface the typed `detail` (e.g. the rotate-password hint)
//     consistently, via the themed feedback bridge.
export function useMailboxWebmail() {
  const sso = useMintMailboxSSO();

  const launch = (id: string) => {
    // window.open MUST run synchronously with the click or popup blockers
    // intercept it; pop a blank tab now (opener already severed, JAB-330),
    // navigate it once the mint responds. See lib/ssoTab.
    const popup = openSsoTab(
      "Browser blocked the webmail popup — allow popups for this site or click again.",
    );
    if (!popup) return; // never mint an SSO URL the user can't reach
    sso.mutate(
      { id },
      {
        onSuccess: (data) => {
          if (!sendSsoTab(popup, data?.url)) feedback.message.error("Could not open webmail");
        },
        onError: (err: unknown) => {
          popup.close();
          const resp = (
            err as { response?: { data?: { error?: string; detail?: string } } }
          )?.response?.data;
          // Typed hint for pre-Step-8 mailboxes (password_enc NULL): tell the
          // user to rotate the password so SSO material gets populated.
          if (resp?.error === "sso_unavailable_rotate_password") {
            feedback.message.warning(
              resp.detail ?? "Rotate the mailbox password to enable webmail SSO.",
            );
            return;
          }
          feedback.message.error(
            resp?.detail ?? resp?.error ?? "Failed to open webmail",
          );
        },
      },
    );
  };

  return {
    launch,
    // Per-row pending flag for the action's spinner.
    isLaunching: (id: string) => sso.isPending && sso.variables?.id === id,
  };
}

// ---- password rotate action (JAB-333) -----------------------------------
//
// The three inventories share one change-password flow: "Change password"
// opens <MailboxChangePasswordModal>, which either generates a password
// (revealed exactly once via DatabaseUserPasswordModal) or sets one the user
// typed (nothing revealed). The reveal/toast/error core must stay identical: a
// one-shot generated password dropped silently is a real support incident, and
// that's exactly the kind of invariant that drifts across hand-copied screens.
// Each surface calls `startChange(...)` and renders both modals.

export interface MailboxChangeTarget {
  id: string;
  email: string;
  title?: string;
  /** Set by startChange: a fresh value per opening, so the form starts empty. */
  nonce?: number;
}

export interface MailboxReveal {
  email: string;
  password: string;
  title: string;
}

export function useMailboxPasswordReset() {
  const { t } = useTranslation();
  const rotateMutation = useRotateMailboxPassword();
  const [rotatingId, setRotatingId] = useState<string | null>(null);
  const [reveal, setReveal] = useState<MailboxReveal | null>(null);
  const [changeTarget, setChangeTarget] = useState<MailboxChangeTarget | null>(null);
  const { reset: resetRotate } = rotateMutation;
  const openCount = useRef(0);

  const rotate = useCallback(
    async (args: {
      id: string;
      email: string;
      newPassword?: string;
      title?: string;
    }): Promise<boolean> => {
      setRotatingId(args.id);
      try {
        const resp = await rotateMutation.mutateAsync({
          id: args.id,
          // Not trimmed: a typed password is used exactly as typed.
          new_password: args.newPassword || undefined,
        });
        if (resp.password) {
          setReveal({
            email: args.email,
            password: resp.password,
            title: args.title ?? t("mailboxes.actions.new_password"),
          });
        } else {
          // Custom password accepted — nothing to reveal.
          feedback.message.success(t("mailboxes.actions.password_changed"));
        }
        return true;
      } catch (err) {
        // Only the server's own words are shown: never the error object, whose
        // request config holds the typed password.
        const res = (err as { response?: { status?: number; data?: { error?: string; detail?: string } } })
          ?.response;
        feedback.message.error(
          res?.status === 429
            ? t("mailboxes.actions.too_many_attempts")
            : (res?.data?.detail ?? res?.data?.error ?? t("mailboxes.actions.failed_to_change_password")),
        );
        return false;
      } finally {
        setRotatingId(null);
      }
    },
    [rotateMutation, t],
  );

  return {
    rotate,
    // Per-row pending flag for the trigger's spinner.
    rotatingId,
    // The pending mutation itself, for callers wanting `.isPending` on a form.
    rotateMutation,
    // The "Change password" chooser: open it for a row, close it (which also
    // drops the typed password from the mutation's state).
    changeTarget,
    startChange: useCallback(
      (target: MailboxChangeTarget) => setChangeTarget({ ...target, nonce: ++openCount.current }),
      [],
    ),
    closeChange: useCallback(() => {
      setChangeTarget(null);
      resetRotate();
    }, [resetRotate]),
    // The reveal-once state + its modal.
    reveal,
    clearReveal: useCallback(() => setReveal(null), []),
    // Feed a server-generated password from ANOTHER action (e.g. the create
    // wizard) into the same reveal-once modal, so a one-shot password is shown
    // through one code path regardless of which action produced it.
    revealPassword: useCallback((r: MailboxReveal) => setReveal(r), []),
  };
}

// MailboxPasswordRevealModal renders the shared reveal-once modal from the
// hook's `reveal` state. Render it once per surface; it is inert until a
// generated password is captured.
export function MailboxPasswordRevealModal({
  reveal,
  onClose,
}: {
  reveal: MailboxReveal | null;
  onClose: () => void;
}) {
  return (
    <DatabaseUserPasswordModal
      open={reveal !== null}
      username={reveal?.email ?? ""}
      password={reveal?.password ?? ""}
      title={reveal?.title}
      onClose={onClose}
    />
  );
}

// Mirrors the server's rule (mailboxops.checkPassword): at least 8
// characters, at most 72 bytes, no control characters.
const hasControlChar = (s: string) =>
  Array.from(s).some((ch) => {
    const c = ch.charCodeAt(0);
    return c < 0x20 || (c >= 0x7f && c <= 0x9f) || c === 0x2028 || c === 0x2029;
  });
export function mailboxPasswordValid(pw: string): boolean {
  return (
    Array.from(pw).length >= 8 &&
    new TextEncoder().encode(pw).length <= 72 &&
    !hasControlChar(pw)
  );
}

// The "Change password" chooser shared by the admin and tenant mailbox lists.
// The typed password lives only in this component's state (the content is
// unmounted on close) and is never placed in a URL, a query key or a toast.
export function MailboxChangePasswordModal({
  target,
  onClose,
  rotate,
  busy,
}: {
  target: MailboxChangeTarget | null;
  onClose: () => void;
  rotate: (args: { id: string; email: string; newPassword?: string; title?: string }) => Promise<boolean>;
  busy: boolean;
}) {
  const { t } = useTranslation();
  return (
    <Modal
      open={target !== null}
      title={t("mailboxes.actions.change_title", { email: target?.email ?? "" })}
      onCancel={onClose}
      footer={null}
      destroyOnClose
      maskClosable={false}
    >
      {target && <ChangePasswordForm key={`${target.id}:${target.nonce}`} target={target} onClose={onClose} rotate={rotate} busy={busy} />}
    </Modal>
  );
}

function ChangePasswordForm({
  target,
  onClose,
  rotate,
  busy,
}: {
  target: MailboxChangeTarget;
  onClose: () => void;
  rotate: (args: { id: string; email: string; newPassword?: string; title?: string }) => Promise<boolean>;
  busy: boolean;
}) {
  const { t } = useTranslation();
  const [mode, setMode] = useState<"generate" | "set">("generate");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const mismatch = confirm !== "" && confirm !== password;
  const canSubmit = mode === "generate" || (mailboxPasswordValid(password) && password === confirm);

  const submit = async () => {
    const ok = await rotate({
      id: target.id,
      email: target.email,
      title: target.title,
      newPassword: mode === "set" ? password : undefined,
    });
    if (ok) onClose();
  };

  return (
    <Space direction="vertical" style={{ width: "100%" }} size="middle">
      <Radio.Group value={mode} onChange={(e) => setMode(e.target.value as "generate" | "set")}>
        <Radio value="generate">{t("mailboxes.actions.mode_generate")}</Radio>
        <Radio value="set">{t("mailboxes.actions.mode_set")}</Radio>
      </Radio.Group>
      {mode === "generate" ? (
        <Typography.Text type="secondary">{t("mailboxes.actions.generate_hint")}</Typography.Text>
      ) : (
        <>
          <Input.Password
            aria-label={t("mailboxes.actions.password_label")}
            placeholder={t("mailboxes.actions.password_label")}
            autoComplete="new-password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
          />
          <Input.Password
            aria-label={t("mailboxes.actions.confirm_label")}
            placeholder={t("mailboxes.actions.confirm_label")}
            autoComplete="new-password"
            value={confirm}
            onChange={(e) => setConfirm(e.target.value)}
            status={mismatch ? "error" : undefined}
          />
          {mismatch && <Typography.Text type="danger">{t("mailboxes.actions.mismatch")}</Typography.Text>}
          <Typography.Text type="secondary">{t("mailboxes.actions.password_rule")}</Typography.Text>
        </>
      )}
      <Typography.Text type="secondary">{t("mailboxes.actions.change_note")}</Typography.Text>
      <Space style={{ justifyContent: "flex-end", width: "100%" }}>
        <Button onClick={onClose}>{t("common.cancel", { defaultValue: "Cancel" })}</Button>
        <Button type="primary" disabled={!canSubmit} loading={busy} onClick={submit}>
          {mode === "set" ? t("mailboxes.actions.submit_set") : t("mailboxes.actions.submit_generate")}
        </Button>
      </Space>
    </Space>
  );
}
