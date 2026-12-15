import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Alert, Button, Card, Col, Drawer, Form, Input, Modal, Popconfirm, Progress, Row, Select, Space, Tag, Tooltip, Typography, message } from "antd";
import { CopyOutlined, DeleteOutlined, EditOutlined, KeyOutlined, LoginOutlined, PlusOutlined, SafetyOutlined, PoweroffOutlined, UserOutlined } from "@icons";
import { apiClient } from "../../../apiClient";
import { useTableURL } from "../../../hooks/useTableURL";
import { SearchableTableStringQ } from "../../../components/SearchableTable";
import { CollapsibleAlert } from "../../../components/CollapsibleAlert";
import { RowActionButton } from "../../../components/RowActionButton";
import { RowDeleteButton } from "../../../components/RowDeleteButton";
import { Timestamp } from "../../../components/Timestamp";
import { startCustomerImpersonation } from "../../../impersonation";
import { useAuth } from "../../../auth/AuthContext";

type Customer = { id: string; username: string | null; email: string; name_first: string; name_last: string; package_id: string | null; package_name: string; suspended: boolean; suspended_by_reseller: boolean; suspended_with_reseller: boolean; created_at: string };
type Pkg = { id: string; name: string; disk_quota_mb: number; bandwidth_quota_mb: number };
type Overview = { quota: { max_accounts: number; max_disk_mb: number; max_bandwidth_mb: number }; allocated: { accounts: number; disk_mb: number; bandwidth_mb: number }; allowed_packages: Pkg[] };
const RESOURCE = "reseller/customers";
const formatQuota = (v: number) => v === 0 ? "∞" : `${v} MB`;

