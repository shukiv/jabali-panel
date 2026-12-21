import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useAuth } from "../../../auth/AuthContext";
import {
  Alert,
  Button,
  Card,
  Col,
  Progress,
  Row,
  Space,
  Table,
  Tag,
  Typography,
} from "antd";
import {
  AppstoreOutlined,
  DeleteOutlined,
  EditOutlined,
  LoginOutlined,
  PlusOutlined,
  PoweroffOutlined,
  TeamOutlined,
  UserOutlined,
  KeyOutlined,
  SafetyOutlined,
} from "@icons";

import { CollapsibleAlert } from "../../../components/CollapsibleAlert";
import { RowActions } from "../../../components/RowActions";
import { SearchableTableStringQ } from "../../../components/SearchableTable";
import { Timestamp } from "../../../components/Timestamp";
import { feedback } from "../../../lib/feedback";
import {
  quotaLabel,
  useResellerCustomerActions,
  useResellerOverview,
  RESELLER_CUSTOMERS,
  resellerCustomerErrorMessage,
  type ResellerCustomer,
} from "../../../hooks/useResellerCustomers";
import { useResellerPackages } from "../../../hooks/useResellerPackages";
import { useTableURL } from "../../../hooks/useTableURL";
import { useTabParam } from "../../../hooks/useTabParam";
import { startCustomerImpersonation } from "../../../impersonation";
import { CustomerCreateDrawer } from "./CustomerCreateDrawer";
import { CustomerDetailDrawer } from "./CustomerDetailDrawer";
import { CustomerNamesDrawer } from "./CustomerNamesDrawer";
import { CustomerPackageDrawer } from "./CustomerPackageDrawer";
import { ResellerPackagesTab } from "./ResellerPackagesTab";
import { TempPasswordModal } from "./TempPasswordModal";

function customerStatus(
  customer: ResellerCustomer,
  t: (key: string) => string,
) {
  if (customer.suspended_with_reseller)
    return <Tag>{t("customers.status.with_reseller")}</Tag>;
  if (customer.suspended_by_reseller)
    return <Tag color="orange">{t("customers.status.by_you")}</Tag>;
  if (customer.suspended)
    return <Tag color="red">{t("customers.status.by_admin")}</Tag>;
  return <Tag color="green">{t("customers.status.active")}</Tag>;
}

type TabKey = "customers" | "packages";

