// useBackupBulkDelete — the row-selection state and the one bulk-delete call
// shared by the admin and tenant backup lists (GH #2998). The server marks the
// backups for the background delete and answers 202 with counts; the toast
// reports them. The tenant route answers 404 for the whole request when one id
// is gone, so only ids that are still in the current rows and still deletable
// are selected or posted: a row the worker deleted drops out by itself.
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { apiClient } from "../../apiClient";
import { extractApiError } from "../../apiErrors";
import { feedback } from "../../lib/feedback";

interface BulkDeleteResult {
  queued: number;
  skipped_running: number;
  already_pending: number;
}

export function useBackupBulkDelete(endpoint: string, onDone: () => void, deletableIds: string[]) {
  const { t } = useTranslation();
  const [picked, setPicked] = useState<string[]>([]);
  const idsKey = deletableIds.join("\n");
  const selected = useMemo(() => {
    const live = new Set(deletableIds);
    return picked.filter((id) => live.has(id));
    // eslint-disable-next-line react-hooks/exhaustive-deps -- idsKey is the content of deletableIds
  }, [picked, idsKey]);
  const setSelected = setPicked;
  const [busy, setBusy] = useState(false);

  const toggle = (ids: string[], on: boolean) =>
    setSelected((cur) => (on ? Array.from(new Set([...cur, ...ids])) : cur.filter((id) => !ids.includes(id))));

  const run = async () => {
    setBusy(true);
    try {
      const resp = await apiClient.post<BulkDeleteResult>(endpoint, { job_ids: selected });
      feedback.message.success(
        t("backupdelete.result", {
          queued: resp.data.queued,
          skipped: resp.data.skipped_running,
          already: resp.data.already_pending,
        }),
      );
      setSelected([]);
      onDone();
    } catch (err) {
      feedback.message.error(extractApiError(err, t("backupdelete.failed")));
    } finally {
      setBusy(false);
    }
  };

  return { selected, toggle, clear: () => setSelected([]), run, busy };
}
