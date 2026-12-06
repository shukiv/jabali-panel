// Admin-only per-domain WAF detection-only switch. It covers the domain and
// www.<domain>; the state lives on the domain row, so delete, rename and
// re-add carry it. Turning it on lowers protection, so it asks first.
import { useState } from "react";
import { Alert, Popconfirm, Skeleton, Space, Switch, Typography } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { apiClient } from "../../../apiClient";
import { feedback } from "../../../lib/feedback";

type Applied = { changed: boolean; reloaded: boolean; skipped?: string };

type Resp = {
  domain_id: string;
  domain_name: string;
  detect: boolean;
  hosts: string[];
  applied?: Applied;
};

type Props = { domainId: string };

type ServerError = { response?: { status?: number; data?: { error?: string; message?: string } } };

const errorMessage = (err: unknown): string => {
  const e = err as ServerError;
  return e.response?.data?.message ?? e.response?.data?.error ?? (err as Error).message ?? "Could not change the WAF mode";
};

export const DomainWafModeSection = ({ domainId }: Props) => {
  const qc = useQueryClient();
  const key = ["domain-waf-mode", domainId];
  const [error, setError] = useState<string | null>(null);
  const [skipped, setSkipped] = useState<string | null>(null);
  const { data, isLoading, isError } = useQuery({
    queryKey: key,
    queryFn: async () => {
      const { data } = await apiClient.get<Resp>(`/domains/${domainId}/waf-mode`);
      return data;
    },
    enabled: !!domainId,
  });

  const mut = useMutation({
    mutationFn: async (detect: boolean) => {
      const { data } = await apiClient.put<Resp>(`/domains/${domainId}/waf-mode`, { detect });
      return data;
    },
    onSuccess: (resp) => {
      qc.setQueryData(key, resp);
      setError(null);
      setSkipped(resp.applied?.skipped ?? null);
      feedback.message.success(resp.detect ? "WAF detection-only is on" : "WAF blocking is restored");
    },
    onError: (err) => {
      setError(errorMessage(err));
      setSkipped(null);
    },
  });

  if (isLoading) return <Skeleton active paragraph={{ rows: 1 }} />;
  if (isError || !data) {
    return <Typography.Text type="danger">Could not read the WAF detection-only setting.</Typography.Text>;
  }

  const domainName = data.domain_name;

  return (
    <Space direction="vertical" style={{ width: "100%" }} size="small">
      <Typography.Paragraph type="secondary" style={{ marginBottom: 0 }}>
        Detection-only for {domainName} and www.{domainName}: requests that match the WAF&apos;s general rules
        (OWASP CRS) are not blocked. Virtual patches still block, and IP bans still apply. While it is on,
        CrowdSec records no event for those general-rule matches, so this domain&apos;s WAF log and WAF
        exclusions show nothing for them.
      </Typography.Paragraph>
      {error && <Alert type="error" showIcon message={error} />}
      {skipped && (
        <Alert
          type="info"
          showIcon
          message="CrowdSec is not installed on this server: the setting is saved and applies once it is."
        />
      )}
      <Space>
        <Popconfirm
          title="Put this domain in WAF detection-only?"
          description="Requests that match the WAF's general rules will not be blocked."
          okText="Turn on"
          cancelText="Cancel"
          disabled={data.detect}
          onConfirm={() => mut.mutate(true)}
        >
          <Switch
            checked={data.detect}
            loading={mut.isPending}
            onChange={(next) => {
              if (!next) mut.mutate(false);
            }}
            aria-label="WAF detection-only"
          />
        </Popconfirm>
        <Typography.Text>{data.detect ? "Detection-only" : "Blocking"}</Typography.Text>
      </Space>
    </Space>
  );
};