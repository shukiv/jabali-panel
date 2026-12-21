import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Alert, Button, Card, Drawer, Grid, InputNumber, Popconfirm, Select, Space, Table, Tag, Tooltip, Typography } from "antd";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import { apiClient } from "../../../apiClient";
import { useAdminReseller, useAdminResellerMutations } from "../../../hooks/useAdminReseller";
import { quotaLabel } from "../../../hooks/useResellerCustomers";
import { feedback } from "../../../lib/feedback";

type UserChoice = { id: string; username?: string | null; is_admin?: boolean; is_reseller?: boolean; parent_username?: string | null };
type PackageChoice = { id: string; name: string; disk_quota_mb: number; bandwidth_quota_mb: number };

function errorText(error: unknown): string {
  const response = (error as { response?: { data?: { detail?: string; error?: string } } })?.response?.data;
  return response?.detail || response?.error || (error instanceof Error ? error.message : "Request failed");
}

export function AdminResellerCard({ userId }: { userId: string }) {
  const { t } = useTranslation();
  const query = useAdminReseller(userId);
  const actions = useAdminResellerMutations(userId, query.data?.parent?.id ?? userId);
  const screens = Grid.useBreakpoint();
  const [quota, setQuota] = useState<[number | undefined, number | undefined, number | undefined]>([undefined, undefined, undefined]);
  const [packages, setPackages] = useState<string[] | undefined>(undefined);
  const [drawer, setDrawer] = useState(false);
  const [selected, setSelected] = useState<string[]>([]);
  const [results, setResults] = useState<{ id: string; username: string; result: string; ok: boolean }[]>([]);
  const [loadError, setLoadError] = useState("");
  const [choices, setChoices] = useState<UserChoice[]>([]);
  const packagesQ = useQuery({
    queryKey: ["admin-reseller-package-options"],
    queryFn: async () => (await apiClient.get<{ data: PackageChoice[] }>("/packages", { params: { page_size: 200 } })).data.data ?? [],
  });
  const packageChoices = packagesQ.data ?? [];

  const loadChoices = async () => {
    try {
      const first = await apiClient.get<{ data: UserChoice[]; total: number }>("/users", { params: { page: 1, page_size: 200 } });
      const pages = Math.ceil((first.data.total ?? first.data.data.length) / 200);
      const remaining = await Promise.all(Array.from({ length: Math.max(0, pages - 1) }, (_, index) => apiClient.get<{ data: UserChoice[] }>("/users", { params: { page: index + 2, page_size: 200 } })));
      setChoices([...first.data.data, ...remaining.flatMap((page) => page.data.data ?? [])]);
      setLoadError("");
    } catch (error) { setLoadError(errorText(error)); }
  };
  const eligible = useMemo(() => choices.filter((u) => !u.is_admin && !u.is_reseller && !u.parent_username), [choices]);
  const notifyError = (error: unknown) => feedback.message.error(errorText(error));
  const doAttach = async () => {
    const rows: typeof results = [];
    for (const id of selected) {
      const user = eligible.find((u) => u.id === id);
      try { await actions.attach.mutateAsync(id); rows.push({ id, username: user?.username || id, result: "Attached", ok: true }); }
      catch (error) { rows.push({ id, username: user?.username || id, result: errorText(error), ok: false }); }
    }
    setResults(rows);
    setSelected([]);
  };
  const detachButton = (id: string) => <Popconfirm title={t("adminuseroverview.reseller.detach_confirm")} onConfirm={() => actions.detach.mutate(id, { onError: notifyError })}><Button danger size="small">{t("adminuseroverview.reseller.detach")}</Button></Popconfirm>;

  if (query.isLoading) return <Card size="small" title={t("adminuseroverview.reseller.title")}>Loading…</Card>;
  if (query.isError || !query.data) return <Card size="small" title={t("adminuseroverview.reseller.title")}><Alert type="error" message={errorText(query.error)} /></Card>;
  const state = query.data;
  return <Card size="small" title={t("adminuseroverview.reseller.title")}>
    {state.parent ? <Space><Typography.Text>{t("adminuseroverview.reseller.customer_of")} </Typography.Text><Link to={`/jabali-admin/users/${state.parent.id}`}>{state.parent.username || state.parent.id}</Link>{detachButton(userId)}</Space> : !state.is_reseller ? <Popconfirm title={t("adminuseroverview.reseller.make_confirm")} onConfirm={() => actions.make.mutate(undefined, { onError: notifyError })}><Button loading={actions.make.isPending}>{t("adminuseroverview.reseller.make")}</Button></Popconfirm> : <Space orientation="vertical" style={{ width: "100%" }} size="large">
      <Space wrap align="end">{(["max_accounts", "max_disk_mb", "max_bandwidth_mb"] as const).map((key, i) => { const labels = ["Accounts", "Disk (MB)", "Bandwidth (MB)"]; const used = [state.allocated.accounts, state.allocated.disk_mb, state.allocated.bandwidth_mb][i]; const maximum = [state.quota.max_accounts, state.quota.max_disk_mb, state.quota.max_bandwidth_mb][i]; return <Space key={key} orientation="vertical"><Typography.Text>{labels[i]}</Typography.Text><InputNumber min={0} value={quota[i] ?? state.quota[key]} onChange={(v) => setQuota((old) => { const n: [number | undefined,number | undefined,number | undefined] = [...old]; n[i] = v ?? 0; return n; })} /><Typography.Text type="secondary">{used} of {maximum} used</Typography.Text></Space>; })}<Button onClick={() => actions.quota.mutate({ max_accounts: quota[0] ?? state.quota.max_accounts, max_disk_mb: quota[1] ?? state.quota.max_disk_mb, max_bandwidth_mb: quota[2] ?? state.quota.max_bandwidth_mb }, { onError: notifyError })}>{t("adminuseroverview.reseller.save")}</Button></Space>
      <Space orientation="vertical" style={{ width: "100%" }}><Typography.Text strong>{t("adminuseroverview.reseller.allowed_packages")}</Typography.Text><Select mode="multiple" style={{ width: "100%" }} value={packages ?? state.allowed_packages.map((p) => p.id)} onChange={setPackages} options={packageChoices.map((p) => { const unlimited = p.disk_quota_mb === 0 || p.bandwidth_quota_mb === 0; return { value: p.id, label: unlimited ? <Tooltip title={t("adminuseroverview.reseller.unlimited_disabled")}><span>{p.name}</span></Tooltip> : p.name, disabled: unlimited }; })} /><Button onClick={() => actions.packages.mutate(packages ?? state.allowed_packages.map((p) => p.id), { onError: notifyError })}>{t("adminuseroverview.reseller.save")}</Button></Space>
      <Space orientation="vertical" style={{ width: "100%" }}><Typography.Text strong>{t("adminuseroverview.reseller.own_packages.title")}</Typography.Text><Table rowKey="id" size="small" dataSource={state.own_packages ?? []} pagination={false} scroll={{ x: "max-content" }} locale={{ emptyText: t("adminuseroverview.reseller.own_packages.empty") }}><Table.Column title={t("adminuseroverview.reseller.own_packages.name")} dataIndex="name" /><Table.Column title={t("adminuseroverview.reseller.own_packages.base")} dataIndex="base_package_name" /><Table.Column title={t("adminuseroverview.reseller.own_packages.disk")} dataIndex="disk_quota_mb" render={quotaLabel} /><Table.Column title={t("adminuseroverview.reseller.own_packages.bandwidth")} dataIndex="bandwidth_quota_mb" render={quotaLabel} /><Table.Column title={t("adminuseroverview.reseller.own_packages.customers")} dataIndex="customers" /></Table></Space>
      <Space><Button onClick={() => { setDrawer(true); void loadChoices(); }}>{t("adminuseroverview.reseller.attach_accounts")}</Button><Tooltip title={state.customers.length ? t("adminuseroverview.reseller.has_customers") : ""}><span><Popconfirm disabled={state.customers.length > 0} title={t("adminuseroverview.reseller.unmake_confirm")} onConfirm={() => actions.unmake.mutate(undefined, { onError: notifyError })}><Button danger disabled={state.customers.length > 0} loading={actions.unmake.isPending}>{t("adminuseroverview.reseller.unmake")}</Button></Popconfirm></span></Tooltip></Space>
      <Table rowKey="id" dataSource={state.customers} pagination={false} scroll={{ x: "max-content" }}><Table.Column title={t("users.col.username")} dataIndex="username" render={(value: string | null, row: (typeof state.customers)[number]) => <Link to={`/jabali-admin/users/${row.id}`}>{value || row.id}</Link>} /><Table.Column title={t("users.col.package")} dataIndex="package_name" render={(v: string | null) => v || "—"} /><Table.Column title={t("users.col.status")} render={(_, row: (typeof state.customers)[number]) => row.suspended ? <Tag color="red">Suspended</Tag> : <Tag color="green">Active</Tag>} /><Table.Column title="" render={(_, row: (typeof state.customers)[number]) => detachButton(row.id)} /></Table>
      <Drawer title={t("adminuseroverview.reseller.attach_accounts")} width={screens.lg ? 520 : "100%"} destroyOnClose open={drawer} onClose={() => setDrawer(false)} styles={{ body: { width: "100%" } }}><Space orientation="vertical" style={{ width: "100%" }}><Select mode="multiple" showSearch optionFilterProp="label" style={{ width: "100%" }} value={selected} onChange={setSelected} options={eligible.map((u) => ({ value: u.id, label: u.username || u.id }))} /><Button type="primary" disabled={!selected.length} loading={actions.attach.isPending} onClick={() => void doAttach()}>{t("adminuseroverview.reseller.attach")}</Button>{loadError && <Alert type="error" message={loadError} />}{results.map((r) => <Alert key={r.id} type={r.ok ? "success" : "error"} message={`${r.username}: ${r.result}`} />)}</Space></Drawer>
    </Space>}
  </Card>;
}
