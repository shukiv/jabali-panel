// AdminSecuritySnuffleupagus — Security tab card for M41 Snuffleupagus.
// Wave D — full surface: mode toggle, php-version load matrix, recent
// incidents table, per-rule kill switch.
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Alert, Descriptions, Drawer, Button, Card, Input, Modal, Popconfirm, Radio, Space, Switch, Table, Tag, Tooltip, Typography } from "antd";
import { feedback } from "../../../lib/feedback"; // GH #970: themed toasts

import {
  type SnuffleupagusIncident,
  type SnuffleupagusMode,
  type SnuffleupagusRule,
  useClearSnuffleupagusIncidents,
  useSetSnuffleupagusMode,
  useSnuffleupagusIncidents,
  useSnuffleupagusRules,
  useSnuffleupagusStatus,
  useToggleSnuffleupagusRule,
} from "../../../hooks/useSecuritySnuffleupagus";
import { Timestamp } from "../../../components/Timestamp";

const { Text, Paragraph } = Typography;

const MODE_COLOR: Record<SnuffleupagusMode, string> = {
  off: "default",
  simulation: "warning",
  enforce: "success",
};

const ACTION_COLOR: Record<string, string> = {
  block: "error",
  simulated_block: "warning",
  log: "default",
};

const INCIDENT_PAGE_SIZE = 50;

function isTrialRule(rule: SnuffleupagusRule) {
  return rule.source_file.startsWith("pending/");
}

function isTrialIncident(name: string) {
  return name.startsWith("trial:");
}

function incidentRuleKey(name: string) {
  return isTrialIncident(name) ? name.split(" ", 1)[0] : name;
}

function incidentMatchesRule(name: string, rule: SnuffleupagusRule) {
  if (isTrialRule(rule)) {
    return isTrialIncident(name) && incidentRuleKey(name) === incidentRuleKey(rule.name);
  }
  return name === rule.name;
}

