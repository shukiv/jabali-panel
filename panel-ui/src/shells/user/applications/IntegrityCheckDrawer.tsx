// IntegrityCheckDrawer: compares a WordPress site's core and plugin files with
// the checksums WordPress.org publishes for the installed versions
// (GET/POST /applications/:id/integrity-check). Read-only. The check runs in
// the background; the drawer polls while it runs.
import { Alert, App, Button, Descriptions, Drawer, Empty, Grid, Space, Table, Tag, Typography } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { apiClient } from "../../../apiClient";
import { extractApiError } from "../../../apiErrors";
import { CollapsibleAlert } from "../../../components/CollapsibleAlert";
import { Timestamp } from "../../../components/Timestamp";

type Finding = { path: string; issue: string };
type PluginResult = {
  slug: string;
  version?: string;
  source?: string;
  status: string;
  reason?: string;
  checked: number;
  findings?: Finding[];
};
type IntegrityResult = {
  version: string;
  locale?: string;
  core_status: string;
  core_locale_fallback?: boolean;
  core_checked: number;
  core: Finding[];
  plugins: PluginResult[];
  mu_plugins: string[] | null;
  drop_ins: string[] | null;
  plugin_files: string[] | null;
  themes: string[] | null;
  truncated?: boolean;
};
type IntegrityRun = {
  id: string;
  state: "running" | "done" | "failed";
  error?: string;
  started_at?: string;
  finished_at?: string;
  result?: IntegrityResult;
};

const issueText: Record<string, string> = {
  modified: "Changed",
  missing: "Missing",
  unexpected: "Not part of WordPress",
  not_regular: "Not a regular file",
  too_large: "Too large to check",
};

const reasonText: Record<string, string> = {
  not_on_wordpress_org:
    "WordPress.org has no checksums for this plugin and version: a paid or custom plugin, or an edited version number",
  no_version: "No version in the plugin header",
  lookup_failed: "WordPress.org did not answer",
  no_reference_copy: "No reference copy on this server",
  too_many_files: "Too many files to check",
};

const startErrorText: Record<string, string> = {
  integrity_check_running: "A check of this site is already running.",
  integrity_check_account_busy: "Another of your sites is being checked. Try again when it is done.",
};

// File names come from the site's disk: show control and format characters
// as escapes, so a right-to-left override can't make "gpj.php" read "php.jpg".
export const visibleName = (s: string) =>
  s.replace(/\p{C}/gu, (c) => `\\u${c.codePointAt(0)!.toString(16).padStart(4, "0")}`);

function StatusTag({ status }: { status: string }) {
  if (status === "ok") return <Tag color="green">Matches WordPress.org</Tag>;
  if (status === "changed") return <Tag color="red">Files differ</Tag>;
  return <Tag>Not verified</Tag>;
}

function FindingsTable({ findings }: { findings: Finding[] }) {
  return (
    <Table<Finding>
      size="small"
      rowKey={(f) => f.issue + f.path}
      dataSource={findings}
      pagination={findings.length > 20 ? { pageSize: 20 } : false}
      scroll={{ x: "max-content" }}
      columns={[
        {
          title: "Issue",
          dataIndex: "issue",
          render: (v: string) => <Tag color={v === "missing" ? "default" : "red"}>{issueText[v] ?? v}</Tag>,
        },
        {
          title: "File",
          dataIndex: "path",
          render: (v: string) => <Typography.Text code>{visibleName(v)}</Typography.Text>,
        },
      ]}
    />
  );
}

