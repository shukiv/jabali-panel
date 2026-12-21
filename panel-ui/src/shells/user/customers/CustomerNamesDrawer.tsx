import { useEffect } from "react";
import { useTranslation } from "react-i18next";
import { Button, Drawer, Form, Grid, Input } from "antd";

import { useUpdateMutation } from "../../../hooks/useQueries";
import { feedback } from "../../../lib/feedback";
import {
  RESELLER_CUSTOMERS,
  resellerCustomerErrorMessage,
  type NamesInput,
  type ResellerCustomer,
} from "../../../hooks/useResellerCustomers";

export function CustomerNamesDrawer({
  customer,
  onClose,
  onUpdated,
}: {
  customer: ResellerCustomer | null;
  onClose: () => void;
  onUpdated: () => Promise<unknown>;
}) {
  const { t } = useTranslation();
  const screens = Grid.useBreakpoint();
  const [form] = Form.useForm<NamesInput>();
  const update = useUpdateMutation<ResellerCustomer, NamesInput>({
    resource: RESELLER_CUSTOMERS,
  });

  useEffect(() => {
    if (!customer) return;
    form.setFieldsValue({
      name_first: customer.name_first,
      name_last: customer.name_last,
    });
  }, [customer, form]);

  const submit = async () => {
    if (!customer) return;
    try {
      const input = await form.validateFields();
      await update.mutateAsync({ id: customer.id, input });
      await onUpdated();
      feedback.message.success(t("customers.names_updated"));
      onClose();
    } catch (err) {
      if (err && typeof err === "object" && "errorFields" in err) return;
      feedback.message.error(resellerCustomerErrorMessage(err, t));
    }
  };

  return (
    <Drawer
      title={t("customers.edit_names")}
      open={!!customer}
      onClose={onClose}
      width={screens.lg !== false ? 520 : undefined}
      placement="right"
      destroyOnClose
    >
      <Form
        form={form}
        layout="vertical"
        initialValues={{
          name_first: customer?.name_first,
          name_last: customer?.name_last,
        }}
      >
        <Form.Item
          name="name_first"
          label={t("customers.first_name")}
          rules={[{ required: true }]}
        >
          <Input />
        </Form.Item>
        <Form.Item
          name="name_last"
          label={t("customers.last_name")}
          rules={[{ required: true }]}
        >
          <Input />
        </Form.Item>
        <Button
          type="primary"
          loading={update.isPending}
          onClick={() => void submit()}
        >
          {t("customers.packages.save")}
        </Button>
      </Form>
    </Drawer>
  );
}
