// WorkerDrawer — create + edit a background worker (GH #2878). One Drawer for
// both: pass `existing` to edit. The server is the authority on every rule;
// the ranges here only save a round trip.
import { useState } from "react";
import {
  Alert,
  Button,
  Drawer,
  Form,
  Grid,
  Input,
  InputNumber,
  Select,
  Skeleton,
  Space,
  Switch,
  Typography,
} from "antd";
import { useTranslation } from "react-i18next";

import { DeleteOutlined, PlusOutlined } from "@icons";
import {
  useCreateWorker,
  useUpdateWorker,
  useWorker,
  type Worker,
  type WorkerInput,
  type WorkerRestart,
} from "../../../hooks/useWorkers";
import { workerErrorMessage } from "./workerErrors";
import { argvToCommand } from "./workerCommand";

interface EnvRow {
  name?: string;
  value?: string;
}

interface FormValues {
  name: string;
  command: string;
  workdir?: string;
  env?: EnvRow[];
  restart: WorkerRestart;
  restart_sec: number;
  memory_max_mb?: number | null;
  cpu_quota_pct?: number | null;
  enabled: boolean;
}

const DEFAULTS: FormValues = {
  name: "",
  command: "",
  workdir: "",
  env: [],
  restart: "on-failure",
  restart_sec: 5,
  memory_max_mb: null,
  cpu_quota_pct: null,
  enabled: true,
};

// Rows with a name become the env map; a fully empty row is ignored.
const rowsToEnv = (rows: EnvRow[] | undefined): Record<string, string> => {
  const out: Record<string, string> = {};
  for (const r of rows ?? []) {
    const name = (r.name ?? "").trim();
    if (name) out[name] = r.value ?? "";
  }
  return out;
};

const sameEnv = (
  a: Record<string, string>,
  b: Record<string, string>,
): boolean => {
  const ka = Object.keys(a);
  return (
    ka.length === Object.keys(b).length &&
    ka.every((k) => k in b && a[k] === b[k])
  );
};

const toValues = (w: Worker): FormValues => {
  // Names without values (an admin acting as the tenant): the env is read-only and never sent.
  const env = w.env ?? {};
  return {
    name: w.name,
    command: argvToCommand(w.argv),
    workdir: w.workdir,
    env: Object.entries(env).map(([name, value]) => ({ name, value })),
    restart: w.restart,
    restart_sec: w.restart_sec,
    memory_max_mb: w.memory_max_mb,
    cpu_quota_pct: w.cpu_quota_pct,
    enabled: w.enabled,
  };
};

interface Props {
  open: boolean;
  onClose: () => void;
  onSaved: () => void;
  existing?: Worker | null;
}

