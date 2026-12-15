import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useAuth } from "../../../auth/AuthContext";
import {
  Alert,
  Button,
  Card,
  Col,
  Popconfirm,
  Progress,
  Row,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
} from "antd";
import {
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
import { RowActionButton } from "../../../components/RowActionButton";
import { SearchableTableStringQ } from "../../../components/SearchableTable";
import { Timestamp } from "../../../components/Timestamp";
import { feedback } from "../../../lib/feedback";
import {
  useResellerCustomerActions,
  useResellerOverview,
  RESELLER_CUSTOMERS,
  resellerCustomerErrorMessage,
  type ResellerCustomer,
} from "../../../hooks/useResellerCustomers";
import { useTableURL } from "../../../hooks/useTableURL";
import { startCustomerImpersonation } from "../../../impersonation";
import { CustomerCreateDrawer } from "./CustomerCreateDrawer";
import { CustomerDetailDrawer } from "./CustomerDetailDrawer";
import { CustomerNamesDrawer } from "./CustomerNamesDrawer";
import { CustomerPackageDrawer } from "./CustomerPackageDrawer";
import { TempPasswordModal } from "./TempPasswordModal";

const quotaLabel = (value: number) => (value === 0 ? "∞" : `${value} MB`);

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

export function CustomersPage() {
  const { t } = useTranslation();
  const { canManageCustomers } = useAuth();
  const list = useTableURL<ResellerCustomer>({
    resource: RESELLER_CUSTOMERS,
    defaultSort: "created_at",
    defaultOrder: "desc",
  });
  const overview = useResellerOverview(canManageCustomers);
  const actions = useResellerCustomerActions(t);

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
      <Space wrap size={4}>
        <RowActionButton
          icon={<EditOutlined />}
          onClick={() => openNames(customer)}
        >
          {t("customers.edit_names")}
        </RowActionButton>
        <RowActionButton
          icon={<UserOutlined />}
          onClick={() => setPackageTarget(customer)}
        >
          {t("customers.change_package")}
        </RowActionButton>
        <Popconfirm
          title={t("customers.reset_password_confirm", { name: accountName })}
          onConfirm={() => resetPassword(customer)}
        >
          <RowActionButton icon={<KeyOutlined />}>
            {t("customers.reset_password")}
          </RowActionButton>
        </Popconfirm>
        <Popconfirm
          title={t("customers.reset_2fa_confirm", { name: accountName })}
          onConfirm={() => actions.resetTwoFactor(customer.id)}
        >
          <RowActionButton icon={<SafetyOutlined />}>
            {t("customers.reset_2fa")}
          </RowActionButton>
        </Popconfirm>
        {customer.suspended_by_reseller ? (
          <Popconfirm
            title={t("customers.unsuspend_confirm", { name: accountName })}
            onConfirm={() => actions.unsuspend(customer.id)}
          >
            <RowActionButton icon={<PoweroffOutlined />}>
              {t("customers.unsuspend")}
            </RowActionButton>
          </Popconfirm>
        ) : adminSuspended ? (
          <Tooltip title={tooltip}>
            <span>
              <RowActionButton disabled icon={<PoweroffOutlined />}>
                {t("customers.unsuspend")}
              </RowActionButton>
            </span>
          </Tooltip>
        ) : !customer.suspended_with_reseller ? (
          <Popconfirm
            title={t("customers.suspend_confirm", { name: accountName })}
            onConfirm={() => actions.suspend(customer.id)}
          >
            <RowActionButton icon={<PoweroffOutlined />}>
              {t("customers.suspend")}
            </RowActionButton>
          </Popconfirm>
        ) : null}
        <Tooltip title={adminSuspended ? tooltip : undefined}>
          <span>
            {adminSuspended ? (
              <RowActionButton danger disabled icon={<DeleteOutlined />}>
                {t("customers.delete")}
              </RowActionButton>
            ) : (
              <Popconfirm
                title={t("customers.delete_confirm", { name: accountName })}
                onConfirm={() => confirmDelete(customer)}
              >
                <RowActionButton danger icon={<DeleteOutlined />}>
                  {t("customers.delete")}
                </RowActionButton>
              </Popconfirm>
            )}
          </span>
        </Tooltip>
        {!customer.suspended && (
          <RowActionButton
            icon={<LoginOutlined />}
            onClick={() => void logInAs(customer)}
          >
            {t("customers.login_as")}
          </RowActionButton>
        )}
      </Space>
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
        <Button
          type="primary"
          icon={<PlusOutlined />}
          onClick={() => setCreateOpen(true)}
        >
          {t("customers.create")}
        </Button>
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
          title={t("customers.status")}
          render={(_value: unknown, customer: ResellerCustomer) =>
            customerStatus(customer, t)
          }
        />
        <Table.Column
          title={t("customers.created")}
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

      <CustomerCreateDrawer
        open={createOpen}
        packages={packages}
        onClose={() => setCreateOpen(false)}
        onCreated={actions.invalidateOverview}
      />
      <CustomerDetailDrawer
        customer={detail}
        packages={packages}
        onClose={() => setDetail(null)}
      />
      <CustomerPackageDrawer
        customer={packageTarget}
        packages={packages}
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
