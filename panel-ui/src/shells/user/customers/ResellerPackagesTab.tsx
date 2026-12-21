import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Button, Space, Table, Tooltip } from "antd";
import { DeleteOutlined, EditOutlined, PlusOutlined } from "@icons";

import { RowActions } from "../../../components/RowActions";
import { feedback } from "../../../lib/feedback";
import {
  quotaLabel,
  type CustomerPackage,
} from "../../../hooks/useResellerCustomers";
import {
  MAX_RESELLER_PACKAGES,
  resellerPackageError,
  useResellerPackageMutations,
  type ResellerPackage,
} from "../../../hooks/useResellerPackages";
import { ResellerPackageDrawer } from "./ResellerPackageDrawer";

const countLabel = (value: number) => (value === 0 ? "∞" : value);

type Props = {
  packages: ResellerPackage[];
  loading: boolean;
  bases: CustomerPackage[];
};

export function ResellerPackagesTab({ packages, loading, bases }: Props) {
  const { t } = useTranslation();
  const { remove } = useResellerPackageMutations();
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [editing, setEditing] = useState<ResellerPackage | null>(null);
  const full = packages.length >= MAX_RESELLER_PACKAGES;

  const openDrawer = (pkg: ResellerPackage | null) => {
    setEditing(pkg);
    setDrawerOpen(true);
  };

  const deletePackage = async (pkg: ResellerPackage) => {
    try {
      await remove.mutateAsync(pkg.id);
      feedback.message.success(t("customers.packages.deleted"));
    } catch (err) {
      feedback.message.error(resellerPackageError(err, t).message);
    }
  };

  return (
    <>
      <Space style={{ width: "100%", justifyContent: "flex-end", marginBottom: 12 }}>
        <Tooltip title={full ? t("customers.packages.limit_reached") : undefined}>
          <span>
            <Button
              type="primary"
              icon={<PlusOutlined />}
              disabled={full}
              onClick={() => openDrawer(null)}
            >
              {t("customers.packages.new")}
            </Button>
          </span>
        </Tooltip>
      </Space>
      <Table<ResellerPackage>
        rowKey="id"
        loading={loading}
        dataSource={packages}
        pagination={false}
        scroll={{ x: "max-content" }}
        locale={{ emptyText: t("customers.packages.empty") }}
      >
        <Table.Column title={t("customers.packages.name")} dataIndex="name" />
        <Table.Column title={t("customers.packages.base")} dataIndex="base_package_name" />
        <Table.Column
          title={t("customers.packages.col.disk")}
          dataIndex="disk_quota_mb"
          render={quotaLabel}
        />
        <Table.Column
          title={t("customers.packages.col.bandwidth")}
          dataIndex="bandwidth_quota_mb"
          render={quotaLabel}
        />
        <Table.Column
          title={t("customers.packages.col.domains")}
          dataIndex="max_domains"
          render={countLabel}
        />
        <Table.Column
          title={t("customers.packages.col.mailboxes")}
          dataIndex="max_email_accounts"
          render={countLabel}
        />
        <Table.Column
          title={t("customers.packages.col.databases")}
          dataIndex="max_databases"
          render={countLabel}
        />
        <Table.Column title={t("customers.packages.col.customers")} dataIndex="customers" />
        <Table.Column<ResellerPackage>
          title={t("customers.actions")}
          render={(_value: unknown, pkg) => (
            <RowActions
              actions={[
                {
                  key: "edit",
                  label: t("customers.packages.edit"),
                  icon: <EditOutlined />,
                  onClick: () => openDrawer(pkg),
                },
                {
                  key: "delete",
                  label: t("customers.delete"),
                  icon: <DeleteOutlined />,
                  onClick: () => void deletePackage(pkg),
                  danger: true,
                  disabled: pkg.customers > 0,
                  tooltip:
                    pkg.customers > 0
                      ? t("customers.packages.delete_in_use_tooltip")
                      : undefined,
                  confirm: {
                    title: t("customers.delete_confirm", { name: pkg.name }),
                  },
                },
              ]}
            />
          )}
        />
      </Table>
      <ResellerPackageDrawer
        open={drawerOpen}
        pkg={editing}
        bases={bases}
        onClose={() => setDrawerOpen(false)}
      />
    </>
  );
}
