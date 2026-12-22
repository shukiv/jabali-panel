import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useMutation } from "@tanstack/react-query";
import { Alert, Button, Checkbox, Drawer, Grid, Popconfirm, Radio, Space, Table, Typography } from "antd";

import { apiClient } from "../../../apiClient";
import { extractApiError } from "../../../apiErrors";
import { CollapsibleAlert } from "../../../components/CollapsibleAlert";
import type { ApplicationInstall } from "../../../components/applications/applicationInventory";

type Item = {
  id: string;
  kind: "post" | "option" | "site_url" | "mu_plugin";
  action: "fix" | "manual";
  host: string;
  reason: string;
  old_excerpt: string;
  new_excerpt: string;
};
type Plan = { plan_id: string; items: Item[] | null; truncated: boolean };
type Mode = "hosts" | "items" | "address";
type Selection = { hosts: string[] } | { items: string[] } | { all_fixes: true };
type Change<T> = {
  result: T & { skipped: string[] | null; skip_reasons: Record<string, string> | null };
  cache_steps: { step: "object_cache" | "page_cache" | "caches"; ok: boolean; detail: string }[];
};
type Apply = Change<{ run_id: string; applied: string[] }>;
type Undo = Change<{ restored: string[] }>;

const wrap = { overflowWrap: "anywhere", whiteSpace: "pre-wrap" } as const;
const cell = (text: string) => <div dir="auto" style={{ ...wrap, maxWidth: 230 }}>{text}</div>;

function ChangeReport({ change }: { change: Apply | Undo }) {
  const { t } = useTranslation();
  const { result, cache_steps } = change;
  const done = ("applied" in result ? result.applied : result.restored) ?? [];
  const skipped = result.skipped ?? [];
  return (
    <Space orientation="vertical" style={{ width: "100%", ...wrap }}>
      <Typography.Text strong>
        {t("applied" in result ? "dbClean.applied" : "dbClean.restored", { total: done.length })}
      </Typography.Text>
      {done.map((id) => <bdi key={id}>{id}</bdi>)}
      <Typography.Text strong>{t("dbClean.skipped", { total: skipped.length })}</Typography.Text>
      {skipped.map((id) => <div key={id}><bdi>{id}</bdi> — <bdi>{result.skip_reasons?.[id]}</bdi></div>)}
      {cache_steps.map(({ step, ok, detail }) => (
        <Alert key={step} showIcon type={ok ? "success" : "warning"} title={t(`dbClean.${step}`)} description={detail} />
      ))}
    </Space>
  );
}

function PlanReview({ plan, pending, onApply }: {
  plan: Plan;
  pending: boolean;
  onApply: (selection: Selection) => void;
}) {
  const { t } = useTranslation();
  const rows = plan.items ?? [];
  const counts = new Map<string, number>();
  for (const row of rows) {
    if (row.action === "fix" && row.host && (row.kind === "post" || row.kind === "option")) {
      counts.set(row.host, (counts.get(row.host) ?? 0) + 1);
    }
  }
  const hasAddress = rows.some((row) => row.action === "fix" && row.kind === "site_url");
  const [mode, setMode] = useState<Mode>(counts.size ? "hosts" : hasAddress ? "address" : "items");
  const [hosts, setHosts] = useState<string[]>([]);
  const [items, setItems] = useState<string[]>([]);
  const selection: Selection | null = mode === "hosts" ? (hosts.length ? { hosts } : null)
    : mode === "items" ? (items.length ? { items } : null)
    : { all_fixes: true };

  if (!rows.length) return <Typography.Text>{t("dbClean.empty")}</Typography.Text>;
  return (
    <Space orientation="vertical" size="middle" style={{ width: "100%" }}>
      {plan.truncated && <Alert type="warning" showIcon title={t("dbClean.truncated")} />}
      <CollapsibleAlert storageKey="applications.db-clean.review" defaultOpen type="warning" showIcon
        title={t("dbClean.review")} description={t("dbClean.reviewBody")} />
      <Radio.Group value={mode} onChange={(e) => setMode(e.target.value)} disabled={pending}>
        <Space wrap>
          <Radio value="hosts" disabled={!counts.size}>{t("dbClean.hosts")}</Radio>
          <Radio value="items">{t("dbClean.items")}</Radio>
          <Radio value="address" disabled={!hasAddress}>{t("dbClean.address")}</Radio>
        </Space>
      </Radio.Group>
      {counts.size > 0 && (
        <Checkbox.Group<string> disabled={pending || mode !== "hosts"} value={hosts} onChange={setHosts}>
          <Space wrap>
            {Array.from(counts, ([host, count]) => (
              <Checkbox key={host} value={host}><bdi style={wrap}>{host}</bdi> ({count})</Checkbox>
            ))}
          </Space>
        </Checkbox.Group>
      )}
      <Table<Item>
        size="small"
        rowKey="id"
        dataSource={rows}
        pagination={rows.length > 20 ? { pageSize: 20, showSizeChanger: false } : false}
        scroll={{ x: "max-content" }}
        rowSelection={mode === "items" ? {
          selectedRowKeys: items,
          onChange: (keys) => setItems(keys.map(String)),
          getCheckboxProps: (row) => ({ disabled: pending || row.action !== "fix", "aria-label": row.id }),
        } : undefined}
      >
        <Table.Column title={t("dbClean.id")} dataIndex="id" render={cell} />
        <Table.Column title={t("dbClean.kind")} dataIndex="kind" render={(kind: Item["kind"]) => t(`dbClean.${kind}`)} />
        <Table.Column title={t("dbClean.action")} dataIndex="action" render={(action: Item["action"]) => t(`dbClean.${action}`)} />
        <Table.Column title={t("dbClean.host")} dataIndex="host" render={cell} />
        <Table.Column title={t("dbClean.reason")} dataIndex="reason" render={cell} />
        <Table.Column title={t("dbClean.old")} dataIndex="old_excerpt" render={cell} />
        <Table.Column title={t("dbClean.new")} dataIndex="new_excerpt" render={cell} />
      </Table>
      <Popconfirm
        title={t("dbClean.confirmTitle")}
        description={t(`dbClean.${mode}`)}
        okText={t("dbClean.confirm")}
        cancelText={t("dbClean.cancel")}
        disabled={!selection || pending}
        onConfirm={() => { if (selection) onApply(selection); }}
      >
        <Button type="primary" disabled={!selection} loading={pending}>{t("dbClean.apply")}</Button>
      </Popconfirm>
    </Space>
  );
}