export function CustomersPage() {
  const { t } = useTranslation();
  const { canManageCustomers } = useAuth();
  const list = useTableURL<ResellerCustomer>({
    resource: RESELLER_CUSTOMERS,
    defaultSort: "created_at",
    defaultOrder: "desc",
  });
  const overview = useResellerOverview(canManageCustomers);
  const ownPackagesQuery = useResellerPackages(canManageCustomers);
  const ownPackages = ownPackagesQuery.data ?? [];
  const actions = useResellerCustomerActions(t);
  const [tab, setTab] = useTabParam<TabKey>("customers");

  const [createOpen, setCreateOpen] = useState(false);
  const [detail, setDetail] = useState<ResellerCustomer | null>(null);
  const [packageTarget, setPackageTarget] = useState<ResellerCustomer | null>(
    null,
  );
  const [namesTarget, setNamesTarget] = useState<ResellerCustomer | null>(null);
  const [password, setPassword] = useState<string | null>(null);
  const packages = overview.data?.allowed_packages ?? [];
  const allocated = overview.data?.allocated;
  const quota = overview.data?.quota;

  const openNames = (customer: ResellerCustomer) => {
    setNamesTarget(customer);
  };

  const confirmDelete = (customer: ResellerCustomer) =>
    actions.remove(customer.id);

  const resetPassword = async (customer: ResellerCustomer) => {
    const result = await actions.resetPassword(customer.id);
    if (result?.password) setPassword(result.password);
  };

  const logInAs = async (customer: ResellerCustomer) => {
    try {
      await startCustomerImpersonation(customer.id);
      feedback.message.success(t("customers.impersonation_started"));
      window.location.assign("/jabali-panel/dashboard");
    } catch (err) {
      feedback.message.error(resellerCustomerErrorMessage(err, t));
    }
  };

  const figure = (
    label: string,
    current: number | undefined,
    max: number | undefined,
  ) => (
    <Card>
      <Typography.Text type="secondary">{label}</Typography.Text>
      <Typography.Title level={4}>
        {current ?? 0} / {max === 0 ? "∞" : (max ?? "—")}
      </Typography.Title>
      <Progress
        percent={
          max ? Math.min(100, Math.round(((current ?? 0) / max) * 100)) : 0
        }
        showInfo={false}
      />
    </Card>
  );

  const renderActions = (customer: ResellerCustomer) => {
    const adminSuspended =
      customer.suspended &&
      !customer.suspended_by_reseller &&
      !customer.suspended_with_reseller;
    const tooltip = t("customers.admin_suspension_tooltip");
    const accountName = customer.username || customer.email;

    return (
      <RowActions
        actions={[
          {
            key: "login-as",
            label: t("customers.login_as"),
            icon: <LoginOutlined />,
            onClick: () => void logInAs(customer),
            hidden: customer.suspended,
          },
          {
            key: "unsuspend",
            label: t("customers.unsuspend"),
            icon: <PoweroffOutlined />,
            onClick: () => actions.unsuspend(customer.id),
            hidden:
              !customer.suspended || customer.suspended_with_reseller ||
              (!customer.suspended_by_reseller && !adminSuspended),
            disabled: adminSuspended,
            tooltip: adminSuspended ? tooltip : undefined,
            confirm: adminSuspended
              ? undefined
              : { title: t("customers.unsuspend_confirm", { name: accountName }) },
          },
          {
            key: "edit-names",
            label: t("customers.edit_names"),
            icon: <EditOutlined />,
            onClick: () => openNames(customer),
          },
          {
            key: "change-package",
            label: t("customers.change_package"),
            icon: <UserOutlined />,
            onClick: () => setPackageTarget(customer),
          },
          {
            key: "reset-password",
            label: t("customers.reset_password"),
            icon: <KeyOutlined />,
            onClick: () => void resetPassword(customer),
            confirm: { title: t("customers.reset_password_confirm", { name: accountName }) },
          },
          {
            key: "reset-2fa",
            label: t("customers.reset_2fa"),
            icon: <SafetyOutlined />,
            onClick: () => actions.resetTwoFactor(customer.id),
            confirm: { title: t("customers.reset_2fa_confirm", { name: accountName }) },
          },
          {
            key: "suspend",
            label: t("customers.suspend"),
            icon: <PoweroffOutlined />,
            onClick: () => actions.suspend(customer.id),
            hidden: customer.suspended || customer.suspended_with_reseller,
            confirm: { title: t("customers.suspend_confirm", { name: accountName }) },
          },
          {
            key: "delete",
            label: t("customers.delete"),
            icon: <DeleteOutlined />,
            onClick: () => confirmDelete(customer),
            danger: true,
            disabled: adminSuspended,
            confirm: { title: t("customers.delete_confirm", { name: accountName }) },
          },
        ]}
      />
    );
  };

  return (
    <div>
      <Space
        style={{
          width: "100%",
          justifyContent: "space-between",
          marginBottom: 16,
        }}
      >
        <Typography.Title level={3} style={{ margin: 0 }}>
          <TeamOutlined /> {t("customers.title")}
        </Typography.Title>
        {tab === "customers" && (
          <Button
            type="primary"
            icon={<PlusOutlined />}
            onClick={() => setCreateOpen(true)}
          >
            {t("customers.create")}
          </Button>
        )}
      </Space>

      <CollapsibleAlert
        storageKey="customers.plan"
        type="info"
        message={t("customers.plan.title")}
        description={t("customers.plan.description")}
      />
      {overview.isError && (
        <Alert type="error" message={t("customers.load_error")} />
      )}
      <Row gutter={[12, 12]} style={{ margin: "16px 0" }}>
        <Col xs={24} md={8}>
          {figure(
            t("customers.plan.accounts"),
            allocated?.accounts,
            quota?.max_accounts,
          )}
        </Col>
        <Col xs={24} md={8}>
          {figure(
            t("customers.plan.disk"),
            allocated?.disk_mb,
            quota?.max_disk_mb,
          )}
        </Col>
        <Col xs={24} md={8}>
          {figure(
            t("customers.plan.bandwidth"),
            allocated?.bandwidth_mb,
            quota?.max_bandwidth_mb,
          )}
        </Col>
      </Row>
      <Card
        title={t("customers.plan.allowed_packages")}
        style={{ marginBottom: 16 }}
      >
        {packages.map((pkg) => (
          <Tag key={pkg.id}>
            {pkg.name}: {quotaLabel(pkg.disk_quota_mb)} /{" "}
            {quotaLabel(pkg.bandwidth_quota_mb)}
          </Tag>
        ))}
      </Card>

      <Card
        tabList={[
          {
            key: "customers",
            label: (
              <Space size={6} style={{ whiteSpace: "nowrap" }}>
                <TeamOutlined />
                {t("customers.packages.tab_customers")}
              </Space>
            ),
          },
          {
            key: "packages",
            label: (
              <Space size={6} style={{ whiteSpace: "nowrap" }}>
                <AppstoreOutlined />
                {t("customers.packages.tab_packages")}
              </Space>
            ),
          },
        ]}
        activeTabKey={tab}
        onTabChange={(key) => setTab(key as TabKey)}
      >
      {tab === "packages" ? (
        <ResellerPackagesTab
          packages={ownPackages}
          loading={ownPackagesQuery.isLoading}
          bases={packages}
        />
      ) : (
      <SearchableTableStringQ<ResellerCustomer>
        rowKey="id"
        loading={list.isLoading}
        dataSource={list.items}
        initialSearch={list.params.q}
        onSearchChange={(q) => list.setParams({ q, page: 1 })}
        searchPlaceholder={t("customers.search")}
        pagination={{
          current: list.params.page,
          pageSize: list.params.pageSize,
          total: list.total,
        }}
        scroll={{ x: "max-content" }}
      >
        <Table.Column<ResellerCustomer>
          title={t("customers.username")}
          dataIndex="username"
          render={(username: string | null, customer: ResellerCustomer) => (
            <Button type="link" onClick={() => setDetail(customer)}>
              {username || customer.email}
            </Button>
          )}
        />
        <Table.Column title={t("customers.email")} dataIndex="email" />
        <Table.Column
          title={t("customers.package")}
          dataIndex="package_name"
          render={(name: string) => name || "—"}
        />
        <Table.Column
          title={t("customers.status_column")}
          render={(_value: unknown, customer: ResellerCustomer) =>
            customerStatus(customer, t)
          }
        />
        <Table.Column
          title={t("users.col.created")}
          dataIndex="created_at"
          render={(created: string) => <Timestamp value={created} />}
        />
        <Table.Column
          title={t("customers.actions")}
          render={(_value: unknown, customer: ResellerCustomer) =>
            renderActions(customer)
          }
        />
      </SearchableTableStringQ>
      )}
      </Card>

      <CustomerCreateDrawer
        open={createOpen}
        packages={packages}
        ownPackages={ownPackages}
        onClose={() => setCreateOpen(false)}
        onCreated={actions.invalidateOverview}
      />
      <CustomerDetailDrawer
        customer={detail}
        packages={packages}
        ownPackages={ownPackages}
        onClose={() => setDetail(null)}
      />
      <CustomerPackageDrawer
        customer={packageTarget}
        packages={packages}
        ownPackages={ownPackages}
        onClose={() => setPackageTarget(null)}
      />
      <CustomerNamesDrawer
        customer={namesTarget}
        onClose={() => setNamesTarget(null)}
        onUpdated={actions.invalidateOverview}
      />
      <TempPasswordModal
        password={password}
        onClose={() => setPassword(null)}
      />
    </div>
  );
}
