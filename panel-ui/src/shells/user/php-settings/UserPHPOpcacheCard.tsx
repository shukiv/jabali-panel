// UserPHPOpcacheCard — GH #1332 OPcache / JIT controls. Per-version (per FPM
// pool), like the Performance card: a pool's OPcache SHM is shared by every
// domain on that PHP version. Each control is tri-state — "Pool default" leaves
// no override (server default), On/Off (or a size) writes one. Saving restarts
// the version's FPM master so the change takes effect (a graceful reload keeps
// the old SHM), so Reset lives here too.
import { Alert, Button, Col, Row, Select, Space, Spin, Typography } from "antd";
import { feedback } from "../../../lib/feedback";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { apiClient } from "../../../apiClient";

type PoolRow = { php_version: string; is_default: boolean };
type Tuning = { pools: PoolRow[] };

// One layer of the settings: null = nothing set in that layer.
type Values = {
  enable: boolean | null;
  validate_timestamps: boolean | null;
  memory_consumption_mb: number | null;
  max_accelerated_files: number | null;
  revalidate_freq: number | null;
  jit_enabled: boolean | null;
  jit_buffer_size_mb: number | null;
};

// GH #2964: the administrator's value is the ceiling. The form edits only the
// tenant layer; `admin` is shown and limits what can be chosen.
type Opcache = Values & {
  php_version: string;
  admin: Values;
  tenant: Values;
};

type SizeKey = "memory_consumption_mb" | "max_accelerated_files" | "jit_buffer_size_mb";
type FlagKey = "enable" | "validate_timestamps" | "jit_enabled";
type PlainKey = "revalidate_freq";
const adminOnlyKeys: (FlagKey | PlainKey)[] = ["enable", "validate_timestamps", "revalidate_freq", "jit_enabled"];

const valueKeys: (keyof Values)[] = [
  "enable", "validate_timestamps", "memory_consumption_mb", "max_accelerated_files", "revalidate_freq", "jit_enabled", "jit_buffer_size_mb",
];

// Tri-state bool select: "Pool default" (null) / On / Off.
const boolOpts = [
  { label: "Pool default", value: "" },
  { label: "On", value: "on" },
  { label: "Off", value: "off" },
];
const toBool = (v: string): boolean | null => (v === "on" ? true : v === "off" ? false : null);
const fromBool = (b: boolean | null): string => (b === true ? "on" : b === false ? "off" : "");

// Memory steps. The account's own bound is opMemoryMaxMB in
// panel-api/internal/api/php_pool_opcache.go; an administrator value replaces it.
const memoryPresets = [64, 128, 192, 256, 512, 768, 1024, 1536, 2048, 3072, 4096];
const MEMORY_OWN_MAX_MB = 512;

// Whole and half gigabytes from 1 GB up read as GB; the option value stays MB.
const memLabel = (mb: number): string => (mb >= 1024 && mb % 512 === 0 ? `${mb / 1024} GB` : `${mb} MB`);

// A size can only go as high as the administrator's value, which is itself an
// option even when it is not one of the usual steps. Without one, `max` (the
// account's own bound) caps the steps.
const numOpts = (vals: number[], suffix = "", ceiling: number | null = null, max?: number, fmt?: (v: number) => string) => {
  const steps =
    ceiling == null
      ? vals.filter((v) => max == null || v <= max)
      : [...new Set([...vals.filter((v) => v <= ceiling), ceiling])].sort((a, b) => a - b);
  return [
    { label: ceiling == null ? "Pool default" : "Administrator's value", value: -1 },
    ...steps.map((v) => ({ label: fmt ? fmt(v) : `${v}${suffix}`, value: v })),
  ];
};
const toNum = (v: number): number | null => (v < 0 ? null : v);
const fromNum = (n: number | null): number => (n == null ? -1 : n);