export function CustomersPage() {
  const { t } = useTranslation();
  const { canManageCustomers } = useAuth();
  const qc = useQueryClient();
  const query = useTableURL<Customer>({ resource: RESOURCE, defaultSort: "created_at", defaultOrder: "desc" });
  const overview = useQuery({ queryKey: ["reseller", "overview"], queryFn: async () => (await apiClient.get<Overview>("/reseller/overview")).data, enabled: canManageCustomers });
  const refresh = () => Promise.all([qc.invalidateQueries({ queryKey: ["list", RESOURCE] }), qc.invalidateQueries({ queryKey: ["reseller", "overview"] })]);
  const [createOpen, setCreateOpen] = useState(false);
  const [detail, setDetail] = useState<Customer | null>(null);
  const [packageTarget, setPackageTarget] = useState<Customer | null>(null);
  const [password, setPassword] = useState<string | null>(null);
  const [passwordOpen, setPasswordOpen] = useState(false);
  const [editTarget, setEditTarget] = useState<Customer | null>(null);
  const [form] = Form.useForm();
  const [pkgForm] = Form.useForm();
  const [editForm] = Form.useForm();
  const mutate = useMutation({ mutationFn: async ({ id, method, path, body }: { id?: string; method: "post" | "put" | "patch" | "delete"; path: string; body?: unknown }) => (await apiClient.request({ method, url: id ? `${RESOURCE}/${id}${path}` : path, data: body })).data, onSuccess: refresh });
  const customers = query.items;
  const status = (r: Customer) => r.suspended_with_reseller ? <Tag>{t("customers.status.with_reseller")}</Tag> : r.suspended_by_reseller ? <Tag color="orange">{t("customers.status.by_you")}</Tag> : r.suspended ? <Tag color="red">{t("customers.status.by_admin")}</Tag> : <Tag color="green">{t("customers.status.active")}</Tag>;
  const detailQ = useQuery({ queryKey: [RESOURCE, detail?.id], queryFn: async () => (await apiClient.get<Customer & { usage?: { disk_used?: { bytes: number }; effective?: { disk_quota_mb?: number }; current?: { bandwidth?: { used_mb?: number } } } }>(`${RESOURCE}/${detail?.id}`)).data, enabled: !!detail?.id });
  const detailPackage = overview.data?.allowed_packages.find((pkg) => pkg.id === detailQ.data?.package_id);
  const copy = async (value: string) => { await navigator.clipboard.writeText(value); message.success(t("customers.copied")); };
  const columns = useMemo(() => [
    { title: t("customers.username"), dataIndex: "username", render: (_: string | null, row: Customer) => <Button type="link" onClick={() => setDetail(row)}>{row.username || row.email}</Button> },
    { title: t("customers.email"), dataIndex: "email" },
    { title: t("customers.package"), dataIndex: "package_name", render: (v: string) => v || "—" },
    { title: t("customers.status"), render: (_: unknown, row: Customer) => status(row) },
    { title: t("customers.created"), dataIndex: "created_at", render: (v: string) => <Timestamp value={v} /> },
    { title: t("customers.actions"), render: (_: unknown, row: Customer) => {
      const adminSuspended = row.suspended && !row.suspended_by_reseller && !row.suspended_with_reseller;
      const tooltip = t("customers.admin_suspension_tooltip");
      return <Space wrap size={4}>
        <RowActionButton icon={<EditOutlined />} onClick={() => { editForm.setFieldsValue({ name_first: row.name_first, name_last: row.name_last }); setEditTarget(row); }}>{t("customers.edit_names")}</RowActionButton>
        <RowActionButton icon={<UserOutlined />} onClick={() => { pkgForm.setFieldsValue({ package_id: row.package_id }); setPackageTarget(row); }}>{t("customers.change_package")}</RowActionButton>
        <Popconfirm title={t("customers.reset_password_confirm", { name: row.username || row.email })} onConfirm={async () => { const result = (await apiClient.post<{ password: string }>(`${RESOURCE}/${row.id}/password/reset`)).data; await refresh(); setPassword(result.password); setPasswordOpen(true); }}><RowActionButton icon={<KeyOutlined />}>{t("customers.reset_password")}</RowActionButton></Popconfirm>
        <Popconfirm title={t("customers.reset_2fa_confirm", { name: row.username || row.email })} onConfirm={() => mutate.mutateAsync({ id: row.id, path: "/2fa/reset", method: "post" }).then(() => message.success(t("customers.reset_2fa_success")))}><RowActionButton icon={<SafetyOutlined />}>{t("customers.reset_2fa")}</RowActionButton></Popconfirm>
        {row.suspended_by_reseller ? <Popconfirm title={t("customers.unsuspend_confirm", { name: row.username || row.email })} onConfirm={() => mutate.mutateAsync({ id: row.id, path: "/unsuspend", method: "post" })}><RowActionButton icon={<PoweroffOutlined />}>{t("customers.unsuspend")}</RowActionButton></Popconfirm> : adminSuspended ? <Tooltip title={tooltip}><span><RowActionButton disabled icon={<PoweroffOutlined />}>{t("customers.unsuspend")}</RowActionButton></span></Tooltip> : !row.suspended_with_reseller && <Popconfirm title={t("customers.suspend_confirm", { name: row.username || row.email })} onConfirm={() => mutate.mutateAsync({ id: row.id, path: "/suspend", method: "post" })}><RowActionButton icon={<PoweroffOutlined />}>{t("customers.suspend")}</RowActionButton></Popconfirm>}
        <Tooltip title={adminSuspended ? tooltip : undefined}><span>{adminSuspended ? <RowActionButton danger disabled icon={<DeleteOutlined />}>{t("customers.delete")}</RowActionButton> : <RowDeleteButton confirmTitle={t("customers.delete_confirm", { name: row.username || row.email })} successMessage={t("customers.deleted")} onConfirm={() => mutate.mutateAsync({ id: row.id, path: "", method: "delete" }).then(() => undefined)} />}</span></Tooltip>
        {!row.suspended && <RowActionButton icon={<LoginOutlined />} onClick={async () => { try { await startCustomerImpersonation(row.id); await qc.invalidateQueries(); window.location.assign("/jabali-panel/dashboard"); } catch (err) { const code = (err as { response?: { data?: { error?: string } } }).response?.data?.error; message.error(code ? t(`customers.errors.${code}`) : (err as Error).message || t("customers.action_failed")); } }}>{t("customers.login_as")}</RowActionButton>}
      </Space>;
    } },
  ], [t, editForm, pkgForm, mutate, qc, refresh, status]);
  const [createError, setCreateError] = useState("");
  const create = async (values: Record<string, string>) => {
    const body = { email: values.email, username: values.username || null, password: values.password, name_first: values.name_first || "", name_last: values.name_last || "", package_id: values.package_id };
    try { await apiClient.post(RESOURCE, body); } catch (err) {
      const response = (err as { response?: { data?: { error?: string; detail?: string } }; message?: string }).response?.data;
      const code = response?.error;
      setCreateError(code ? t(`customers.errors.${code}`, { detail: response?.detail || t(`customers.errors.${code}`) }) : (err as Error).message || t("customers.create_error", { detail: "" }));
      return;
    }
    await refresh(); setCreateOpen(false); form.resetFields();
  };
  const randomPassword = () => { const bytes = new Uint32Array(24); crypto.getRandomValues(bytes); const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789!@#$%^&*"; form.setFieldValue("password", Array.from(bytes, (b) => alphabet[b % alphabet.length]).join("")); };
  const packageOptions = (overview.data?.allowed_packages ?? []).map((p) => ({ value: p.id, label: `${p.name} — ${formatQuota(p.disk_quota_mb)} disk, ${formatQuota(p.bandwidth_quota_mb)} bandwidth` }));
  const savePackage = async () => { const v = await pkgForm.validateFields(); await mutate.mutateAsync({ id: packageTarget?.id, method: "put", path: "/package", body: v }); setPackageTarget(null); };
  const saveNames = async () => { const v = await editForm.validateFields(); await mutate.mutateAsync({ id: editTarget?.id, method: "patch", path: "", body: v }); setEditTarget(null); };
  const closePassword = () => { setPassword(null); setPasswordOpen(false); };
  const allocated = overview.data?.allocated;
  const quota = overview.data?.quota;
  const figure = (label: string, current?: number, max?: number) => <Card><Typography.Text type="secondary">{label}</Typography.Text><Typography.Title level={4}>{current ?? 0} / {max === 0 ? "∞" : max ?? "—"}</Typography.Title><Progress percent={max ? Math.min(100, Math.round(((current ?? 0) / max) * 100)) : 0} showInfo={false} /></Card>;
  return <div>
    <Space style={{ width: "100%", justifyContent: "space-between", marginBottom: 16 }}><Typography.Title level={3}>{t("customers.title")}</Typography.Title><Button type="primary" icon={<PlusOutlined />} onClick={() => setCreateOpen(true)}>{t("customers.create")}</Button></Space>
    <CollapsibleAlert storageKey="customers.plan" type="info" message={t("customers.plan.title")} description={t("customers.plan.description")} />
    {overview.isError && <Alert type="error" message={t("customers.load_error")} />}
    <Row gutter={[12, 12]} style={{ margin: "16px 0" }}><Col xs={24} md={8}>{figure(t("customers.plan.accounts"), allocated?.accounts, quota?.max_accounts)}</Col><Col xs={24} md={8}>{figure(t("customers.plan.disk"), allocated?.disk_mb, quota?.max_disk_mb)}</Col><Col xs={24} md={8}>{figure(t("customers.plan.bandwidth"), allocated?.bandwidth_mb, quota?.max_bandwidth_mb)}</Col></Row>
    <Card title={t("customers.plan.allowed_packages")} style={{ marginBottom: 16 }}>{(overview.data?.allowed_packages ?? []).map((p) => <Tag key={p.id}>{p.name}: {formatQuota(p.disk_quota_mb)} / {formatQuota(p.bandwidth_quota_mb)}</Tag>)}</Card>
    <SearchableTableStringQ<Customer> rowKey="id" loading={query.isLoading} dataSource={customers} initialSearch={query.params.q} onSearchChange={(q) => query.setParams({ q, page: 1 })} searchPlaceholder={t("customers.search")} pagination={{ current: query.params.page, pageSize: query.params.pageSize, total: query.total }} scroll={{ x: "max-content" }} columns={columns} />
    <Drawer title={t("customers.create_title")} open={createOpen} onClose={() => setCreateOpen(false)} width={typeof window !== "undefined" && window.innerWidth >= 992 ? 560 : "100%"} destroyOnClose>
      {createError && <Alert type="error" message={createError} showIcon style={{ marginBottom: 12 }} />}
      <Form form={form} layout="vertical" onFinish={create}>
        <Form.Item name="email" label={t("customers.email")} rules={[{ required: true, type: "email" }]}><Input /></Form.Item>
        <Form.Item name="username" label={t("customers.username")} rules={[{ pattern: /^[a-z_][a-z0-9_-]{0,31}$/, message: t("customers.username_invalid") }]}><Input /></Form.Item>
        <Form.Item name="password" label={t("customers.password")} rules={[{ required: true, min: 10 }]}><Input.Password addonAfter={<Button onClick={randomPassword}>{t("customers.generate")}</Button>} /></Form.Item>
        <Button icon={<CopyOutlined />} onClick={() => { const p = form.getFieldValue("password"); if (p) void copy(p); }}>{t("customers.copy_password")}</Button>
        <Form.Item name="name_first" label={t("customers.first_name")}><Input /></Form.Item><Form.Item name="name_last" label={t("customers.last_name")}><Input /></Form.Item>
        <Form.Item name="package_id" label={t("customers.package")} rules={[{ required: true, message: t("customers.package_required") }]}><Select options={packageOptions} /></Form.Item>
        <Button type="primary" htmlType="submit">{t("customers.create")}</Button>
      </Form>
    </Drawer>
    <Drawer title={t("customers.detail_title")} open={!!detail} onClose={() => setDetail(null)} width={typeof window !== "undefined" && window.innerWidth >= 992 ? 560 : "100%"}>
      {detailQ.data && <Space orientation="vertical"><div>{t("customers.username")}: {detailQ.data.username || "—"}</div><div>{t("customers.email")}: {detailQ.data.email}</div><div>{t("customers.name")}: {detailQ.data.name_first} {detailQ.data.name_last}</div><div>{t("customers.package")}: {detailQ.data.package_name || "—"}</div><div>{t("customers.status")}: {status(detailQ.data)}</div><div>{t("customers.created")}: <Timestamp value={detailQ.data.created_at} /></div><div>{t("customers.usage.disk")}: {detailQ.data.usage?.disk_used?.bytes ?? 0} bytes / {detailPackage?.disk_quota_mb ?? 0} MB</div><div>{t("customers.usage.bandwidth")}: {detailQ.data.usage?.current?.bandwidth?.used_mb ?? "—"} / {detailPackage?.bandwidth_quota_mb ?? 0} MB</div></Space>}
    </Drawer>
    <Drawer title={t("customers.change_package")} open={!!packageTarget} onClose={() => setPackageTarget(null)} width={420}><Form form={pkgForm} layout="vertical"><Form.Item name="package_id" label={t("customers.package")} rules={[{ required: true }]}><Select options={packageOptions} /></Form.Item><Button type="primary" onClick={() => void savePackage()}>{t("common.save")}</Button></Form></Drawer>
    <Drawer title={t("customers.edit_names")} open={!!editTarget} onClose={() => setEditTarget(null)} width={420}><Form form={editForm} layout="vertical"><Form.Item name="name_first" label={t("customers.first_name")}><Input /></Form.Item><Form.Item name="name_last" label={t("customers.last_name")}><Input /></Form.Item><Button type="primary" onClick={() => void saveNames()}>{t("common.save")}</Button></Form></Drawer>
    {passwordOpen && <Modal title={t("customers.temporary_password_title")} open onCancel={closePassword} footer={<Button data-testid="close-temp-password" onClick={closePassword}>{t("common.close")}</Button>} destroyOnHidden>{password !== null && <Typography.Paragraph copyable>{password}</Typography.Paragraph>}<Alert type="warning" title={t("customers.password_once")} /></Modal>}
  </div>;
}
