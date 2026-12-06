// NodeVersionsCard — the Node.js majors apps can run on (ADR-0182). 22 is the
// server's own; the admin adds 24 or 26, which the server downloads from
// nodejs.org, checks and keeps on their latest release. An install or update
// runs in the background on the server, so the card polls the list while one
// runs.
import { useState } from "react";
import { Alert, Button, Card, Popconfirm, Space, Table, Tag, Tooltip, Typography } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { apiClient } from "../../../apiClient";
import { feedback } from "../../../lib/feedback"; // GH #970: themed toasts

export interface AdminNodeVersion {
  major: string;
  system?: boolean;
  installed: boolean;
  version?: string;
  last_error?: string;
  last_error_at?: string;
  apps: number;
}

interface AdminNodeVersions {
  data: AdminNodeVersion[];
  arch?: string;
  op_state?: string;
  op_result?: string;
}

const KEY = ["admin", "node-versions"];

// nodeOpRunning: the install or update unit is running.
export function nodeOpRunning(state?: string): boolean {
  return state === "active" || state === "activating" || state === "deactivating";
}

// nodeOpFailed: the last install or update the admin started failed.
export function nodeOpFailed(state?: string, result?: string): boolean {
  return state === "failed" || (!!result && result !== "success" && !nodeOpRunning(state));
}

// apiReason is the server's reason for a refused request.
export function apiReason(err: unknown): string {
  const e = err as { response?: { data?: { error?: string; detail?: string } }; message?: string } | undefined;
  return (e?.response?.data?.detail || e?.response?.data?.error || e?.message || "").trim();
}

// The list may still say inactive for a moment after a start: keep polling
// that long.
const START_GRACE_MS = 15_000;

export function NodeVersionsCard() {
  const qc = useQueryClient();
  const [startedAt, setStartedAt] = useState(0);

  const list = useQuery({
    queryKey: KEY,
    queryFn: async () => (await apiClient.get<AdminNodeVersions>("/admin/node-versions")).data,
    refetchInterval: (q) =>
      nodeOpRunning(q.state.data?.op_state) || Date.now() - startedAt < START_GRACE_MS ? 3000 : false,
  });
  const running = nodeOpRunning(list.data?.op_state);

  const onStarted = (what: string) => {
    setStartedAt(Date.now());
    feedback.message.info(`${what} started. It takes a minute or two.`);
    void qc.invalidateQueries({ queryKey: KEY });
  };
  const install = useMutation({
    mutationFn: async (major: string) => apiClient.post("/admin/node-versions", { major }),
    onSuccess: (_, major) => onStarted(`Node.js ${major} install`),
    onError: (e) => feedback.message.error(`Install failed: ${apiReason(e) || "unknown error"}`),
  });
  const update = useMutation({
    mutationFn: async () => apiClient.post("/admin/node-versions/update"),
    onSuccess: () => onStarted("Node.js update"),
    onError: (e) => feedback.message.error(`Update failed: ${apiReason(e) || "unknown error"}`),
  });
  const remove = useMutation({
    mutationFn: async (major: string) => apiClient.delete(`/admin/node-versions/${major}`),
    onSuccess: (_, major) => {
      feedback.message.success(`Node.js ${major} removed`);
      void qc.invalidateQueries({ queryKey: KEY });
    },
    onError: (e) => feedback.message.error(`Remove failed: ${apiReason(e) || "unknown error"}`),
  });

  const added = (list.data?.data ?? []).some((m) => !m.system && m.installed);

  return (
    <Card title="Node.js Versions">
      <Space orientation="vertical" style={{ width: "100%" }} size="middle">
        <Typography.Paragraph type="secondary" style={{ marginBottom: 0 }}>
          Node.js 22 is the server&apos;s own. Add 24 or 26 so apps can run on
          them. An added version is downloaded from nodejs.org and its
          signature is checked. It is updated to its latest release every day,
          and the apps on it restart when it changes.
        </Typography.Paragraph>
        {list.isError && (
          <Alert type="error" showIcon message={`Could not load the Node.js versions: ${apiReason(list.error) || "unknown error"}`} />
        )}
        {running && (
          <Alert type="info" showIcon message="A Node.js install or update is running." />
        )}
        {!running && nodeOpFailed(list.data?.op_state, list.data?.op_result) && (
          <Alert type="error" showIcon message="The last install or update failed. The version's row shows why." />
        )}
        <Table<AdminNodeVersion>
          rowKey="major"
          size="small"
          pagination={false}
          loading={list.isLoading}
          dataSource={list.data?.data ?? []}
        >
          <Table.Column<AdminNodeVersion>
            title="Node.js"
            render={(_, m) => (
              <Space>
                <span>{m.major}</span>
                {m.system ? <Tag>System</Tag> : null}
              </Space>
            )}
          />
          <Table.Column<AdminNodeVersion>
            title="Installed"
            render={(_, m) =>
              m.installed ? (
                m.version ? <Typography.Text code>{m.version}</Typography.Text> : <Tag color="green">Yes</Tag>
              ) : (
                <Typography.Text type="secondary">Not installed</Typography.Text>
              )
            }
          />
          <Table.Column<AdminNodeVersion> title="Apps" dataIndex="apps" />
          <Table.Column<AdminNodeVersion>
            title="Last error"
            render={(_, m) =>
              m.last_error ? (
                <Tooltip title={m.last_error_at ? `${m.last_error} (${m.last_error_at})` : m.last_error}>
                  <Typography.Text type="danger" ellipsis style={{ maxWidth: 260 }}>
                    {m.last_error}
                  </Typography.Text>
                </Tooltip>
              ) : null
            }
          />
          <Table.Column<AdminNodeVersion>
            title=""
            render={(_, m) => {
              if (m.system) return null;
              if (!m.installed) {
                return (
                  <Button
                    size="small"
                    disabled={running}
                    loading={install.isPending && install.variables === m.major}
                    onClick={() => install.mutate(m.major)}
                  >
                    Install
                  </Button>
                );
              }
              const inUse = m.apps > 0;
              return (
                <Tooltip title={inUse ? "Move its apps to another version first" : undefined}>
                  <Popconfirm
                    title={`Remove Node.js ${m.major}?`}
                    okText="Remove"
                    okButtonProps={{ danger: true }}
                    disabled={inUse || running}
                    onConfirm={() => remove.mutate(m.major)}
                  >
                    <Button size="small" danger disabled={inUse || running} loading={remove.isPending && remove.variables === m.major}>
                      Remove
                    </Button>
                  </Popconfirm>
                </Tooltip>
              );
            }}
          />
        </Table>
        <Button disabled={!added || running} loading={update.isPending} onClick={() => update.mutate()}>
          Update now
        </Button>
      </Space>
    </Card>
  );
}
