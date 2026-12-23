// UserWorkersPage — the tenant's background workers (GH #2878): long-running
// processes of the account. Mirrors the cron page. The list is the whole set
// (at most 10 per account); systemd state is polled beside it.
import { useMemo, useState } from "react";
import { Alert, Button, Flex, Switch, Table, Tag, Tooltip, Typography } from "antd";
import { useTranslation } from "react-i18next";

import { CollapsibleAlert } from "../../../components/CollapsibleAlert";
import { RowActions } from "../../../components/RowActions";
import { SearchableTableStringQ } from "../../../components/SearchableTable";
import { feedback } from "../../../lib/feedback";
import { DeleteOutlined, EditOutlined, FileTextOutlined, PlusOutlined, SyncOutlined, CpuOutlined } from "@icons";
import {
  useDeleteWorker,
  useRestartWorker,
  useUpdateWorker,
  useWorkers,
  useWorkerStatuses,
  type Worker,
} from "../../../hooks/useWorkers";
import { WorkerDrawer } from "./WorkerDrawer";
import { STATE_COLOR, workerState } from "./workerState";
import { WorkerLogsDrawer } from "./WorkerLogsDrawer";
import { isShellNotAllowed, workerErrorMessage } from "./workerErrors";

const truncate = (s: string): string => (s.length <= 40 ? s : s.substring(0, 40) + "…");

export const UserWorkersPage = () => {
  const { t } = useTranslation();
  const list = useWorkers();
  const statuses = useWorkerStatuses();
  const update = useUpdateWorker();
  const restart = useRestartWorker();
  const remove = useDeleteWorker();
  const [search, setSearch] = useState("");
  const [drawer, setDrawer] = useState<{ open: boolean; worker: Worker | null }>({ open: false, worker: null });
  const [logsFor, setLogsFor] = useState<Worker | null>(null);

  const byId = useMemo(() => new Map((statuses.data ?? []).map((s) => [s.job_id, s])), [statuses.data]);
  const rows = useMemo(() => {
    const q = search.toLowerCase();
    return q
      ? list.items.filter((w) => w.name.toLowerCase().includes(q) || w.argv.join(" ").toLowerCase().includes(q))
      : list.items;
  }, [list.items, search]);

  const run = (p: Promise<unknown>, okKey: string) =>
    p.then(
      () => feedback.message.success(t(okKey)),
      (e: unknown) => feedback.message.error(workerErrorMessage(e, t)),
    );

  const shellBlocked = list.isError && isShellNotAllowed(list.error);
  const failed = list.isError && !shellBlocked;

  return (
    <div>
      <Flex wrap gap="middle" justify="space-between" align="center" style={{ marginBottom: 16 }}>
        <Typography.Title level={3} style={{ margin: 0, wordBreak: "break-word" }}>
          <CpuOutlined /> {t("workers.title")}
        </Typography.Title>
        <Button type="primary" icon={<PlusOutlined />} onClick={() => setDrawer({ open: true, worker: null })}>
          {t("workers.create")}
        </Button>
      </Flex>

      <CollapsibleAlert
        storageKey="user.workers.about"
        type="info"
        showIcon
        style={{ marginBottom: 16 }}
        title={<strong>{t("workers.about_title")}</strong>}
        description={t("workers.about")}
      />
      {shellBlocked && (
        <Alert type="warning" showIcon style={{ marginBottom: 16 }} message={t("workers.errors.shell_not_allowed")} />
      )}
      {failed && <Alert type="error" showIcon style={{ marginBottom: 16 }} message={workerErrorMessage(list.error, t)} />}

      <SearchableTableStringQ<Worker>
        rowKey="id"
        loading={list.isLoading}
        dataSource={rows}
        pagination={false}
        searchPlaceholder={t("workers.search")}
        onSearchChange={setSearch}
        scroll={{ x: "max-content" }}
      >
        <Table.Column<Worker> title={t("workers.col.name")} dataIndex="name" sorter={(a, b) => a.name.localeCompare(b.name)} />
        <Table.Column<Worker>
          title={t("workers.col.command")}
          key="command"
          render={(_, w) => {
            const cmd = w.argv.join(" ");
            return (
              <Tooltip title={cmd}>
                <span style={{ fontFamily: "monospace" }}>{truncate(cmd)}</span>
              </Tooltip>
            );
          }}
        />
        <Table.Column<Worker>
          title={t("workers.col.status")}
          key="status"
          render={(_, w) => {
            const state = workerState(w, byId.get(w.id));
            return <Tag color={STATE_COLOR[state]}>{t(`workers.state.${state}`)}</Tag>;
          }}
        />
        <Table.Column<Worker>
          title={t("workers.col.restarts")}
          key="restarts"
          render={(_, w) => byId.get(w.id)?.n_restarts ?? <Typography.Text type="secondary">—</Typography.Text>}
        />
        <Table.Column<Worker>
          title={t("workers.col.enabled")}
          dataIndex="enabled"
          render={(enabled: boolean, w) => (
            <Switch
              aria-label={t("workers.col.enabled")}
              checked={enabled}
              loading={update.isPending && update.variables?.id === w.id}
              onChange={(next) => void run(update.mutateAsync({ id: w.id, input: { enabled: next } }), "workers.saved")}
            />
          )}
        />
        <Table.Column<Worker>
          title={t("workers.col.last_error")}
          dataIndex="last_error"
          render={(e: string | null) => (e ? <Typography.Text type="warning">{e}</Typography.Text> : null)}
        />
        <Table.Column<Worker>
          title={t("workers.col.actions")}
          key="actions"
          render={(_, w) => (
            <RowActions
              actions={[
                { key: "edit", label: t("workers.action.edit"), icon: <EditOutlined />, onClick: () => setDrawer({ open: true, worker: w }) },
                {
                  key: "restart",
                  label: t("workers.action.restart"),
                  icon: <SyncOutlined />,
                  onClick: () => void run(restart.mutateAsync(w.id), "workers.restarted"),
                },
                { key: "logs", label: t("workers.action.logs"), icon: <FileTextOutlined />, onClick: () => setLogsFor(w) },
                {
                  key: "delete",
                  label: t("workers.action.delete"),
                  icon: <DeleteOutlined />,
                  danger: true,
                  onClick: () => void run(remove.mutateAsync(w.id), "workers.deleted"),
                  confirm: {
                    title: t("workers.delete_title"),
                    description: t("workers.delete_confirm", { name: w.name }),
                    okText: t("workers.action.delete"),
                  },
                },
              ]}
            />
          )}
        />
      </SearchableTableStringQ>

      <WorkerDrawer
        open={drawer.open}
        existing={drawer.worker}
        onClose={() => setDrawer({ open: false, worker: null })}
        onSaved={() => {
          feedback.message.success(t("workers.saved"));
          setDrawer({ open: false, worker: null });
        }}
      />
      <WorkerLogsDrawer worker={logsFor} onClose={() => setLogsFor(null)} />
    </div>
  );
};