export function AdminSecuritySnuffleupagus() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const status = useSnuffleupagusStatus();
  // GH #2262: the server pages the incidents. The table used to get one page
  // of rows with the full total, so every page showed the same 50.
  const [incidentPage, setIncidentPage] = useState(1);
  const incidents = useSnuffleupagusIncidents({ limit: INCIDENT_PAGE_SIZE, page: incidentPage });
  const clearIncidents = useClearSnuffleupagusIncidents();
  const rules = useSnuffleupagusRules();
  const [detailIncident, setDetailIncident] = useState<SnuffleupagusIncident | null>(null); // GH #717
  const [disabling, setDisabling] = useState<{ name: string; reason: string } | null>(null); // GH #717 disable-reason
  const setMode = useSetSnuffleupagusMode();
  const toggleRule = useToggleSnuffleupagusRule();

  const [rulesOpen, setRulesOpen] = useState(false);

  if (status.isLoading) {
    return (
      <Card title={t("adminsecuritysnuffleupagus.php_defense")} size="small">
        <Text type="secondary">Loading…</Text>
      </Card>
    );
  }

  const data = status.data;
  const loadedCount = data?.php_versions_loaded.filter((v) => v.loaded).length ?? 0;
  const totalCount = data?.php_versions_loaded.length ?? 0;

  return (
    <Card
      title={t("adminsecuritysnuffleupagus.php_defense")}
      size="small"
      extra={
        <Space>
          {data && <Tag color={MODE_COLOR[data.mode]}>{data.mode}</Tag>}
          <a
            onClick={() => {
              void status.refetch();
              void incidents.refetch();
            }}
          >
            Refresh
          </a>
        </Space>
      }
    >
      <Space direction="vertical" size="middle" style={{ width: "100%" }}>
        <Paragraph type="secondary" style={{ marginBottom: 0 }}>
          PHP Defense (Snuffleupagus) across {loadedCount}/{totalCount} installed PHP minor
          {totalCount === 1 ? "" : "s"}. Rules are maintained by Jabali; mode applies server-wide.
          {data?.last_applied_at && (
            <>
              <br />
              <Text type="secondary">
                Last applied: <Timestamp value={data.last_applied_at} />
              </Text>
            </>
          )}
        </Paragraph>

        <Space wrap>
          {data?.php_versions_loaded.map((v) => (
            <Tooltip key={v.minor} title={v.extension_so}>
              <Tag color={v.loaded ? "success" : "default"}>
                PHP {v.minor} {v.loaded ? "✓" : "—"}
              </Tag>
            </Tooltip>
          ))}
        </Space>

        <div>
          <Text strong style={{ marginRight: 12 }}>
            Mode:
          </Text>
          <Radio.Group
            value={data?.mode ?? "off"}
            onChange={(e) => {
              const next = e.target.value as SnuffleupagusMode;
              if (next === "enforce") {
                feedback.modal.confirm({
                  title: "Switch PHP Defense to enforce mode?",
                  content:
                    "Tenant requests that match a hardening rule will be blocked. Run a soak in simulation first if you haven't already.",
                  okText: "Enforce",
                  okType: "danger",
                  onOk: () =>
                    setMode.mutateAsync(next).then(() => {
                      void feedback.message.success("Mode set to enforce");
                      void qc.invalidateQueries({ queryKey: ["security", "snuffleupagus"] });
                    }),
                });
                return;
              }
              setMode.mutateAsync(next).then(() => {
                void feedback.message.success(`Mode set to ${next}`);
                void qc.invalidateQueries({ queryKey: ["security", "snuffleupagus"] });
              });
            }}
            disabled={setMode.isPending}
          >
            <Radio.Button value="off">Off</Radio.Button>
            <Radio.Button value="simulation">Simulation</Radio.Button>
            <Radio.Button value="enforce">Enforce</Radio.Button>
          </Radio.Group>
          <Button type="link" onClick={() => setRulesOpen(true)} style={{ marginLeft: 12 }}>
            Manage rules ({rules.data?.length ?? 0})
          </Button>
          <Text type="secondary" style={{ display: "block", marginTop: 4 }}>
            The upload scan blocks malware uploads in every mode, Off included.
            To turn it off, disable its rule (sp.upload_validation) under Manage
            rules.
          </Text>
        </div>

        {data?.mode === "simulation" && (
          <Alert
            type="info"
            showIcon
            message={t("adminsecuritysnuffleupagus.simulation_mode_active")}
            description={t("adminsecuritysnuffleupagus.rules_log_incidents_below_without_blocking_s")}
          />
        )}

        <div>
          <Space style={{ width: "100%", justifyContent: "space-between" }}>
            <Text strong>Recent incidents</Text>
            <Button
              danger
              size="small"
              disabled={!incidents.data?.total}
              loading={clearIncidents.isPending}
              onClick={() => {
                const total = incidents.data?.total ?? 0;
                feedback.modal.confirm({
                  title: "Clear the incident history?",
                  content: `This deletes all ${total} recorded incident${total === 1 ? "" : "s"}. It can't be undone.`,
                  okText: "Clear history",
                  okType: "danger",
                  onOk: () =>
                    clearIncidents.mutateAsync().then((res) => {
                      setIncidentPage(1);
                      void feedback.message.success(
                        `Cleared ${res.deleted} incident${res.deleted === 1 ? "" : "s"}`,
                      );
                    }),
                });
              }}
            >
              Clear history
            </Button>
          </Space>
          <Table<SnuffleupagusIncident>
            size="small"
            rowKey="id"
            loading={incidents.isLoading}
            dataSource={incidents.data?.data ?? []}
            pagination={{
              current: incidentPage,
              pageSize: INCIDENT_PAGE_SIZE,
              total: incidents.data?.total ?? 0,
              showSizeChanger: false,
              onChange: setIncidentPage,
            }}
            // GH #717's triage drawer: a row opens it.
            onRow={(row) => ({ onClick: () => setDetailIncident(row), style: { cursor: "pointer" } })}
            columns={[
              {
                title: "When",
                dataIndex: "ts",
                width: 160,
                render: (ts: string) => <Timestamp value={ts} seconds />,
              },
              {
                title: "Action",
                dataIndex: "action",
                width: 130,
                render: (a: string) => <Tag color={ACTION_COLOR[a] ?? "default"}>{a}</Tag>,
              },
              {
                title: "Rule",
                dataIndex: "rule_name",
                ellipsis: true,
                render: (name: string) => (
                  <>
                    {isTrialIncident(name) && <Tag>{t("adminsecuritysnuffleupagus.trial")}</Tag>}
                    {name}
                  </>
                ),
              },
              {
                title: "PHP",
                dataIndex: "php_version",
                width: 70,
                render: (v?: string) => v || <Text type="secondary">-</Text>,
              },
              {
                title: "Source",
                dataIndex: "source_ip",
                width: 140,
                render: (v?: string) =>
                  v && v !== "0.0.0.0" ? v : <Text type="secondary">CLI</Text>,
              },
              {
                // GH #2262: the site whose script the rule stopped.
                title: "Site",
                dataIndex: "domain",
                ellipsis: true,
                render: (v?: string) => v || <Text type="secondary">-</Text>,
              },
              {
                title: "URI",
                dataIndex: "request_uri",
                ellipsis: true,
                render: (v?: string) => v || <Text type="secondary">-</Text>,
              },
            ]}
            scroll={{ x: "max-content" }}
            locale={{ emptyText: "No incidents yet" }}
          />
        </div>
      </Space>

      <Modal
        title={t("adminsecuritysnuffleupagus.php_defense_rules")}
        open={rulesOpen}
        onCancel={() => setRulesOpen(false)}
        footer={<Button onClick={() => setRulesOpen(false)}>Close</Button>}
        width={900}
      >
        <Paragraph type="secondary">
          Toggle a rule off when triaging a false positive. Disabled rules are excluded from the
          active.rules render on the next reconcile.
        </Paragraph>
        <Paragraph type="secondary">{t("adminsecuritysnuffleupagus.trial_rules_only_log")}</Paragraph>
        <Table<SnuffleupagusRule>
          size="small"
          rowKey="name"
          loading={rules.isLoading}
          dataSource={rules.data ?? []}
          pagination={{ defaultPageSize: 25 }}
          columns={[
            {
              title: "Rule",
              dataIndex: "name",
              ellipsis: true,
              render: (name: string, row: SnuffleupagusRule) => (
                <>
                  {isTrialRule(row) && <Tag>{t("adminsecuritysnuffleupagus.trial")}</Tag>}
                  {name}
                </>
              ),
            },
            {
              // GH #717: enforcement-readiness signal — how noisy this rule is,
              // from the loaded incident window. Quiet -> safe; many -> review
              // for false positives before enforcing / disabling.
              title: "Readiness",
              key: "readiness",
              width: 130,
              render: (_: unknown, row: SnuffleupagusRule) => {
                const n = (incidents.data?.data ?? []).filter((i) => incidentMatchesRule(i.rule_name, row)).length;
                const color = n === 0 ? "green" : n < 5 ? "orange" : "red";
                return <Tag color={color}>{n === 0 ? "quiet" : `${n} incident${n > 1 ? "s" : ""}`}</Tag>;
              },
            },
            { title: "Source", dataIndex: "source_file", width: 180 },
            {
              title: "Enabled",
              dataIndex: "enabled",
              width: 110,
              render: (_: boolean, row: SnuffleupagusRule) =>
                row.enabled ? (
                  // GH #717: disabling a rule requires a reason (audited via the
                  // override table). Open a prompt instead of a bare confirm.
                  <Switch
                    checked
                    loading={toggleRule.isPending}
                    onChange={() => setDisabling({ name: row.name, reason: "" })}
                  />
                ) : (
                  <Popconfirm
                    title={t("adminsecuritysnuffleupagus.re_enable_this_rule")}
                    onConfirm={() =>
                      toggleRule
                        .mutateAsync({ name: row.name, enabled: true })
                        .then(() => {
                          void feedback.message.success("Rule enabled");
                          void qc.invalidateQueries({ queryKey: ["security", "snuffleupagus"] });
                        })
                    }
                  >
                    <Switch checked={false} loading={toggleRule.isPending} />
                  </Popconfirm>
                ),
            },
            { title: "Reason", dataIndex: "reason", ellipsis: true },
          ]}
          scroll={{ x: "max-content" }}
        />
      </Modal>
      <Drawer
        title={detailIncident ? `Incident #${detailIncident.id}` : ""}
        width={620}
        open={!!detailIncident}
        onClose={() => setDetailIncident(null)}
      >
        {detailIncident ? (
          <>
            <Descriptions column={1} size="small" bordered>
              <Descriptions.Item label={t("adminsecuritysnuffleupagus.when")}><Timestamp value={detailIncident.ts} seconds /></Descriptions.Item>
              <Descriptions.Item label={t("adminsecuritysnuffleupagus.action")}>{detailIncident.action}</Descriptions.Item>
              <Descriptions.Item label={t("adminsecuritysnuffleupagus.rule")}>{detailIncident.rule_name}</Descriptions.Item>
              <Descriptions.Item label={t("adminsecuritysnuffleupagus.domain_tenant")}>{detailIncident.domain || "—"}</Descriptions.Item>
              <Descriptions.Item label={t("adminsecuritysnuffleupagus.request_uri")}>{detailIncident.request_uri || "—"}</Descriptions.Item>
              <Descriptions.Item label={t("adminsecuritysnuffleupagus.source_ip")}>{detailIncident.source_ip || "—"}</Descriptions.Item>
              <Descriptions.Item label={t("adminsecuritysnuffleupagus.php_version")}>{detailIncident.php_version || "—"}</Descriptions.Item>
            </Descriptions>
            {(() => {
              // GH #717: per-rule incident history from the loaded window — how
              // often this rule fired, so you can judge false-positive vs real.
              const key = incidentRuleKey(detailIncident.rule_name);
              const hist = (incidents.data?.data ?? []).filter((i) => incidentRuleKey(i.rule_name) === key);
              return (
                <>
                  <Typography.Title level={5} style={{ marginTop: 16 }}>
                    History for this rule ({hist.length} in the loaded window)
                  </Typography.Title>
                  <Table<SnuffleupagusIncident>
                    size="small"
                    pagination={false}
                    scroll={{ x: "max-content" }}
                    rowKey="id"
                    dataSource={hist}
                    columns={[
                      { title: "When", dataIndex: "ts", width: 170, render: (t: string) => <Timestamp value={t} seconds /> },
                      { title: "Action", dataIndex: "action", width: 110, render: (a: string) => <Tag color={ACTION_COLOR[a] ?? "default"}>{a}</Tag> },
                      { title: "Domain", dataIndex: "domain", render: (v?: string) => v || "—" },
                      { title: "URI", dataIndex: "request_uri", ellipsis: true, render: (v?: string) => v || "—" },
                    ]}
                  />
                </>
              );
            })()}
            {(() => {
              const r = (rules.data ?? []).find((x) => incidentMatchesRule(detailIncident.rule_name, x));
              return (
                <Alert
                  style={{ marginTop: 12 }}
                  type={detailIncident.action === "block" ? "error" : "info"}
                  showIcon
                  message={detailIncident.action === "block" ? "This request was BLOCKED" : "Logged only (not blocked)"}
                  description={
                    r
                      ? `Rule '${r.name}' is from ${r.source_file} and is currently ${r.enabled ? "ENABLED" : "DISABLED"}. ${r.reason ? r.reason + " " : ""}Before disabling a rule for a false positive, confirm the request URI/tenant above is legitimate — a block on a webshell-drop or exec sink is usually a real hit, not a false positive.`
                      : "Rule metadata not found in the current rule set (it may be from a base policy). Review the request URI + tenant before treating it as a false positive."
                  }
                />
              );
            })()}
          </>
        ) : null}
      </Drawer>
      <Modal
        title={t("adminsecuritysnuffleupagus.disable_rule_reason_required")}
        open={disabling !== null}
        okText={t("adminsecuritysnuffleupagus.disable")}
        okButtonProps={{ danger: true, disabled: !disabling?.reason.trim() }}
        onCancel={() => setDisabling(null)}
        onOk={() => {
          if (!disabling) return;
          void toggleRule
            .mutateAsync({ name: disabling.name, enabled: false, reason: disabling.reason.trim() })
            .then(() => {
              void feedback.message.success("Rule disabled");
              void qc.invalidateQueries({ queryKey: ["security", "snuffleupagus"] });
              setDisabling(null);
            });
        }}
      >
        <Typography.Paragraph type="secondary">
          Disabling <code>{disabling?.name}</code>. A reason is recorded (who/when/why) for the audit trail.
        </Typography.Paragraph>
        <Input.TextArea
          rows={2}
          placeholder="e.g. false positive on tenant X's plugin update"
          value={disabling?.reason ?? ""}
          onChange={(e) => setDisabling((d) => (d ? { ...d, reason: e.target.value } : d))}
        />
      </Modal>
    </Card>
  );
}