const WorkerForm = ({ onClose, onSaved, existing }: Omit<Props, "open">) => {
  const { t } = useTranslation();
  const [form] = Form.useForm<FormValues>();
  const isEdit = !!existing;
  const [error, setError] = useState<string | null>(null);
  const create = useCreateWorker();
  const update = useUpdateWorker();
  // The list carries no env values; the edit form reads them from the worker.
  const one = useWorker(existing?.id);
  const initial = one.data ? toValues(one.data) : null;
  const envHidden =
    !!one.data && !one.data.env && one.data.env_names.length > 0;

  const submit = async (v: FormValues) => {
    setError(null);
    const env = rowsToEnv(v.env);
    try {
      if (isEdit && existing && initial) {
        const input: WorkerInput = {
          name: v.name.trim(),
          workdir: (v.workdir ?? "").trim(),
          restart: v.restart,
          restart_sec: v.restart_sec,
          enabled: v.enabled,
        };
        if (v.command.trim() !== initial.command)
          input.command = v.command.trim();
        // Omitted keeps the stored env; {} removes all of it.
        if (!envHidden && !sameEnv(env, rowsToEnv(initial.env)))
          input.env = env;
        // 0 removes a limit that was set; an untouched empty one stays unset.
        if (v.memory_max_mb != null) input.memory_max_mb = v.memory_max_mb;
        else if (initial.memory_max_mb != null) input.memory_max_mb = 0;
        if (v.cpu_quota_pct != null) input.cpu_quota_pct = v.cpu_quota_pct;
        else if (initial.cpu_quota_pct != null) input.cpu_quota_pct = 0;
        await update.mutateAsync({ id: existing.id, input });
      } else {
        const input: WorkerInput = {
          name: v.name.trim(),
          command: v.command.trim(),
          restart: v.restart,
          restart_sec: v.restart_sec,
          enabled: v.enabled,
        };
        const workdir = (v.workdir ?? "").trim();
        if (workdir) input.workdir = workdir;
        if (Object.keys(env).length > 0) input.env = env;
        if (v.memory_max_mb != null) input.memory_max_mb = v.memory_max_mb;
        if (v.cpu_quota_pct != null) input.cpu_quota_pct = v.cpu_quota_pct;
        await create.mutateAsync(input);
      }
      onSaved();
    } catch (e) {
      setError(workerErrorMessage(e, t));
    }
  };

  const saving = create.isPending || update.isPending;
  const loadingEdit = isEdit && one.isLoading;

  return (
    <>
      {error && (
        <Alert
          type="error"
          showIcon
          message={error}
          style={{ marginBottom: 16 }}
        />
      )}
      {isEdit && one.isError && (
        <Alert
          type="error"
          showIcon
          message={workerErrorMessage(one.error, t)}
          style={{ marginBottom: 16 }}
        />
      )}
      {loadingEdit ? (
        <Skeleton active />
      ) : isEdit && !initial ? null : (
        <Form<FormValues>
          form={form}
          layout="vertical"
          onFinish={submit}
          initialValues={initial ?? DEFAULTS}
        >
          <Form.Item
            label={t("workers.form.name")}
            name="name"
            rules={[
              {
                required: true,
                whitespace: true,
                message: t("workers.form.name_required"),
              },
              { max: 100, message: t("workers.form.name_max") },
            ]}
          >
            <Input placeholder={t("workers.form.name_placeholder")} />
          </Form.Item>
          <Form.Item
            label={t("workers.form.command")}
            name="command"
            rules={[
              {
                required: true,
                whitespace: true,
                message: t("workers.form.command_required"),
              },
              {
                validator: (_r, v?: string) =>
                  v && (/[\r\n]/.test(v) || v.includes("#"))
                    ? Promise.reject(new Error(t("workers.form.command_chars")))
                    : Promise.resolve(),
              },
            ]}
            extra={t("workers.form.command_help")}
          >
            <Input
              style={{ fontFamily: "monospace" }}
              placeholder="node /home/user/app/worker.js"
            />
          </Form.Item>
          <Form.Item
            label={t("workers.form.workdir")}
            name="workdir"
            rules={[
              {
                validator: (_r, v?: string) =>
                  v && v.trim() && !v.trim().startsWith("/")
                    ? Promise.reject(
                        new Error(t("workers.form.workdir_absolute")),
                      )
                    : Promise.resolve(),
              },
            ]}
            extra={t("workers.form.workdir_help")}
          >
            <Input
              style={{ fontFamily: "monospace" }}
              placeholder={t("workers.form.workdir_placeholder")}
            />
          </Form.Item>

          <Typography.Text strong>{t("workers.form.env")}</Typography.Text>
          <Typography.Paragraph type="secondary" style={{ marginBottom: 8 }}>
            {t("workers.form.env_help")}
          </Typography.Paragraph>
          {envHidden ? (
            <>
              <Space wrap style={{ marginBottom: 8 }}>
                {one.data?.env_names.map((n) => (
                  <Typography.Text key={n} code>
                    {n}
                  </Typography.Text>
                ))}
              </Space>
              <Typography.Paragraph type="secondary">
                {t("workers.form.env_readonly")}
              </Typography.Paragraph>
            </>
          ) : (
            <Form.List name="env">
              {(fields, { add, remove }) => (
                <>
                  {fields.map((f) => (
                    <Space
                      key={f.key}
                      align="start"
                      style={{ display: "flex" }}
                    >
                      <Form.Item
                        name={[f.name, "name"]}
                        rules={[
                          {
                            validator: (_r, v?: string) => {
                              const row = (form.getFieldValue([
                                "env",
                                f.name,
                              ]) ?? {}) as EnvRow;
                              return !v?.trim() && row.value
                                ? Promise.reject(
                                    new Error(
                                      t("workers.form.env_name_required"),
                                    ),
                                  )
                                : Promise.resolve();
                            },
                          },
                        ]}
                      >
                        <Input
                          aria-label={t("workers.form.env_name")}
                          placeholder={t("workers.form.env_name")}
                          style={{ fontFamily: "monospace" }}
                        />
                      </Form.Item>
                      <Form.Item name={[f.name, "value"]}>
                        <Input
                          aria-label={t("workers.form.env_value")}
                          placeholder={t("workers.form.env_value")}
                          style={{ fontFamily: "monospace" }}
                        />
                      </Form.Item>
                      <Button
                        aria-label={t("workers.form.env_remove")}
                        icon={<DeleteOutlined />}
                        onClick={() => remove(f.name)}
                      />
                    </Space>
                  ))}
                  <Form.Item>
                    <Button
                      icon={<PlusOutlined />}
                      onClick={() => add({ name: "", value: "" })}
                    >
                      {t("workers.form.env_add")}
                    </Button>
                  </Form.Item>
                </>
              )}
            </Form.List>
          )}

          <Form.Item
            label={t("workers.form.restart")}
            name="restart"
            extra={t("workers.form.restart_help")}
          >
            <Select
              options={[
                { value: "always", label: t("workers.restart.always") },
                { value: "on-failure", label: t("workers.restart.on-failure") },
                { value: "no", label: t("workers.restart.no") },
              ]}
            />
          </Form.Item>
          <Form.Item
            label={t("workers.form.restart_sec")}
            name="restart_sec"
            rules={[
              {
                required: true,
                type: "number",
                min: 1,
                max: 3600,
                message: t("workers.form.restart_sec_range"),
              },
            ]}
          >
            <InputNumber
              min={1}
              max={3600}
              precision={0}
              style={{ width: "100%" }}
            />
          </Form.Item>
          <Form.Item
            label={t("workers.form.memory")}
            name="memory_max_mb"
            rules={[
              {
                type: "number",
                min: 16,
                max: 1048576,
                message: t("workers.form.memory_range"),
              },
            ]}
            extra={t("workers.form.limit_help")}
          >
            <InputNumber
              min={16}
              max={1048576}
              precision={0}
              style={{ width: "100%" }}
            />
          </Form.Item>
          <Form.Item
            label={t("workers.form.cpu")}
            name="cpu_quota_pct"
            rules={[
              {
                type: "number",
                min: 1,
                max: 6400,
                message: t("workers.form.cpu_range"),
              },
            ]}
            extra={t("workers.form.cpu_help")}
          >
            <InputNumber
              min={1}
              max={6400}
              precision={0}
              style={{ width: "100%" }}
            />
          </Form.Item>
          <Form.Item
            label={t("workers.form.enabled")}
            name="enabled"
            valuePropName="checked"
          >
            <Switch />
          </Form.Item>

          <Form.Item style={{ marginBottom: 0 }}>
            <Space>
              <Button type="primary" htmlType="submit" loading={saving}>
                {isEdit
                  ? t("workers.drawer.update")
                  : t("workers.drawer.create")}
              </Button>
              <Button onClick={onClose}>{t("workers.drawer.cancel")}</Button>
            </Space>
          </Form.Item>
        </Form>
      )}
    </>
  );
};

export const WorkerDrawer = ({ open, onClose, onSaved, existing }: Props) => {
  const { t } = useTranslation();
  const screens = Grid.useBreakpoint();
  const isDesktop =
    screens.lg ??
    (typeof window !== "undefined" ? window.innerWidth >= 992 : true);
  return (
    <Drawer
      title={
        existing
          ? t("workers.drawer.edit_title", { name: existing.name })
          : t("workers.drawer.create_title")
      }
      open={open}
      onClose={onClose}
      width={isDesktop ? 520 : undefined}
      placement="right"
      destroyOnClose
    >
      {/* Its own form instance per open: no values left over from the last one. */}
      <WorkerForm onClose={onClose} onSaved={onSaved} existing={existing} />
    </Drawer>
  );
};
