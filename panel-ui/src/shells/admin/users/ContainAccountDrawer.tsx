// C3 — contain or release an account. Not contained: a reason plus the effects
// to apply. Contained: the record, a release section (none ticked = release
// everything) and an "add effects" section (contain is additive).
import { useQuery } from "@tanstack/react-query";
import axios from "axios";
import { Alert, Button, Checkbox, Descriptions, Drawer, Grid, Input, Popconfirm, Space, Spin, Tag, Typography } from "antd";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { apiClient } from "../../../apiClient";
import { Timestamp } from "../../../components/Timestamp";
import {
  CONTAINMENT_EFFECTS,
  type AccountContainment,
  type ContainmentEffect,
  type ContainmentEffects,
  useAccountContainment,
  useContainAccount,
  useReleaseAccount,
} from "../../../hooks/useAccountContainment";

const REASON_MAX = 500;
const DEFAULT_EFFECTS: ContainmentEffects = { egress: true, cron: true, mail: true, site_offline: false, docker: false };

type Props = {
  userId: string;
  userLabel: string;
  open: boolean;
  onClose: () => void;
  malwareEventId?: string;
  malwareQuarantineId?: string;
};

function errorText(err: unknown, t: (k: string) => string): string {
  if (axios.isAxiosError(err)) {
    const status = err.response?.status;
    const detail = (err.response?.data as { detail?: string } | undefined)?.detail;
    if ((status === 409 || status === 422 || status === 400) && detail) return detail;
    if (status === 503) return t("containment.error.unavailable");
  }
  return t("containment.error.failed");
}

function EffectBoxes({
  effects,
  value,
  onChange,
}: {
  effects: readonly ContainmentEffect[];
  value: Partial<ContainmentEffects>;
  onChange: (e: ContainmentEffect, on: boolean) => void;
}) {
  const { t } = useTranslation();
  return (
    <Space orientation="vertical" size={8}>
      {effects.map((e) => (
        <Checkbox key={e} checked={!!value[e]} onChange={(ev) => onChange(e, ev.target.checked)}>
          <strong>{t(`containment.effect.${e}`)}</strong>
          <br />
          <Typography.Text type="secondary">{t(`containment.effect_help.${e}`)}</Typography.Text>
        </Checkbox>
      ))}
    </Space>
  );
}

