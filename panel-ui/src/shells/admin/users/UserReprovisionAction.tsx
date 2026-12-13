import { useQueryClient } from "@tanstack/react-query";
import { Button, Form, Input, Modal } from "antd";
import { useState } from "react";
import { apiClient } from "../../../apiClient";
import { feedback } from "../../../lib/feedback";

interface Props {
  userId: string;
  userLabel: string;
}

type ReprovisionInput = { password: string };

export function UserReprovisionAction({ userId, userLabel }: Props) {
  const [open, setOpen] = useState(false);
  const [loading, setLoading] = useState(false);
  const [form] = Form.useForm<ReprovisionInput>();
  const queryClient = useQueryClient();

  const close = () => {
    form.resetFields();
    setOpen(false);
  };

  const reprovision = async (values: ReprovisionInput) => {
    setLoading(true);
    try {
      await apiClient.post(`/users/${encodeURIComponent(userId)}/reprovision`, values);
      await queryClient.invalidateQueries({ queryKey: ["admin-user", userId] });
      feedback.message.success(`Server account recreated for "${userLabel}"`);
      close();
    } catch (error: unknown) {
      feedback.message.error(error instanceof Error ? error.message : "Reprovision failed");
    } finally {
      setLoading(false);
    }
  };

  return (
    <>
      <Button onClick={() => setOpen(true)}>Reprovision</Button>
      <Modal
        title={`Reprovision ${userLabel}`}
        open={open}
        onCancel={close}
        onOk={() => form.submit()}
        confirmLoading={loading}
        okText="Reprovision"
      >
        <p>This recreates the server account and home folder. Set a new password for the panel and server account.</p>
        <Form form={form} layout="vertical" onFinish={reprovision}>
          <Form.Item
            label="New password"
            name="password"
            rules={[{ required: true, message: "Password is required" }, { min: 10, message: "At least 10 characters" }]}
          >
            <Input.Password autoComplete="new-password" />
          </Form.Item>
        </Form>
      </Modal>
    </>
  );
}
