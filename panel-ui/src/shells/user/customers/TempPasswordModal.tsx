import { useTranslation } from "react-i18next";
import { Alert, Button, Modal, Typography } from "antd";

export function TempPasswordModal({
  password,
  onClose,
}: {
  password: string | null;
  onClose: () => void;
}) {
  const { t } = useTranslation();
  if (password === null) return null;
  return (
    <Modal
      title={t("customers.temporary_password_title")}
      open
      onCancel={onClose}
      footer={<Button onClick={onClose}>{t("common.close")}</Button>}
      destroyOnClose
    >
      <Typography.Paragraph copyable>{password}</Typography.Paragraph>
      <Alert type="warning" title={t("customers.password_once")} />
    </Modal>
  );
}