export function ContainAccountDrawer({ userId, userLabel, open, onClose, malwareEventId, malwareQuarantineId }: Props) {
  const { t } = useTranslation();
  const screens = Grid.useBreakpoint();
  const current = useAccountContainment(userId, open);
  const row: AccountContainment | null = current.data ?? null;
  const contain = useContainAccount(userId);
  const release = useReleaseAccount(userId);

  const [reason, setReason] = useState("");
  const [effects, setEffects] = useState<ContainmentEffects>(DEFAULT_EFFECTS);
  const [dockerTouched, setDockerTouched] = useState(false);
  const [releaseSel, setReleaseSel] = useState<Partial<ContainmentEffects>>({});
  const [addSel, setAddSel] = useState<Partial<ContainmentEffects>>({});
  const [warnings, setWarnings] = useState<string[]>([]);
  const [error, setError] = useState<string | null>(null);

  // The drawer stays mounted per row: every open starts from a clean form.
  useEffect(() => {
    if (!open) return;
    setReason("");
    setEffects(DEFAULT_EFFECTS);
    setDockerTouched(false);
    setReleaseSel({});
    setAddSel({});
    setWarnings([]);
    setError(null);
  }, [open]);

  const notContained = !current.isLoading && !row;
  // Docker apps of this account decide the Docker default (an app's own traffic
  // is not covered by the egress hold).
  const dockerApps = useQuery({
    queryKey: ["containment-docker-apps", userId],
    enabled: open && notContained,
    queryFn: async () => {
      const { data } = await apiClient.get<{ items: unknown[] | null }>("/admin/docker-apps", {
        params: { user_id: userId },
      });
      return data.items ?? [];
    },
  });
  const hasDocker = (dockerApps.data?.length ?? 0) > 0;
  useEffect(() => {
    if (open && !dockerTouched) setEffects((e) => ({ ...e, docker: hasDocker }));
  }, [open, hasDocker, dockerTouched]);

  const fail = (err: unknown) => setError(errorText(err, t));
  const reasonOk = reason.trim().length > 0 && reason.length <= REASON_MAX;
  const anyOn = CONTAINMENT_EFFECTS.some((e) => effects[e]);

  const submitContain = () => {
    setError(null);
    contain.mutate(
      {
        reason: reason.trim(),
        effects,
        ...(malwareEventId ? { malware_event_id: malwareEventId } : {}),
        ...(malwareQuarantineId ? { malware_quarantine_id: malwareQuarantineId } : {}),
      },
      { onSuccess: (r) => setWarnings(r.warnings ?? []), onError: fail },
    );
  };

  const submitRelease = () => {
    setError(null);
    const picked = CONTAINMENT_EFFECTS.filter((e) => releaseSel[e]);
    const body = picked.length ? Object.fromEntries(picked.map((e) => [e, true])) : undefined;
    release.mutate(body, {
      onSuccess: (r) => {
        setWarnings(r.warnings ?? []);
        setReleaseSel({});
      },
      onError: fail,
    });
  };

  const submitAdd = () => {
    if (!row) return;
    setError(null);
    const merged = Object.fromEntries(CONTAINMENT_EFFECTS.map((e) => [e, !!row[e] || !!addSel[e]])) as ContainmentEffects;
    contain.mutate(
      { reason: row.reason, effects: merged },
      {
        onSuccess: (r) => {
          setWarnings(r.warnings ?? []);
          setAddSel({});
        },
        onError: fail,
      },
    );
  };

  const onList = CONTAINMENT_EFFECTS.filter((e) => row?.[e]);
  const offList = CONTAINMENT_EFFECTS.filter((e) => row && !row[e]);

  const alerts = (
    <>
      {error && <Alert type="error" showIcon title={error} style={{ marginBottom: 12 }} />}
      {warnings.map((w) =>
        w.startsWith("apply_pending") ? (
          <Alert key={w} type="info" showIcon title={t("containment.apply_pending")} style={{ marginBottom: 12 }} />
        ) : (
          <Alert key={w} type="warning" showIcon title={w} style={{ marginBottom: 12 }} />
        ),
      )}
    </>
  );

  return (
    <Drawer
      title={t("containment.title", { user: userLabel })}
      open={open}
      onClose={onClose}
      size={screens.lg !== false ? 520 : undefined}
      placement="right"
      destroyOnHidden
    >
      {current.isLoading && <Spin />}
      {current.isError && <Alert type="error" showIcon title={errorText(current.error, t)} />}
      {alerts}

      {notContained && (
        <Space orientation="vertical" size={16} style={{ width: "100%" }}>
          <div>
            <Typography.Text strong>{t("containment.reason")}</Typography.Text>
            <Input.TextArea
              rows={3}
              maxLength={REASON_MAX}
              showCount
              value={reason}
              onChange={(e) => setReason(e.target.value)}
              placeholder={t("containment.reason_placeholder")}
            />
          </div>
          <EffectBoxes
            effects={CONTAINMENT_EFFECTS}
            value={effects}
            onChange={(e, on) => {
              if (e === "docker") setDockerTouched(true);
              setEffects((s) => ({ ...s, [e]: on }));
            }}
          />
          <Alert type="warning" showIcon title={t("containment.docker_note")} />
          <Alert type="info" showIcon title={t("containment.mail_note")} />
          <Button type="primary" danger loading={contain.isPending} disabled={!reasonOk || !anyOn} onClick={submitContain}>
            {t("containment.submit")}
          </Button>
        </Space>
      )}

      {row && (
        <Space orientation="vertical" size={16} style={{ width: "100%" }}>
          <Descriptions column={1} size="small" bordered>
            <Descriptions.Item label={t("containment.reason")}>{row.reason}</Descriptions.Item>
            <Descriptions.Item label={t("containment.source")}>{t(`containment.source_${row.source}`)}</Descriptions.Item>
            <Descriptions.Item label={t("containment.by")}>{row.contained_by ?? "—"}</Descriptions.Item>
            <Descriptions.Item label={t("containment.since")}>
              <Timestamp value={row.contained_at} />
            </Descriptions.Item>
            {row.malware_event_id && (
              <Descriptions.Item label={t("containment.event")}>{row.malware_event_id}</Descriptions.Item>
            )}
            {row.malware_quarantine_id && (
              <Descriptions.Item label={t("containment.quarantine")}>{row.malware_quarantine_id}</Descriptions.Item>
            )}
            <Descriptions.Item label={t("containment.effects")}>
              {onList.map((e) => (
                <Tag key={e} color="red">
                  {t(`containment.effect.${e}`)}
                </Tag>
              ))}
            </Descriptions.Item>
          </Descriptions>

          <div>
            <Typography.Title level={5}>{t("containment.release_title")}</Typography.Title>
            <Typography.Paragraph type="secondary">{t("containment.release_help")}</Typography.Paragraph>
            <EffectBoxes
              effects={onList}
              value={releaseSel}
              onChange={(e, on) => setReleaseSel((s) => ({ ...s, [e]: on }))}
            />
            <div style={{ marginTop: 12 }}>
              <Popconfirm
                title={t("containment.release_confirm")}
                okText={t("containment.release")}
                onConfirm={submitRelease}
              >
                <Button loading={release.isPending}>{t("containment.release")}</Button>
              </Popconfirm>
            </div>
          </div>

          {offList.length > 0 && (
            <div>
              <Typography.Title level={5}>{t("containment.add_title")}</Typography.Title>
              <EffectBoxes effects={offList} value={addSel} onChange={(e, on) => setAddSel((s) => ({ ...s, [e]: on }))} />
              <div style={{ marginTop: 12 }}>
                <Button
                  type="primary"
                  danger
                  loading={contain.isPending}
                  disabled={!offList.some((e) => addSel[e])}
                  onClick={submitAdd}
                >
                  {t("containment.add")}
                </Button>
              </div>
            </div>
          )}
        </Space>
      )}
    </Drawer>
  );
}
