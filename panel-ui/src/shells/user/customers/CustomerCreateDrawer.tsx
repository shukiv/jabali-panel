import { useState } from "react";
import { useTranslation } from "react-i18next";
import {
  Alert,
  Button,
  Drawer,
  Form,
  Grid,
  Input,
  Select,
  Space,
} from "antd";
import { CopyOutlined } from "@icons";

import { useCreateMutation } from "../../../hooks/useQueries";
import { feedback } from "../../../lib/feedback";
import {
  RESELLER_CUSTOMERS,
  type CreateCustomerInput,
  type CustomerPackage,
  type ResellerCustomer,
  resellerCustomerErrorMessage,
} from "../../../hooks/useResellerCustomers";
import { packageOptionGroups } from "./packageOptions";

type Props = {
  open: boolean;
  packages: CustomerPackage[];
  ownPackages: CustomerPackage[];
  onClose: () => void;
  onCreated: () => Promise<unknown>;
};

type FormValues = Omit<CreateCustomerInput, "username"> & { username?: string };

const formatLimit = (value: number) => (value === 0 ? "∞" : `${value} MB`);

export function CustomerCreateDrawer({
  open,
  packages,
  ownPackages,
  onClose,
  onCreated,
}: Props) {
  const { t } = useTranslation();
  const screens = Grid.useBreakpoint();
  const [form] = Form.useForm<FormValues>();
  const [error, setError] = useState("");
  const create = useCreateMutation<ResellerCustomer, CreateCustomerInput>({
    resource: RESELLER_CUSTOMERS,
  });

  const generatePassword = () => {
    const bytes = new Uint32Array(24);
    crypto.getRandomValues(bytes);
    const alphabet =
      "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789!@#$%^&*";
    form.setFieldValue(
      "password",
      Array.from(bytes, (byte) => alphabet[byte % alphabet.length]).join(""),
    );
  };

  const copyPassword = async () => {
    const password = form.getFieldValue("password");
    if (!password) return;
    try {
      await navigator.clipboard.writeText(password);
      feedback.message.success(t("customers.copied"));
    } catch {
      feedback.message.error(t("customers.action_failed"));
    }
  };

  const submit = async (values: FormValues) => {
    setError("");
    const body: CreateCustomerInput = {
      email: values.email,
      username: values.username || null,
      password: values.password,
      name_first: values.name_first || "",
      name_last: values.name_last || "",
      package_id: values.package_id,
    };
    try {
      await create.mutateAsync(body);
      await onCreated();
      feedback.message.success(t("customers.created"));
      form.resetFields();
      onClose();
    } catch (err) {
      const detail = resellerCustomerErrorMessage(err, t);
      setError(detail);
      feedback.message.error(detail);
    }
  };

  return (
    <Drawer
      title={t("customers.create_title")}
      open={open}
      onClose={onClose}
      width={screens.lg !== false ? 520 : undefined}
      placement="right"
      destroyOnClose
    >
      {error && (
        <Alert
          type="error"
          message={error}
          showIcon
          style={{ marginBottom: 12 }}
        />
      )}
      <Form<FormValues> form={form} layout="vertical" onFinish={submit}>
        <Form.Item
          name="email"
          label={t("customers.email")}
          rules={[{ required: true, type: "email" }]}
        >
          <Input autoComplete="email" />
        </Form.Item>
        <Form.Item
          name="username"
          label={t("customers.username")}
          rules={[
            {
              pattern: /^[a-z_][a-z0-9_-]{0,31}$/,
              message: t("customers.username_invalid"),
            },
          ]}
        >
          <Input autoComplete="username" />
        </Form.Item>
        <Form.Item label={t("customers.password")} htmlFor="password" required>
          <Space.Compact style={{ width: "100%" }}>
            {/* Form.Item binds its direct child, so the input needs its own. */}
            <Form.Item
              name="password"
              noStyle
              rules={[{ required: true, min: 10 }]}
            >
              <Input.Password autoComplete="new-password" />
            </Form.Item>
            <Button onClick={generatePassword}>
              {t("customers.generate")}
            </Button>
          </Space.Compact>
        </Form.Item>
        <Button icon={<CopyOutlined />} onClick={() => void copyPassword()}>
          {t("customers.copy_password")}
        </Button>
        <Form.Item name="name_first" label={t("customers.first_name")}>
          <Input />
        </Form.Item>
        <Form.Item name="name_last" label={t("customers.last_name")}>
          <Input />
        </Form.Item>
        <Form.Item
          name="package_id"
          label={t("customers.package")}
          rules={[{ required: true, message: t("customers.package_required") }]}
        >
          <Select
            options={packageOptionGroups(
              packages,
              ownPackages,
              (pkg) =>
                `${pkg.name} — ${formatLimit(pkg.disk_quota_mb)} disk, ${formatLimit(pkg.bandwidth_quota_mb)} bandwidth`,
              t,
            )}
          />
        </Form.Item>
        <Button type="primary" htmlType="submit" loading={create.isPending}>
          {t("customers.create")}
        </Button>
      </Form>
    </Drawer>
  );
}