type Props = {
  install: Pick<ApplicationInstall, "id" | "domain_name" | "subdirectory">;
  onClose: () => void;
};

// Mounted for one install at a time so selections and undo handles never
// follow the administrator to another site.
export function DatabaseCleanupDrawer({ install, onClose }: Props) {
  const { t } = useTranslation();
  const screens = Grid.useBreakpoint();
  const base = `/applications/${install.id}/db-clean`;
  // The server allows 140 seconds. The client's default is only 60 seconds.
  const post = async <T,>(step: string, body: object) =>
    (await apiClient.post<T>(`${base}/${step}`, body, { timeout: 150_000 })).data;
  const plan = useMutation({ mutationFn: () => post<Plan>("plan", {}) });
  const apply = useMutation({
    mutationFn: (body: Selection & { plan_id: string }) => post<Apply>("apply", body),
  });
  const undo = useMutation({ mutationFn: (run_id: string) => post<Undo>("undo", { run_id }) });
  const busy = plan.isPending || apply.isPending || undo.isPending;
  const run = apply.data?.result.run_id;
  const error = undo.error ?? apply.error ?? plan.error;
  const detail = error && extractApiError(error, t("dbClean.failed"));
  const site = install.domain_name + (install.subdirectory ? "/" + install.subdirectory : "");

  return (
    <Drawer open title={<> {t("dbClean.title")} — <bdi>{site}</bdi></>} onClose={onClose}
      width={screens.lg !== false ? 800 : undefined} placement="right" destroyOnHidden>
      <Space orientation="vertical" size="middle" style={{ width: "100%" }}>
        <Typography.Text>{t("dbClean.expires")}</Typography.Text>
        <Button loading={plan.isPending} disabled={busy} onClick={() => {
          apply.reset();
          undo.reset();
          plan.mutate();
        }}>{t("dbClean.create")}</Button>
        {detail && (
          <Alert type="error" showIcon title={t("dbClean.failed")} description={
            detail === "db_clean_timeout" ? t("dbClean.timeout") :
              <Typography.Text copyable style={wrap}>{detail}</Typography.Text>
          } />
        )}
        {plan.data && !apply.data && (
          <PlanReview plan={plan.data} pending={apply.isPending}
            onApply={(selection) => apply.mutate({ plan_id: plan.data.plan_id, ...selection })} />
        )}
        {apply.data && (
          <>
            {run && (
              <Space wrap>
                <Typography.Text strong>{t("dbClean.run")}</Typography.Text>
                <Typography.Text code copyable>{run}</Typography.Text>
                {!undo.data && (
                  <Button loading={undo.isPending} onClick={() => undo.mutate(run)}>{t("dbClean.undo")}</Button>
                )}
              </Space>
            )}
            <ChangeReport change={apply.data} />
          </>
        )}
        {undo.data && <ChangeReport change={undo.data} />}
        <Typography.Paragraph type="secondary" style={wrap}>
          {t("dbClean.older")} <code dir="ltr">jabali app db-clean undo {install.id} &lt;run-id&gt;</code>
        </Typography.Paragraph>
      </Space>
    </Drawer>
  );
}
