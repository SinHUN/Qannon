import { useEffect, useState } from "react";
import { formatUptime } from "./runtime";

const dataIssues = {
  pending: "Waiting for a network sample",
  unavailable: "RPC request failed",
  timeout: "RPC timeout",
  rate_limited: "RPC rate limit",
  limit_exceeded: "RPC limit exceeded",
  rpc_error: "RPC request rejected",
  budget_wait: "Waiting for RPC request budget",
  invalid_response: "Invalid RPC response",
  wrong_chain: "Unexpected Chain ID",
  head_regressed: "RPC reported an older head",
  missing_block: "Requested block unavailable",
  invalid_block: "Invalid block data",
  head_inconsistent: "Conflicting block data",
  incomparable_blocks: "No interval within 60 s",
};

type MonitoringSchedule = { remainingMs: number; totalMs: number };

export type NetworkSnapshot = {
  enabled: boolean;
  name: string;
  chainId?: number;
  rpc?: { httpStatus?: number; responseTimeMs?: number; issue?: keyof typeof dataIssues };
  knownNodes?: { label: string; firstSeen: string; lastSeen: string }[];
  nodeHistoryError?: boolean;
  dataStatus: keyof typeof dataIssues | "valid";
  progress: "unobserved" | "observed" | "advanced" | "unchanged" | "recovered";
  observing: boolean;
  monitoring: boolean;
  monitoringSchedule?: MonitoringSchedule;
  observationElapsed: number;
  block?: { height: string; explorer: string };
  blockAgeSeconds?: number;
  blockStale: boolean;
  averageBlockSeconds?: number;
  blockTimeIntervals?: number;
  blockTimeIssue?: keyof typeof dataIssues;
  blockTimeStale?: boolean;
  lastSuccessfulAt?: string;
};

const clock = new Intl.DateTimeFormat("en", {
  dateStyle: "medium",
  timeStyle: "medium",
  timeZone: "UTC",
  hourCycle: "h23",
});

