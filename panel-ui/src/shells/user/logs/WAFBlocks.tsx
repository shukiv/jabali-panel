import { useState } from "react";
import { Alert, Select, Space, Table, Tag, Tooltip } from "antd";
import { useQuery } from "@tanstack/react-query";
import dayjs from "dayjs";
import relativeTime from "dayjs/plugin/relativeTime";

import { apiClient } from "../../../apiClient";
import { CollapsibleAlert } from "../../../components/CollapsibleAlert";
import { SearchableTableStringQ } from "../../../components/SearchableTable";
import { shortDateTimeSeconds } from "../../../utils/datetime";

dayjs.extend(relativeTime);

interface Rule {
  id: string;
  message: string;
}
interface WAFBlock {
  time: string;
  host: string;
  path: string;
  rules: Rule[];
  action: string;
}
interface WAFResponse {
  data: WAFBlock[];
  total: number;
  page: number;
  page_size: number;
  detect_hosts: string[];
  scan_capped: boolean;
  since_hours: number;
}

export function WAFBlocks({ domains }: { domains: { name: string }[] }) {
  const [host, setHost] = useState<string>();
  const [search, setSearch] = useState("");
  const [page, setPage] = useState(1);
  const query = useQuery({
    queryKey: ["logs", "waf-blocks", host ?? ""],
    queryFn: async () => {
      const qs = host ? `?${new URLSearchParams({ host })}` : "";
      return (await apiClient.get<WAFResponse>(`/logs/waf-blocks${qs}`)).data;
    },
    staleTime: 60_000,
    retry: false,
    refetchOnWindowFocus: false,
  });
  const data = query.data;
  const q = search.toLowerCase();
  const rows = (data?.data ?? []).filter((row) =>
    row.path.toLowerCase().includes(q) ||
    row.rules.some((rule) => rule.id.includes(q) || rule.message.toLowerCase().includes(q)),
  );
  const hosts = [...new Set(domains.flatMap((domain) => [
    domain.name.toLowerCase(), `www.${domain.name.toLowerCase()}`,
  ]))].sort();

  return (
    <Space direction="vertical" size="middle" style={{ width: "100%" }}>
      <Select
        aria-label="Filter WAF blocks by domain"
        placeholder="All domains"
        allowClear
        showSearch
        value={host}
        options={hosts.map((value) => ({ value, label: value }))}
        onChange={(value: string | undefined) => { setHost(value); setPage(1); }}
        style={{ minWidth: 240, maxWidth: "100%" }}
      />
      {query.isError ? (
        <Alert type="error" showIcon title="Couldn't read the WAF log right now. Try again in a minute." />
      ) : (
        <>
          {data?.detect_hosts.map((detectHost) => (
            <CollapsibleAlert
              key={detectHost}
              storageKey={`logs.waf.detect.${detectHost}`}
              type="info"
              showIcon
              title={`Detection-only is on for ${detectHost}: requests that match the WAF's general rules are not blocked, so they don't appear here. Blocks from virtual patches still apply and still appear.`}
            />
          ))}
          {data?.scan_capped && (
            <CollapsibleAlert
              storageKey="logs.waf.scan-capped"
              type="info"
              showIcon
              title="This server keeps only its most recent WAF events, so older blocks may be missing."
            />
          )}
          <SearchableTableStringQ<WAFBlock>
            rowKey={(row) => `${row.time}:${row.host}:${row.path}:${data?.data.indexOf(row)}`}
            loading={query.isLoading}
            dataSource={rows}
            searchPlaceholder="Search paths or rules…"
            onSearchChange={(value) => { setSearch(value); setPage(1); }}
            pagination={{ current: page, pageSize: 20, total: rows.length, showSizeChanger: false, onChange: setPage }}
            scroll={{ x: "max-content" }}
            locale={{ emptyText: data?.data.length ? "No matching blocked requests." : data?.scan_capped
              ? "No blocked requests found in the server's recent WAF events."
              : "No recent blocked requests." }}
          >
            <Table.Column<WAFBlock>
              key="time" dataIndex="time" title="Time"
              render={(value: string) => <Tooltip title={`${shortDateTimeSeconds(value)} · ${value} (UTC)`}><time dateTime={value}>{dayjs(value).fromNow()}</time></Tooltip>}
            />
            <Table.Column key="host" dataIndex="host" title="Domain" />
            <Table.Column key="path" dataIndex="path" title="Path" />
            <Table.Column<WAFBlock>
              key="rules" dataIndex="rules" title="Rules"
              render={(rules: Rule[]) => rules.map((rule) => <Tooltip key={rule.id} title={rule.message}><Tag>{rule.id}</Tag></Tooltip>)}
            />
            <Table.Column key="action" dataIndex="action" title="Action" />
          </SearchableTableStringQ>
        </>
      )}
    </Space>
  );
}
