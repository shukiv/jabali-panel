import { useTranslation } from "react-i18next";
import { Descriptions, Drawer, Grid, Spin, Tag } from "antd";

import { Timestamp } from "../../../components/Timestamp";
import {
  useResellerCustomerDetail,
  type CustomerPackage,
  type ResellerCustomer,
} from "../../../hooks/useResellerCustomers";
import { humanBytes } from "../../../utils/bytes";

type Props = {
  customer: ResellerCustomer | null;
  packages: CustomerPackage[];
  ownPackages: CustomerPackage[];
  onClose: () => void;
};

export function CustomerDetailDrawer({
  customer,
  packages,
  ownPackages,
  onClose,
}: Props) {
  const { t } = useTranslation();
  const screens = Grid.useBreakpoint();
  const detail = useResellerCustomerDetail(customer?.id, !!customer);
  const pkg = [...packages, ...ownPackages].find(
    (item) => item.id === detail.data?.package_id,
  );
  const usage = detail.data?.usage;
  const adminSuspended =
    !!detail.data?.suspended &&
    !detail.data.suspended_by_reseller &&
    !detail.data.suspended_with_reseller;

  return (
    <Drawer
      title={t("customers.detail_title")}
      open={!!customer}
      onClose={onClose}
      width={screens.lg !== false ? 520 : undefined}
      placement="right"
    >
      {detail.isLoading && <Spin />}
      {detail.data && (
        <Descriptions column={1} bordered size="small">
          <Descriptions.Item label={t("customers.username")}>
            {detail.data.username || "—"}
          </Descriptions.Item>
          <Descriptions.Item label={t("customers.email")}>
            {detail.data.email}
          </Descriptions.Item>
          <Descriptions.Item
            label={t("customers.name")}
          >{`${detail.data.name_first} ${detail.data.name_last}`}</Descriptions.Item>
          <Descriptions.Item label={t("customers.package")}>
            {detail.data.package_name || "—"}
          </Descriptions.Item>
          <Descriptions.Item label={t("customers.status_label")}>
            {adminSuspended ? (
              <Tag color="red">{t("customers.status.by_admin")}</Tag>
            ) : detail.data.suspended_by_reseller ? (
              <Tag color="orange">{t("customers.status.by_you")}</Tag>
            ) : detail.data.suspended_with_reseller ? (
              <Tag>{t("customers.status.with_reseller")}</Tag>
            ) : (
              <Tag color="green">{t("customers.status.active")}</Tag>
            )}
          </Descriptions.Item>
          <Descriptions.Item label={t("customers.created")}>
            <Timestamp value={detail.data.created_at} />
          </Descriptions.Item>
          <Descriptions.Item label={t("customers.usage.disk")}>
            {humanBytes(usage?.disk_used?.bytes ?? 0)} /{" "}
            {humanBytes((pkg?.disk_quota_mb ?? 0) * 1024 * 1024)}
          </Descriptions.Item>
          <Descriptions.Item label={t("customers.usage.bandwidth")}>
            {usage?.current?.bandwidth?.used_mb == null
              ? "—"
              : `${usage.current.bandwidth.used_mb} MB`}{" "}
            / {pkg?.bandwidth_quota_mb ?? 0} MB
          </Descriptions.Item>
        </Descriptions>
      )}
      {detail.isError && <Tag color="red">{t("customers.load_error")}</Tag>}
    </Drawer>
  );
}