function Report({ r }: { r: IntegrityResult }) {
  const changedPlugins = r.plugins.filter((p) => p.status === "changed").length;
  const okPlugins = r.plugins.filter((p) => p.status === "ok").length;
  const unverified = r.plugins.length - okPlugins - changedPlugins;
  const anyChanged = r.core_status === "changed" || changedPlugins > 0;
  const notCovered = [
    { label: "mu-plugins", items: r.mu_plugins ?? [] },
    { label: "Drop-ins", items: r.drop_ins ?? [] },
    { label: "Plugin files outside a folder", items: r.plugin_files ?? [] },
    { label: "Themes", items: r.themes ?? [] },
  ].filter((l) => l.items.length > 0);
  const locale = r.locale || "en_US";

  return (
    <Space direction="vertical" size="middle" style={{ width: "100%" }}>
      {anyChanged ? (
        <Alert
          type="warning"
          showIcon
          message="Some files differ from WordPress.org"
          description="A changed or unexpected file can be malware. Review the files below before you trust the site."
        />
      ) : r.core_status === "ok" ? (
        <Alert
          type={unverified > 0 ? "info" : "success"}
          showIcon
          message={`WordPress and ${okPlugins} plugin${okPlugins === 1 ? "" : "s"} match WordPress.org`}
          description={
            unverified > 0
              ? `${unverified} plugin${unverified === 1 ? "" : "s"} could not be verified. Make sure you know where ${unverified === 1 ? "it" : "they"} came from.`
              : undefined
          }
        />
      ) : null}
      {r.truncated && <Alert type="warning" showIcon message="The list of findings was cut short" />}

      <Descriptions size="small" column={1} bordered>
        <Descriptions.Item label="WordPress">
          {visibleName(r.version || "unknown")} ({visibleName(locale)}
          {r.core_locale_fallback ? ", compared with en_US" : ""})
        </Descriptions.Item>
        <Descriptions.Item label="Core files">
          <Space>
            <StatusTag status={r.core_status} />
            {r.core_status !== "unverified"
              ? `${r.core_checked} files checked`
              : "WordPress.org has no checksums for this version"}
          </Space>
        </Descriptions.Item>
      </Descriptions>
      {r.core_locale_fallback && (
        <Typography.Paragraph type="secondary" style={{ margin: 0 }}>
          WordPress.org has no checksums for this language, so the English ones are used. A translated
          wp-config-sample.php or readme.html shows as changed.
        </Typography.Paragraph>
      )}
      {r.core.length > 0 && <FindingsTable findings={r.core} />}

      <Typography.Title level={5} style={{ margin: 0 }}>
        Plugins
      </Typography.Title>
      <Table<PluginResult>
        size="small"
        rowKey="slug"
        dataSource={r.plugins}
        pagination={false}
        scroll={{ x: "max-content" }}
        locale={{ emptyText: "No plugins" }}
        expandable={{
          rowExpandable: (p) => (p.findings?.length ?? 0) > 0,
          expandedRowRender: (p) => <FindingsTable findings={p.findings ?? []} />,
        }}
        columns={[
          {
            title: "Plugin",
            dataIndex: "slug",
            render: (_, p) => (
              <span>
                {visibleName(p.slug)} {p.version ? <Typography.Text type="secondary">{visibleName(p.version)}</Typography.Text> : null}
              </span>
            ),
          },
          { title: "Status", dataIndex: "status", render: (v: string) => <StatusTag status={v} /> },
          {
            title: "Details",
            key: "details",
            render: (_, p) =>
              p.reason
                ? (reasonText[p.reason] ?? p.reason)
                : `${p.checked} files checked${p.findings?.length ? `, ${p.findings.length} differ` : ""}`,
          },
        ]}
      />

      {notCovered.length > 0 && (
        <>
          <Typography.Title level={5} style={{ margin: 0 }}>
            Not covered by checksums
          </Typography.Title>
          <Typography.Paragraph type="secondary" style={{ margin: 0 }}>
            WordPress.org publishes no checksums for these. Check that you know each one.
          </Typography.Paragraph>
          <Descriptions size="small" column={1} bordered>
            {notCovered.map((l) => (
              <Descriptions.Item key={l.label} label={l.label}>
                {l.items.map(visibleName).join(", ")}
              </Descriptions.Item>
            ))}
          </Descriptions>
        </>
      )}
    </Space>
  );
}

export function IntegrityCheckDrawer({
  install,
  onClose,
}: {
  install: { id: string; domain_name?: string; subdirectory?: string } | null;
  onClose: () => void;
}) {
  const { message } = App.useApp();
  const screens = Grid.useBreakpoint();
  const queryClient = useQueryClient();
  const queryKey = ["applications", install?.id, "integrity-check"];

  const runQuery = useQuery({
    queryKey,
    queryFn: async () =>
      (await apiClient.get<{ run: IntegrityRun | null }>(`/applications/${install!.id}/integrity-check`)).data,
    enabled: !!install,
    refetchInterval: (q) => (q.state.data?.run?.state === "running" ? 3000 : false),
  });
  const start = useMutation({
    mutationFn: async () => (await apiClient.post(`/applications/${install!.id}/integrity-check`)).data,
    onSuccess: () => queryClient.invalidateQueries({ queryKey }),
    onError: (err) => {
      const code = extractApiError(err, "Could not start the check");
      message.error(startErrorText[code] ?? code);
    },
  });

  const run = runQuery.data?.run ?? null;
  const running = run?.state === "running";
  const site = install ? `${install.domain_name ?? ""}${install.subdirectory ? `/${install.subdirectory}` : ""}` : "";

  return (
    <Drawer
      title={`Check files${site ? `: ${site}` : ""}`}
      open={!!install}
      onClose={onClose}
      width={screens.lg !== false ? 800 : undefined}
      placement="right"
      destroyOnClose
    >
      <Space direction="vertical" size="middle" style={{ width: "100%" }}>
        <CollapsibleAlert
          storageKey="applications.integrity-check.about"
          type="info"
          showIcon
          message="What this check does"
          description="It compares the site's WordPress files and its plugins from WordPress.org with the official checksums for the installed versions. Nothing on the site is changed, and none of the site's code is run."
        />
        <Space wrap>
          <Button type="primary" loading={start.isPending || running} onClick={() => start.mutate()}>
            {running ? "Checking…" : "Run check"}
          </Button>
          {run?.finished_at && (
            <Typography.Text type="secondary">
              Last check: <Timestamp value={run.finished_at} />
            </Typography.Text>
          )}
        </Space>

        {runQuery.isError && <Alert type="error" showIcon message={extractApiError(runQuery.error, "Could not load the check")} />}
        {!runQuery.isLoading && !run && !runQuery.isError && <Empty description="No check has run yet" />}
        {running && (
          <Alert
            type="info"
            showIcon
            message="Checking the files"
            description={run?.started_at ? <>Started <Timestamp value={run.started_at} />. This takes up to a few minutes.</> : undefined}
          />
        )}
        {run?.state === "failed" && <Alert type="error" showIcon message="The check failed" description={run.error} />}
        {run?.state === "done" && run.result && <Report r={run.result} />}
      </Space>
    </Drawer>
  );
}
