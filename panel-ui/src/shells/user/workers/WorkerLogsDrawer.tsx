// WorkerLogsDrawer — the last lines of a worker's journal, as plain text.
// The log is the worker's own output, so it is only ever a text node in a <pre>.
import { Button, Drawer, Grid, Skeleton, Space, Typography, Alert } from "antd";
import { useTranslation } from "react-i18next";

import { ReloadOutlined } from "@icons";
import { Timestamp } from "../../../components/Timestamp";
import { WORKER_LOG_LINES, useWorkerLogs, type Worker } from "../../../hooks/useWorkers";
import { workerErrorMessage } from "./workerErrors";

interface Props {
  worker: Worker | null;
  onClose: () => void;
}

const LogsBody = ({ worker }: { worker: Worker }) => {
  const { t } = useTranslation();
  const logs = useWorkerLogs(worker.id);
  return (
    <>
      <Space style={{ marginBottom: 12 }} wrap>
        <Button icon={<ReloadOutlined />} onClick={() => void logs.refetch()} loading={logs.isFetching}>
          {t("workers.logs.refresh")}
        </Button>
        {logs.dataUpdatedAt > 0 && (
          <Typography.Text type="secondary">
            {t("workers.logs.fetched")} <Timestamp value={logs.dataUpdatedAt} seconds />
          </Typography.Text>
        )}
      </Space>
      {logs.isError && <Alert type="error" showIcon message={workerErrorMessage(logs.error, t)} style={{ marginBottom: 12 }} />}
      {logs.isLoading ? (
        <Skeleton active />
      ) : (
        <pre
          style={{ margin: 0, padding: 12, maxHeight: "70vh", overflow: "auto", whiteSpace: "pre-wrap", wordBreak: "break-all", fontSize: 12 }}
        >
          {logs.data || t("workers.logs.empty", { lines: WORKER_LOG_LINES })}
        </pre>
      )}
    </>
  );
};

export const WorkerLogsDrawer = ({ worker, onClose }: Props) => {
  const { t } = useTranslation();
  const screens = Grid.useBreakpoint();
  const isDesktop = screens.lg ?? (typeof window !== "undefined" ? window.innerWidth >= 992 : true);
  return (
    <Drawer
      title={t("workers.logs.title", { name: worker?.name ?? "" })}
      open={!!worker}
      onClose={onClose}
      width={isDesktop ? 800 : undefined}
      destroyOnClose
    >
      {worker && <LogsBody worker={worker} />}
    </Drawer>
  );
};
