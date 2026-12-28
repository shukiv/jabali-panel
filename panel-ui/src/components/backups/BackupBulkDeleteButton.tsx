// BackupBulkDeleteButton — "Delete selected" with its one confirmation, shared
// by the admin and tenant backup lists (GH #2998).
import { Button, Popconfirm } from "antd";
import { useTranslation } from "react-i18next";

import { DeleteOutlined } from "@icons";

export function BackupBulkDeleteButton({
  count,
  busy,
  onConfirm,
}: {
  count: number;
  busy: boolean;
  onConfirm: () => void;
}) {
  const { t } = useTranslation();
  return (
    <Popconfirm
      title={t("backupdelete.confirm_title", { count })}
      description={t("backupdelete.confirm_description")}
      okText={t("backupdelete.confirm_ok")}
      okButtonProps={{ danger: true }}
      onConfirm={onConfirm}
      disabled={count === 0}
    >
      <Button danger icon={<DeleteOutlined />} disabled={count === 0} loading={busy}>
        {t("backupdelete.delete_selected")}
        {count > 0 ? ` (${count})` : ""}
      </Button>
    </Popconfirm>
  );
}
