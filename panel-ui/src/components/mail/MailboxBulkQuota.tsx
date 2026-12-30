// MailboxBulkQuota — row selection + one "Set quota" action for the mailbox
// lists (GH #3007). The package's mailbox quota applies only at create, so
// after a migration many mailboxes need the same quota. The modal sends the
// existing PATCH /mailboxes/:id once per selected mailbox, one at a time (no
// parallel burst, so the per-IP limiter is not hit); the server checks each
// one as it does for a single edit (ownership, the package's per-mailbox cap).
// A summary lists how many changed and each failure with the server's detail.
import { useState, type ReactNode } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { Button, InputNumber, Modal, Space, Typography } from "antd";
import type { TableRowSelection } from "antd/es/table/interface";

import { apiClient } from "../../apiClient";
import { extractApiError } from "../../apiErrors";
import { feedback } from "../../lib/feedback";
import { invalidateMailInventory, type Mailbox } from "../../hooks/useMailboxes";

// Same unit and limits as the single-mailbox quota editor (EditMailboxModal).
const MIB = 1024 * 1024;
const QUOTA_MIN_MIB = 16;
const QUOTA_MAX_MIB = 1024 * 1024;
const QUOTA_STEP_MIB = 256;
const QUOTA_DEFAULT_MIB = 1024;

export const MAILBOX_BULK_QUOTA_MAX = 500;

type Picked = Pick<Mailbox, "id" | "email">;
interface Failure {
  email: string;
  detail: string;
}
interface Summary {
  changed: number;
  failures: Failure[];
}

// useMailboxBulkQuota owns the selection and the modal. `resetKey` encodes the
// page, page size, search, sort and any filter: when it changes the selection
// is dropped, so a selection never spans a view the user can no longer see.
export function useMailboxBulkQuota<T extends Picked = Mailbox>(resetKey: string): {
  rowSelection: TableRowSelection<T>;
  bar: ReactNode;
} {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [picked, setPicked] = useState<{ key: string; items: Picked[] }>({ key: resetKey, items: [] });
  const selected = picked.key === resetKey ? picked.items : [];
  const [open, setOpen] = useState(false);
  const [mib, setMib] = useState<number | null>(QUOTA_DEFAULT_MIB);
  const [busy, setBusy] = useState(false);
  const [progress, setProgress] = useState(0);
  const [summary, setSummary] = useState<Summary | null>(null);

  const select = (rows: T[]) => {
    let items: Picked[] = rows.map((r) => ({ id: r.id, email: r.email }));
    if (items.length > MAILBOX_BULK_QUOTA_MAX) {
      items = items.slice(0, MAILBOX_BULK_QUOTA_MAX);
      feedback.message.warning(t("mailboxbulkquota.cap", { max: MAILBOX_BULK_QUOTA_MAX }));
    }
    setPicked({ key: resetKey, items });
  };

  const rowSelection: TableRowSelection<T> = {
    selectedRowKeys: selected.map((s) => s.id),
    onChange: (_keys, rows) => select(rows),
  };

  const clear = () => setPicked({ key: resetKey, items: [] });

  const close = () => {
    if (busy) return;
    setOpen(false);
    setSummary(null);
  };

  const run = async () => {
    if (mib == null || selected.length === 0) return;
    const targets = selected;
    const quota_bytes = Math.round(mib) * MIB;
    setBusy(true);
    setProgress(0);
    const failures: Failure[] = [];
    let changed = 0;
    for (const m of targets) {
      try {
        await apiClient.patch(`/mailboxes/${m.id}`, { quota_bytes });
        changed++;
      } catch (err) {
        failures.push({ email: m.email, detail: extractApiError(err, t("mailboxbulkquota.failed")) });
      }
      setProgress((p) => p + 1);
    }
    setBusy(false);
    setSummary({ changed, failures });
    clear();
    invalidateMailInventory(qc);
  };

  const bar =
    selected.length === 0 && !open ? null : (
      <>
        <Space style={{ marginBottom: 8 }}>
          <Button
            disabled={selected.length === 0}
            onClick={() => {
              setSummary(null);
              setOpen(true);
            }}
          >
            {t("mailboxbulkquota.set_quota")}
            {selected.length > 0 ? ` (${selected.length})` : ""}
          </Button>
          <Button type="link" disabled={selected.length === 0} onClick={clear}>
            {t("mailboxbulkquota.clear")}
          </Button>
        </Space>
        <Modal
          open={open}
          title={t("mailboxbulkquota.title")}
          onCancel={close}
          maskClosable={!busy}
          closable={!busy}
          destroyOnHidden
          footer={
            summary ? (
              <Button type="primary" onClick={close}>
                {t("mailboxbulkquota.close")}
              </Button>
            ) : (
              <Space>
                <Button onClick={close} disabled={busy}>
                  {t("mailboxbulkquota.cancel")}
                </Button>
                <Button type="primary" loading={busy} disabled={mib == null || selected.length === 0} onClick={() => void run()}>
                  {busy
                    ? t("mailboxbulkquota.progress", { done: progress, total: selected.length })
                    : t("mailboxbulkquota.apply")}
                </Button>
              </Space>
            )
          }
        >
          {summary ? (
            <div>
              <Typography.Paragraph>
                {t("mailboxbulkquota.summary", { changed: summary.changed, failed: summary.failures.length })}
              </Typography.Paragraph>
              {summary.failures.length > 0 && (
                <ul style={{ paddingLeft: 20, margin: 0 }}>
                  {summary.failures.map((f) => (
                    <li key={f.email}>
                      <Typography.Text code>{f.email}</Typography.Text> {f.detail}
                    </li>
                  ))}
                </ul>
              )}
            </div>
          ) : (
            <div>
              <Typography.Paragraph>{t("mailboxbulkquota.intro", { count: selected.length })}</Typography.Paragraph>
              <label>
                {t("mailboxbulkquota.quota_mib")}{" "}
                <InputNumber
                  aria-label={t("mailboxbulkquota.quota_mib")}
                  min={QUOTA_MIN_MIB}
                  max={QUOTA_MAX_MIB}
                  step={QUOTA_STEP_MIB}
                  value={mib}
                  onChange={setMib}
                  style={{ width: 200 }}
                />
              </label>
            </div>
          )}
        </Modal>
      </>
    );

  return { rowSelection, bar };
}
