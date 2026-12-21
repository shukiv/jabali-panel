import { useEffect } from "react";
import { useTranslation } from "react-i18next";
import { Button, Drawer, Form, Grid, Select } from "antd";

import { feedback } from "../../../lib/feedback";
import {
  useResellerCustomerActions,
  type CustomerPackage,
  type ResellerCustomer,
} from "../../../hooks/useResellerCustomers";
import { packageOptionGroups } from "./packageOptions";

export function CustomerPackageDrawer({
  customer,
  packages,
  ownPackages,
  onClose,
}: {
  customer: ResellerCustomer | null;
  packages: CustomerPackage[];
  ownPackages: CustomerPackage[];
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const screens = Grid.useBreakpoint();
  const [form] = Form.useForm<{ package_id: string }>();
  const actions = useResellerCustomerActions(t);

  useEffect(() => {
    if (customer)
      form.setFieldsValue({ package_id: customer.package_id ?? undefined });
  }, [customer, form]);

  const submit = async () => {
    if (!customer) return;
    try {
      const values = await form.validateFields();
      const changed = await actions.changePackage(
        customer.id,
        values.package_id,
      );
      if (changed !== undefined) onClose();
    } catch {
      feedback.message.error(t("customers.package_required"));
    }
  };

  return (
    <Drawer
      title={t("customers.change_package")}
      open={!!customer}
      onClose={onClose}
      width={screens.lg !== false ? 520 : undefined}
      placement="right"
      destroyOnClose
    >
      <Form
        form={form}
        layout="vertical"
        initialValues={{ package_id: customer?.package_id ?? undefined }}
      >
        <Form.Item
          name="package_id"
          label={t("customers.package")}
          rules={[{ required: true }]}
        >
          <Select
            options={packageOptionGroups(
              packages,
              ownPackages,
              (pkg) =>
                `${pkg.name} — ${pkg.disk_quota_mb || "∞"} MB disk, ${pkg.bandwidth_quota_mb || "∞"} MB bandwidth`,
              t,
            )}
          />
        </Form.Item>
        <Button type="primary" onClick={() => void submit()}>
          {t("customers.packages.save")}
        </Button>
      </Form>
    </Drawer>
  );
}