export const UserPHPOpcacheCard = () => {
  const qc = useQueryClient();
  const [version, setVersion] = useState<string>("");
  const [saving, setSaving] = useState(false);
  const [resetting, setResetting] = useState(false);
  const [form, setForm] = useState<Values | null>(null);

  const { data: tuning } = useQuery<Tuning>({
    queryKey: ["me-php-pool-tuning"],
    queryFn: async () => (await apiClient.get<Tuning>("/me/php-pool-tuning")).data,
  });
  const pools = tuning?.pools ?? [];
  useEffect(() => {
    if (!version && pools.length > 0) {
      setVersion((pools.find((p) => p.is_default) ?? pools[0]).php_version);
    }
  }, [pools, version]);

  const { data, isLoading } = useQuery<Opcache>({
    queryKey: ["me-php-opcache", version],
    enabled: !!version,
    queryFn: async () =>
      (await apiClient.get<Opcache>(`/me/php-opcache?php_version=${encodeURIComponent(version)}`)).data,
  });
  useEffect(() => {
    if (data) setForm(Object.fromEntries(valueKeys.map((k) => [k, data.tenant[k] ?? null])) as Values);
  }, [data]);

  const patch = (p: Partial<Values>) => setForm((f) => (f ? { ...f, ...p } : f));
  const admin = data?.admin;
  // A field the administrator set that is not a size cannot be changed here;
  // the save leaves it out, so it stays as the administrator set it.
  const byAdmin = (k: keyof Values) => admin != null && adminOnlyKeys.includes(k as FlagKey | PlainKey) && admin[k] != null;
  const ceiling = (k: SizeKey): number | null => admin?.[k] ?? null;
  const adminNote = (k: keyof Values, unit = ""): string | undefined => {
    const v = admin?.[k];
    if (v == null) return undefined;
    const shown = typeof v === "boolean" ? (v ? "On" : "Off") : `${v}${unit}`;
    return byAdmin(k) ? `Set by your administrator: ${shown}` : `Your administrator allows up to ${shown}`;
  };

  const save = async () => {
    if (!form) return;
    setSaving(true);
    try {
      const body: Partial<Values> = { ...form };
      for (const k of valueKeys) if (byAdmin(k)) body[k] = null;
      await apiClient.put("/me/php-opcache", { ...body, php_version: version });
      feedback.message.success(`OPcache/JIT saved — FPM restarted for PHP ${version}`);
      qc.invalidateQueries({ queryKey: ["me-php-opcache", version] });
    } catch (err) {
      const e = err as { response?: { data?: { detail?: string; error?: string } } };
      feedback.message.error(e.response?.data?.detail ?? e.response?.data?.error ?? "Failed to save OPcache settings");
    } finally {
      setSaving(false);
    }
  };

  const reset = async () => {
    setResetting(true);
    try {
      await apiClient.post("/me/php-opcache/reset", { php_version: version });
      feedback.message.success(`OPcache reset (FPM restarted for PHP ${version})`);
    } catch (err) {
      const e = err as { response?: { data?: { detail?: string; error?: string } } };
      feedback.message.error(e.response?.data?.detail ?? e.response?.data?.error ?? "Failed to reset OPcache");
    } finally {
      setResetting(false);
    }
  };

  // GH #1332 (lxsdevcode): lay the controls out in a responsive grid like the
  // Resource Limits section — 3 per row on desktop, collapsing to 2 / 1 columns
  // on narrower screens — instead of one scattered wrapping flex row.
  const Field = ({ label, hint, note, children }: { label: string; hint?: string; note?: string; children: React.ReactNode }) => (
    <div style={{ display: "flex", flexDirection: "column", gap: 2 }}>
      <Typography.Text strong>{label}</Typography.Text>
      {children}
      {note && <Typography.Text type="warning" style={{ fontSize: 12 }}>{note}</Typography.Text>}
      {hint && <Typography.Text type="secondary" style={{ fontSize: 12 }}>{hint}</Typography.Text>}
    </div>
  );
  const col = { xs: 24, sm: 12, lg: 8 };
  const sel = { width: "100%" as const };

  return (
    // GH #2251: no card of its own; the PHP Settings tab it sits in names it.
    <div>
      <Space direction="vertical" size="middle" style={{ width: "100%" }}>
        <Typography.Paragraph type="secondary" style={{ marginBottom: 0 }}>
          Per PHP version — these apply to every site you run on the selected
          version (OPcache is shared per FPM pool). Saving restarts that
          version&apos;s FPM master so the change takes effect.
        </Typography.Paragraph>

        <div>
          <Typography.Text strong>PHP version: </Typography.Text>
          <Select
            style={{ minWidth: 200 }}
            value={version || undefined}
            onChange={setVersion}
            options={pools.map((p) => ({
              value: p.php_version,
              label: p.is_default ? `${p.php_version} (default)` : p.php_version,
            }))}
          />
        </div>

        {isLoading || !form ? (
          <Spin />
        ) : (
          <>
            <Row gutter={[16, 16]}>
              <Col {...col}>
                <Field label="OPcache" note={adminNote("enable")}>
                  <Select style={sel} disabled={byAdmin("enable")} value={fromBool(byAdmin("enable") ? admin!.enable : form.enable)} onChange={(v) => patch({ enable: toBool(v) })} options={boolOpts} />
                </Field>
              </Col>
              <Col {...col}>
                <Field label="JIT" note={adminNote("jit_enabled")}>
                  <Select style={sel} disabled={byAdmin("jit_enabled")} value={fromBool(byAdmin("jit_enabled") ? admin!.jit_enabled : form.jit_enabled)} onChange={(v) => patch({ jit_enabled: toBool(v) })} options={boolOpts} />
                </Field>
              </Col>
              <Col {...col}>
                <Field label="JIT buffer size" note={adminNote("jit_buffer_size_mb", " MB")}>
                  <Select style={sel} value={fromNum(form.jit_buffer_size_mb)} onChange={(v) => patch({ jit_buffer_size_mb: toNum(v) })} options={numOpts([8, 16, 32, 64, 128, 256], " MB", ceiling("jit_buffer_size_mb"))} />
                </Field>
              </Col>
              <Col {...col}>
                <Field label="Memory" note={adminNote("memory_consumption_mb", " MB")}>
                  <Select style={sel} value={fromNum(form.memory_consumption_mb)} onChange={(v) => patch({ memory_consumption_mb: toNum(v) })} options={numOpts(memoryPresets, " MB", ceiling("memory_consumption_mb"), MEMORY_OWN_MAX_MB, memLabel)} />
                </Field>
              </Col>
              <Col {...col}>
                <Field label="Max accelerated files" note={adminNote("max_accelerated_files")}>
                  <Select style={sel} value={fromNum(form.max_accelerated_files)} onChange={(v) => patch({ max_accelerated_files: toNum(v) })} options={numOpts([10000, 20000, 50000, 100000], "", ceiling("max_accelerated_files"))} />
                </Field>
              </Col>
              <Col {...col}>
                <Field label="Validate timestamps" note={adminNote("validate_timestamps")}>
                  <Select style={sel} disabled={byAdmin("validate_timestamps")} value={fromBool(byAdmin("validate_timestamps") ? admin!.validate_timestamps : form.validate_timestamps)} onChange={(v) => patch({ validate_timestamps: toBool(v) })} options={boolOpts} />
                </Field>
              </Col>
              <Col {...col}>
                <Field label="Revalidate freq" note={adminNote("revalidate_freq", " s")} hint="How often OPcache checks files for changes (with timestamp validation on).">
                  <Select style={sel} disabled={byAdmin("revalidate_freq")} value={fromNum(byAdmin("revalidate_freq") ? admin!.revalidate_freq : form.revalidate_freq)} onChange={(v) => patch({ revalidate_freq: toNum(v) })} options={numOpts([0, 2, 5, 30, 60], " s")} />
                </Field>
              </Col>
            </Row>

            {(byAdmin("validate_timestamps") ? admin!.validate_timestamps : form.validate_timestamps) === false && (
              <Alert
                type="warning"
                showIcon
                message="Timestamp validation is off"
                description="Changes to your PHP files won't take effect until OPcache is reset. Use the Reset button after each deploy."
              />
            )}

            <Space>
              <Button type="primary" loading={saving} onClick={save}>Save</Button>
              <Button loading={resetting} onClick={reset}>Reset OPcache</Button>
            </Space>
          </>
        )}
      </Space>
    </div>
  );
};
