// SystemChangesCard — admin Security > Malware > Exec audit tab (ADR-0085
// "2026-12 lean"). Read-only view of the keyed auditd watches: accounts, sudo,
// SSH/login config, library preload, cron, service units, kernel modules and
// programs run from temp folders. Admin only; there is no tenant view.
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Alert, Button, Card, Radio, Select, Space, Table, Tag, Tooltip, Typography } from "antd";

import { Timestamp } from "../../../components/Timestamp";
import {
  AUDIT_WATCH_KEYS,
  useAuditWatch,
  type AuditWatchEvent,
  type AuditWatchRange,
} from "../../../hooks/useSecurityMalware";

export function SystemChangesCard() {
  const { t } = useTranslation();
  const [keys, setKeys] = useState<string[]>([]);
  const [range, setRange] = useState<AuditWatchRange>("24h");
  const { data, isLoading, isError, refetch } = useAuditWatch(keys, range);

  const areaLabel = (key: string) =>
    AUDIT_WATCH_KEYS.some((k) => k === key)
      ? t(`adminsecuritymalware.system_changes_key_${key}`)
      : key;

  return (
    <Card
      title={t("adminsecuritymalware.system_changes")}
      size="small"
      style={{ marginTop: 16 }}
      extra={
        <Button size="small" onClick={() => refetch()}>
          {t("common.refresh", "Refresh")}
        </Button>
      }
    >
      <Typography.Paragraph type="secondary" style={{ marginTop: 0 }}>
        {t("adminsecuritymalware.system_changes_help")}
      </Typography.Paragraph>
      <Space wrap style={{ marginBottom: 12 }}>
        <Select
          mode="multiple"
          allowClear
          style={{ minWidth: 320 }}
          placeholder={t("adminsecuritymalware.system_changes_area_filter")}
          aria-label={t("adminsecuritymalware.system_changes_area_filter")}
          value={keys}
          onChange={(v: string[]) => setKeys(v)}
          options={AUDIT_WATCH_KEYS.map((k) => ({ value: k, label: areaLabel(k) }))}
        />
        <Radio.Group
          optionType="button"
          value={range}
          onChange={(e) => setRange(e.target.value as AuditWatchRange)}
          options={[
            { value: "24h", label: t("adminsecuritymalware.system_changes_range_24h") },
            { value: "7d", label: t("adminsecuritymalware.system_changes_range_7d") },
          ]}
        />
      </Space>
      {isError && (
        <Alert
          type="error"
          showIcon
          style={{ marginBottom: 12 }}
          message={t("adminsecuritymalware.system_changes_error")}
        />
      )}
      {data?.limited && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 12 }}
          message={t("adminsecuritymalware.system_changes_limited")}
        />
      )}
      {data?.truncated && (
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 12 }}
          message={t("adminsecuritymalware.system_changes_truncated")}
        />
      )}
      <Table<AuditWatchEvent>
        rowKey={(r, idx) => `${r.time}-${r.key}-${idx}`}
        dataSource={data?.events ?? []}
        loading={isLoading}
        locale={{
          emptyText: isError
            ? "—"
            : t(
                data?.truncated
                  ? "adminsecuritymalware.system_changes_none_truncated"
                  : "adminsecuritymalware.system_changes_none",
              ),
        }}
        tableLayout="fixed"
        scroll={{ x: "max-content" }}
        size="small"
        pagination={{ defaultPageSize: 25 }}
        columns={[
          {
            title: t("adminsecuritymalware.system_changes_time"),
            dataIndex: "time",
            width: 190,
            render: (v: string) => <Timestamp value={v} seconds />,
          },
          {
            title: t("adminsecuritymalware.system_changes_area"),
            dataIndex: "key",
            width: 200,
            render: (v: string) => areaLabel(v),
          },
          {
            title: t("adminsecuritymalware.system_changes_user"),
            dataIndex: "user",
            width: 130,
            render: (v: string) => v || "—",
          },
          {
            title: t("adminsecuritymalware.system_changes_program"),
            dataIndex: "exe",
            width: 240,
            ellipsis: { showTitle: false },
            render: (v: string, r) => {
              const text = v || r.comm;
              return text ? (
                <Tooltip title={text}>
                  <code>{text}</code>
                </Tooltip>
              ) : (
                "—"
              );
            },
          },
          {
            title: t("adminsecuritymalware.system_changes_files"),
            dataIndex: "paths",
            ellipsis: { showTitle: false },
            render: (paths: string[]) =>
              paths?.length ? (
                <Tooltip title={paths.join("\n")}>
                  <code>{paths.join(", ")}</code>
                </Tooltip>
              ) : (
                "—"
              ),
          },
          {
            title: t("adminsecuritymalware.system_changes_expected"),
            dataIndex: "expected",
            width: 130,
            render: (expected: boolean, r) =>
              expected ? (
                <Tooltip
                  title={t("adminsecuritymalware.system_changes_expected_reason", {
                    reason: r.expected_reason ?? "",
                  })}
                >
                  <Tag color="green">{t("adminsecuritymalware.system_changes_expected")}</Tag>
                </Tooltip>
              ) : (
                <Tag color="orange">{t("adminsecuritymalware.system_changes_not_expected")}</Tag>
              ),
          },
        ]}
      />
    </Card>
  );
}
