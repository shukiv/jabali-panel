// Per-domain PHP worker cap for this domain's site (admin only, GH #2680).
// "Use package default" clears the override: the package value applies, then
// the default (half the account's PHP workers, at least 2).
import { useEffect, useState } from "react";
import { Button, Form, InputNumber, Select, Space, Typography } from "antd";
import { useQueryClient } from "@tanstack/react-query";

import { apiClient } from "../../../apiClient";
import { feedback } from "../../../lib/feedback";

// Same bound as the account pool's pm_max_children for admins (API refuses more).
const MAX_CHILDREN = 2000;

type Props = {
  domainId: string;
  phpMaxChildren: number | null | undefined;
};

type Values = { mode: "default" | "custom"; max_children: number | null };

export const DomainPHPMaxChildrenSection = ({ domainId, phpMaxChildren }: Props) => {
  const qc = useQueryClient();
  const [form] = Form.useForm<Values>();
  const [saving, setSaving] = useState(false);
  const mode = Form.useWatch("mode", form);

  useEffect(() => {
    const custom = phpMaxChildren != null;
    form.setFieldsValue({ mode: custom ? "custom" : "default", max_children: phpMaxChildren ?? null });
  }, [form, phpMaxChildren]);

  const onSave = async () => {
    const values = await form.validateFields();
    setSaving(true);
    try {
      await apiClient.put(`/admin/domains/${domainId}/php-limits`, {
        max_children: values.mode === "custom" ? values.max_children : null,
      });
      feedback.message.success("PHP workers saved; the pool re-applies now");
      qc.invalidateQueries({ queryKey: ["one", "domains", domainId] });
    } catch (err) {
      const e = err as { response?: { data?: { detail?: string; error?: string } } };
      feedback.message.error(
        `Failed to save PHP workers: ${e.response?.data?.detail ?? e.response?.data?.error ?? (err as Error).message}`,
      );
    } finally {
      setSaving(false);
    }
  };

  return (
    <Form<Values> form={form} layout="vertical">
      <Typography.Paragraph type="secondary">
        How many PHP workers this domain&apos;s site may use. Without an override, the package value applies, then
        the default: half the account&apos;s PHP workers, at least 2.
      </Typography.Paragraph>
      <Space wrap size="large" align="start">
        <Form.Item name="mode" label="Workers for this site">
          <Select
            style={{ width: 220 }}
            options={[
              { value: "default", label: "Use package default" },
              { value: "custom", label: "Set a value" },
            ]}
          />
        </Form.Item>
        {mode === "custom" && (
          <Form.Item
            name="max_children"
            label="PHP workers"
            rules={[{ required: true, message: "Enter a number of workers" }]}
          >
            <InputNumber min={1} max={MAX_CHILDREN} precision={0} style={{ width: 160 }} />
          </Form.Item>
        )}
      </Space>
      <Form.Item style={{ marginBottom: 0 }}>
        <Button type="primary" loading={saving} onClick={onSave}>
          Save PHP workers
        </Button>
      </Form.Item>
    </Form>
  );
};
