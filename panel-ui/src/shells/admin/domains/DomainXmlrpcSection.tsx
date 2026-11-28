// Admin-only per-domain xmlrpc.php block: the admin's choice, never a default.
// A WordPress site installed through the panel starts blocked; any other
// domain (an imported site included) starts allowed.
import { Skeleton, Space, Switch, Typography } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { apiClient } from "../../../apiClient";
import { feedback } from "../../../lib/feedback";

type Resp = { domain_id: string; domain_name: string; blocked: boolean };

type Props = { domainId: string };

export const DomainXmlrpcSection = ({ domainId }: Props) => {
  const qc = useQueryClient();
  const key = ["domain-xmlrpc", domainId];
  const { data, isLoading, isError } = useQuery({
    queryKey: key,
    queryFn: async () => {
      const { data } = await apiClient.get<Resp>(`/domains/${domainId}/xmlrpc`);
      return data;
    },
    enabled: !!domainId,
  });

  const mut = useMutation({
    mutationFn: async (blocked: boolean) => {
      const { data } = await apiClient.put<Resp>(`/domains/${domainId}/xmlrpc`, { blocked });
      return data;
    },
    onSuccess: (resp) => {
      qc.setQueryData(key, resp);
      feedback.message.success(resp.blocked ? "xmlrpc.php is blocked" : "xmlrpc.php is allowed");
    },
    onError: () => feedback.message.error("Could not change the xmlrpc.php block"),
  });

  if (isLoading) return <Skeleton active paragraph={{ rows: 1 }} />;
  if (isError || !data) {
    return <Typography.Text type="danger">Could not read the xmlrpc.php setting.</Typography.Text>;
  }

  return (
    <Space direction="vertical" style={{ width: "100%" }} size="small">
      <Typography.Paragraph type="secondary" style={{ marginBottom: 0 }}>
        Answers every request for <code>/xmlrpc.php</code> with 403, so WordPress brute-force and
        pingback traffic never reaches PHP. Leave it off for a site that uses XML-RPC: the WordPress
        mobile app, Jetpack and some remote publishing tools need it.
      </Typography.Paragraph>
      <Space>
        <Switch
          checked={data.blocked}
          loading={mut.isPending}
          onChange={(next) => mut.mutate(next)}
          aria-label="Block xmlrpc.php"
        />
        <Typography.Text>{data.blocked ? "Blocked" : "Allowed"}</Typography.Text>
      </Space>
    </Space>
  );
};
