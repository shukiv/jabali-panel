// BackupDeletingTag — the "Deleting…" pill of a backup that waits for the
// background delete (GH #2998). The admin list passes the last failed
// attempt's error, shown on hover; the tenant payload carries none.
import { Tag, Tooltip } from "antd";
import { useTranslation } from "react-i18next";

import { LoadingOutlined } from "@icons";

export function BackupDeletingTag({ lastError }: { lastError?: string | null }) {
  const { t } = useTranslation();
  const tag = (
    <Tag color="orange" icon={<LoadingOutlined />}>
      {t("backupdelete.deleting")}
    </Tag>
  );
  return lastError ? <Tooltip title={lastError}>{tag}</Tooltip> : tag;
}
