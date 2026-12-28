import { useState } from "react";
import { useTranslation } from "react-i18next";
import {
  Alert,
  Button,
  Drawer,
  Form,
  Grid,
  Input,
  InputNumber,
  Select,
  Switch,
} from "antd";

import { feedback } from "../../../lib/feedback";
import {
  quotaLabel,
  type CustomerPackage,
} from "../../../hooks/useResellerCustomers";
import {
  EDITABLE_FIELDS,
  NUMERIC_FIELDS,
  TOGGLE_FIELDS,
  resellerPackageError,
  useResellerPackageMutations,
  type PackageFields,
  type ResellerPackage,
} from "../../../hooks/useResellerPackages";

type Props = {
  open: boolean;
  /** The package to edit; null creates a new one. */
  pkg: ResellerPackage | null;
  /** The admin packages a new package can be made from; their values are the ceilings. */
  bases: CustomerPackage[];
  onClose: () => void;
};

type NumericField = (typeof NUMERIC_FIELDS)[number];
type FormValues = PackageFields & { base_package_id?: string };

const labelKeys: Record<(typeof EDITABLE_FIELDS)[number], string> = {
  name: "customers.packages.name",
  disk_quota_mb: "customers.packages.fields.disk",
  bandwidth_quota_mb: "customers.packages.fields.bandwidth",
  max_domains: "customers.packages.fields.domains",
  max_email_accounts: "customers.packages.fields.mailboxes",
  max_databases: "customers.packages.fields.databases",
  max_database_users: "customers.packages.fields.database_users",
  max_ftp_accounts: "customers.packages.fields.ftp",
  max_background_workers: "customers.packages.fields.workers",
  ssh_enabled: "customers.packages.fields.ssh",
  git_deploy_enabled: "customers.packages.fields.git",
  composer_enabled: "customers.packages.fields.composer",
};

// The form shows the server's rules; the server stays the authority.
function limits(
  field: NumericField,
  base: number | undefined,
  t: (key: string, options?: Record<string, unknown>) => string,
): { min: number; max?: number; hint?: string } {
  const sized = field === "disk_quota_mb" || field === "bandwidth_quota_mb";
  const baseHint =
    base === undefined
      ? undefined
      : t("customers.packages.hints.base", {
          value: sized ? quotaLabel(base) : base,
        });
  if (sized) return { min: 1, max: base || undefined, hint: base ? baseHint : undefined };
  if (field === "max_ftp_accounts" || field === "max_background_workers")
    return {
      min: 0,
      max: base,
      hint: [t("customers.packages.hints.not_included"), baseHint]
        .filter(Boolean)
        .join(" · "),
    };
  if (base === 0) return { min: 0, hint: t("customers.packages.hints.unlimited") };
  return { min: base === undefined ? 0 : 1, max: base, hint: baseHint };
}

function PackageForm({ pkg, bases, onClose }: Omit<Props, "open">) {
  const { t } = useTranslation();
  const [form] = Form.useForm<FormValues>();
  const [error, setError] = useState("");
  const { create, update } = useResellerPackageMutations();
  const pickedBase = Form.useWatch("base_package_id", form);
  const base = bases.find(
    (item) => item.id === (pkg ? pkg.base_package_id : pickedBase),
  );

  const fillFromBase = (id: string) => {
    const picked = bases.find((item) => item.id === id);
    if (!picked) return;
    form.setFieldsValue(
      Object.fromEntries(
        [...NUMERIC_FIELDS, ...TOGGLE_FIELDS].map((field) => [field, picked[field]]),
      ),
    );
  };

  const submit = async (values: FormValues) => {
    setError("");
    try {
      if (pkg) {
        const body: Partial<PackageFields> = Object.fromEntries(
          EDITABLE_FIELDS.filter((field) => values[field] !== pkg[field]).map(
            (field) => [field, values[field]],
          ),
        );
        if (Object.keys(body).length > 0)
          await update.mutateAsync({ id: pkg.id, body });
      } else {
        await create.mutateAsync({
          base_package_id: values.base_package_id ?? "",
          ...(Object.fromEntries(
            EDITABLE_FIELDS.map((field) => [field, values[field]]),
          ) as PackageFields),
        });
      }
      feedback.message.success(
        t(pkg ? "customers.packages.updated" : "customers.packages.created"),
      );
      onClose();
    } catch (err) {
      const { field, message } = resellerPackageError(err, t);
      if (field) {
        form.setFields([{ name: field, errors: [message] }]);
        return;
      }
      setError(message);
      feedback.message.error(message);
    }
  };

  return (
    <>
      {error && (
        <Alert type="error" message={error} showIcon style={{ marginBottom: 12 }} />
      )}
      <Form<FormValues>
        form={form}
        layout="vertical"
        onFinish={submit}
        initialValues={pkg ?? undefined}
      >
        {pkg ? (
          <Form.Item label={t("customers.packages.base")}>
            {pkg.base_package_name}
          </Form.Item>
        ) : (
          <Form.Item
            name="base_package_id"
            label={t("customers.packages.base")}
            rules={[
              { required: true, message: t("customers.packages.base_required") },
            ]}
          >
            <Select
              onChange={fillFromBase}
              options={bases.map((item) => ({ value: item.id, label: item.name }))}
            />
          </Form.Item>
        )}
        <Form.Item
          name="name"
          label={t(labelKeys.name)}
          rules={[
            {
              required: true,
              whitespace: true,
              max: 64,
              message: t("customers.packages.name_required"),
            },
          ]}
        >
          <Input maxLength={64} />
        </Form.Item>
        {(pkg || base) && (
          <>
            {NUMERIC_FIELDS.map((field) => {
              const { min, max, hint } = limits(field, base?.[field], t);
              return (
                <Form.Item
                  key={field}
                  name={field}
                  label={t(labelKeys[field])}
                  extra={hint}
                  rules={[
                    {
                      required: true,
                      message: t("customers.packages.number_required"),
                    },
                  ]}
                >
                  <InputNumber
                    min={min}
                    max={max}
                    precision={0}
                    style={{ width: "100%" }}
                  />
                </Form.Item>
              );
            })}
            {TOGGLE_FIELDS.map((field) => {
              const off = base !== undefined && !base[field];
              return (
                <Form.Item
                  key={field}
                  name={field}
                  label={t(labelKeys[field])}
                  valuePropName="checked"
                  extra={off ? t("customers.packages.hints.base_off") : undefined}
                >
                  <Switch disabled={off} />
                </Form.Item>
              );
            })}
          </>
        )}
        <Button
          type="primary"
          htmlType="submit"
          loading={create.isPending || update.isPending}
        >
          {t("customers.packages.save")}
        </Button>
      </Form>
    </>
  );
}

export function ResellerPackageDrawer({ open, pkg, bases, onClose }: Props) {
  const { t } = useTranslation();
  const screens = Grid.useBreakpoint();
  return (
    <Drawer
      title={t(pkg ? "customers.packages.edit_title" : "customers.packages.new_title")}
      open={open}
      onClose={onClose}
      width={screens.lg !== false ? 520 : undefined}
      placement="right"
      destroyOnClose
    >
      {open && (
        <PackageForm key={pkg?.id ?? "new"} pkg={pkg} bases={bases} onClose={onClose} />
      )}
    </Drawer>
  );
}
