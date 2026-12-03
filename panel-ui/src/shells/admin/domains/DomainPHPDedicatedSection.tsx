// Admin-only dedicated PHP master for this domain (GH #2680 phase 2). The site
// runs in its own php-fpm master inside the account's slice, with its own CPU
// cap. Its workers come out of the account's worker total.
import { useEffect } from "react";
import { useTranslation } from "react-i18next";
import { Button, Form, InputNumber, Skeleton, Space, Switch, Typography } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { apiClient } from "../../../apiClient";
import { feedback } from "../../../lib/feedback";

type Dedicated = {
  enabled: boolean;
  cpu_quota_percent: number | null;
  cpu_default: number;
  cpu_max: number;
  socket_ready: boolean;
  accepted: boolean;
  workers_left: number;
};

type Props = { domainId: string };

type Values = { enabled: boolean; cpu_quota_percent: number | null };

export const DomainPHPDedicatedSection = ({ domainId }: Props) => {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [form] = Form.useForm<Values>();
  const key = ["domain-php-dedicated", domainId];

  const { data, isLoading, isError } = useQuery({
    queryKey: key,
    queryFn: async () => {
      const { data } = await apiClient.get<Dedicated>(`/admin/domains/${domainId}/php-dedicated`);
      return data;
    },
    enabled: !!domainId,
  });

  useEffect(() => {
    if (!data) return;
    form.setFieldsValue({ enabled: data.enabled, cpu_quota_percent: data.cpu_quota_percent });
  }, [data, form]);

  const mut = useMutation({
    mutationFn: async (values: Values) => {
      const { data } = await apiClient.put<Dedicated>(`/admin/domains/${domainId}/php-dedicated`, {
        enabled: values.enabled,
        cpu_quota_percent: values.cpu_quota_percent ?? null,
      });
      return data;
    },
    onSuccess: () => {
      feedback.message.success(t("domainphpdedicatedsection.saved"));
      qc.invalidateQueries({ queryKey: key });
    },
    onError: (err) => {
      const e = err as { response?: { data?: { detail?: string; error?: string } } };
      feedback.message.error(
        t("domainphpdedicatedsection.save_failed", {
          reason: e.response?.data?.detail ?? e.response?.data?.error ?? (err as Error).message,
        }),
      );
    },
  });

  if (isLoading) return <Skeleton active paragraph={{ rows: 2 }} />;
  if (isError || !data) {
    return <Typography.Text type="danger">{t("domainphpdedicatedsection.read_failed")}</Typography.Text>;
  }

  const onSave = async () => {
    const values = await form.validateFields();
    mut.mutate({ enabled: values.enabled, cpu_quota_percent: values.cpu_quota_percent });
  };

  return (
    <Form<Values> form={form} layout="vertical">
      <Typography.Paragraph type="secondary">{t("domainphpdedicatedsection.help")}</Typography.Paragraph>
      <Space wrap size="large" align="start">
        <Form.Item name="enabled" label={t("domainphpdedicatedsection.switch")} valuePropName="checked">
          <Switch aria-label={t("domainphpdedicatedsection.switch")} />
        </Form.Item>
        <Form.Item
          name="cpu_quota_percent"
          label={t("domainphpdedicatedsection.cpu_label")}
          extra={t("domainphpdedicatedsection.cpu_extra", { max: data.cpu_max })}
        >
          <InputNumber
            min={1}
            max={data.cpu_max}
            precision={0}
            placeholder={String(data.cpu_default)}
            style={{ width: 180 }}
          />
        </Form.Item>
      </Space>
      <Typography.Paragraph type="secondary" style={{ marginBottom: 12 }}>
        {t("domainphpdedicatedsection.status", {
          workers: data.workers_left,
          running: data.socket_ready ? t("domainphpdedicatedsection.running") : t("domainphpdedicatedsection.not_running"),
        })}
      </Typography.Paragraph>
      <Form.Item style={{ marginBottom: 0 }}>
        <Button type="primary" loading={mut.isPending} onClick={onSave}>
          {t("domainphpdedicatedsection.save")}
        </Button>
      </Form.Item>
    </Form>
  );
};
