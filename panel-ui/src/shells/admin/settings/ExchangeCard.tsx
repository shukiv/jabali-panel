import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Card, Space, Switch, Tooltip, Typography } from "antd";
import { QuestionCircleOutlined } from "@icons";

import { apiClient } from "../../../apiClient";
import { extractApiError } from "../../../apiErrors";
import { feedback } from "../../../lib/feedback";

// ExchangeCard — Server Settings → Email: the server-wide Exchange switch
// (mail_exchange_enabled, off by default). On, Stalwart serves Outlook's MAPI
// over HTTP, EWS, ActiveSync and Exchange autodiscover on every mail.<domain>.
export const ExchangeCard = () => {
  const { t } = useTranslation();
  const [enabled, setEnabled] = useState(false);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    let cancelled = false;
    (async () => {
      try {
        const resp = await apiClient.get<{ mail_exchange_enabled?: boolean }>("/admin/settings");
        if (!cancelled) setEnabled(resp.data.mail_exchange_enabled === true);
      } catch {
        if (!cancelled) feedback.message.error(t("exchangecard.load_failed"));
      } finally {
        if (!cancelled) setLoading(false);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [t]);

  const onToggle = async (next: boolean) => {
    setSaving(true);
    try {
      await apiClient.patch("/admin/settings", { mail_exchange_enabled: next });
      setEnabled(next);
      feedback.message.success(t(next ? "exchangecard.turned_on" : "exchangecard.turned_off"));
    } catch (e) {
      feedback.message.error(extractApiError(e, t("exchangecard.save_failed")));
    } finally {
      setSaving(false);
    }
  };

  return (
    <Card
      title={
        <Space size={6}>
          {t("exchangecard.title")}
          <Tooltip title={t("exchangecard.tip")}>
            {/* The icon shim forwards no hover handlers; the span carries them and the label. */}
            <span tabIndex={0} role="img" aria-label={t("exchangecard.help")}>
              <QuestionCircleOutlined style={{ opacity: 0.55 }} />
            </span>
          </Tooltip>
        </Space>
      }
      style={{ marginBottom: 16 }}
      loading={loading}
    >
      <Typography.Paragraph type="secondary" style={{ marginTop: 0 }}>
        {t("exchangecard.description")}
      </Typography.Paragraph>
      <Switch
        aria-label={t("exchangecard.title")}
        checked={enabled}
        loading={saving}
        onChange={(next) => void onToggle(next)}
        checkedChildren="On"
        unCheckedChildren="Off"
      />
    </Card>
  );
};