export function NetworkOverview({ data, failed, actionError, monitoringDisabled, onToggleMonitoring }: {
  data: NetworkSnapshot;
  failed: boolean;
  actionError: string | null;
  monitoringDisabled: boolean;
  onToggleMonitoring: () => void;
}) {
  const { rpc, dataStatus } = data;
  const transportIssue = dataStatus === "unavailable" || dataStatus === "timeout" || dataStatus === "rate_limited" ||
    dataStatus === "limit_exceeded" || dataStatus === "rpc_error";
  const rpcIssue = rpc?.httpStatus === 429 ? "RPC provider rate limit (HTTP 429)" :
    rpc?.httpStatus && rpc.httpStatus !== 200 ? `HTTP ${rpc.httpStatus}` :
    rpc?.issue === "timeout" ? "Timed out" :
    rpc?.issue === "unavailable" && !rpc.httpStatus ? "Unreachable" :
    rpc?.issue ? dataIssues[rpc.issue] :
    rpc?.responseTimeMs === undefined && transportIssue ? (dataStatus === "timeout" ? "Timed out" : "Unreachable") : undefined;
  const notice = actionError ?? (!failed && !data.observing && dataStatus !== "valid" && !(transportIssue && rpcIssue)
    ? dataIssues[dataStatus] : undefined);

  return (
    <section className="network-overview" aria-labelledby="network-overview">
      <header className="network-header">
        <div>
          <h2 id="network-overview">Network Overview</h2>
          <p>
            <span>{data.name}</span>
            {data.chainId !== undefined && <span>Chain ID <b>{data.chainId}</b></span>}
          </p>
        </div>
        <button className="refresh" type="button" onClick={onToggleMonitoring} disabled={monitoringDisabled}>
          {data.monitoring ? "Stop monitoring" : "Start monitoring"}
        </button>
      </header>
      {data.observing && !failed && (
        <div className="network-progress">
          <div><span>Observing TestNet</span><span className="mono">{data.observationElapsed} / 60 s</span></div>
          <progress aria-label="Network observation" value={data.observationElapsed} max={60} />
        </div>
      )}
      {data.monitoring && !data.observing && !failed && <MonitoringProgress schedule={data.monitoringSchedule} />}
      <div className="network-summary">
        <NetworkReading data={data} localFailure={failed} rpcIssue={rpcIssue} />
        {notice && <p className="network-notice" role="status">{notice}{!actionError && data.lastSuccessfulAt && " · Last valid sample"}</p>}
      </div>
      {data.nodeHistoryError && <p className="network-notice" role="status">RPC node history could not be saved.</p>}
      {!!data.knownNodes?.length && (
        <table className="network-nodes">
          <caption>Observed RPC nodes</caption>
          <thead>
            <tr><th scope="col">Node</th><th scope="col">First Seen</th><th scope="col">Last Seen</th></tr>
          </thead>
          <tbody>
            {data.knownNodes.map((node) => (
              <tr key={node.label}>
                <th scope="row">{node.label}</th>
                <td><time dateTime={node.firstSeen}>{clock.format(new Date(node.firstSeen))} UTC</time></td>
                <td><time dateTime={node.lastSeen}>{clock.format(new Date(node.lastSeen))} UTC</time></td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  );
}

function MonitoringProgress({ schedule }: { schedule: MonitoringSchedule | undefined }) {
  const [countdown, setCountdown] = useState<{ schedule: MonitoringSchedule; remainingMs: number }>();

  useEffect(() => {
    if (!schedule || schedule.remainingMs === 0) return;
    const received = performance.now();
    const timer = window.setInterval(() => {
      const remainingMs = Math.max(0, schedule.remainingMs - (performance.now() - received));
      setCountdown({ schedule, remainingMs });
      if (remainingMs === 0) window.clearInterval(timer);
    }, 1000);
    return () => window.clearInterval(timer);
  }, [schedule]);

  const remainingMs = countdown && countdown.schedule === schedule ? countdown.remainingMs : schedule?.remainingMs ?? 0;
  const waiting = schedule !== undefined && remainingMs > 0;
  const label = waiting ? "Next network sample" : schedule ? "Sample due" : "Sampling TestNet";
  const remaining = waiting ? formatUptime(Math.ceil(remainingMs / 1000)) : undefined;

  return (
    <div className="network-progress">
      <div>
        <span>{label}</span>
        {remaining && <span className="mono">in {remaining}</span>}
      </div>
      <progress aria-label={label} aria-valuetext={remaining && `${remaining} remaining`}
        max={waiting ? schedule.totalMs : undefined} value={waiting ? schedule.totalMs - remainingMs : undefined} />
    </div>
  );
}

function NetworkReading({ data, localFailure, rpcIssue }: {
  data: NetworkSnapshot;
  localFailure: boolean;
  rpcIssue: string | undefined;
}) {
  const { rpc, block, blockAgeSeconds, averageBlockSeconds, lastSuccessfulAt, dataStatus } = data;
  const responseTime = rpc?.responseTimeMs;
  const blockTimeIssue = data.blockTimeIssue ? dataIssues[data.blockTimeIssue] : "Insufficient samples";
  const progress = data.progress === "recovered" ? "New head confirmed" :
    data.progress === "advanced" ? "Head advanced" :
    data.progress === "unchanged" ? "Head unchanged" : undefined;

  return (
    <div className="network-reading">
      <dl className="network-head">
        <dt>
          Latest observed block
          {blockAgeSeconds !== undefined && (
            <span className="network-age" title={data.monitoring ? undefined : "Age at the last successful sample"}>
              {" "}(Age: {formatUptime(blockAgeSeconds)})
            </span>
          )}
          {data.blockStale && <span className="network-stale"> Stale</span>}
        </dt>
        <dd className="network-height">{block ? BigInt(block.height).toLocaleString("en") : "—"}</dd>
        {block && (
          <dd className="network-head-detail">
            <a href={block.explorer} target="_blank" rel="noopener noreferrer">View on QANscan <span aria-hidden="true">↗</span></a>
            {dataStatus === "valid" && !localFailure && progress && <span>{progress}</span>}
          </dd>
        )}
      </dl>
      <dl className="network-metrics">
        <div>
          <dt>Average block time</dt>
          <dd>{averageBlockSeconds === undefined
            ? data.observing || !data.lastSuccessfulAt ? "—" : blockTimeIssue
            : `${averageBlockSeconds.toFixed(1)} s`}</dd>
          {(data.blockTimeStale || data.blockTimeIntervals === 1) && (
            <dd className="network-interval-note">
              {data.blockTimeStale ? "Last measured" : "1 interval"}
            </dd>
          )}
        </div>
        <div>
          <dt>RPC response time</dt>
          <dd className={rpcIssue ? "rpc-issue" : undefined}>
            {rpcIssue ?? (responseTime === undefined ? "—" : `${responseTime} ms`)}
          </dd>
        </div>
        <div className="network-sample">
          <dt>Last successful network sample</dt>
          <dd>{lastSuccessfulAt ? <time dateTime={lastSuccessfulAt}>{clock.format(new Date(lastSuccessfulAt))} UTC</time> : "—"}</dd>
        </div>
      </dl>
    </div>
  );
}
