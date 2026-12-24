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
  head_regressed: "RPC repeatedly returned older blocks",
  missing_block: "Requested block unavailable",
  invalid_block: "Invalid block data",
  head_inconsistent: "Conflicting block data",
};

type MonitoringSchedule = { remainingMs: number; totalMs: number };

type RPCReading = {
  httpStatus?: number;
  responseTimeMs?: number;
  issue?: keyof typeof dataIssues;
  timing?: { phase: string; elapsedMs: number };
};

export type NetworkSnapshot = {
  enabled: boolean;
  name: string;
  chainId?: number;
  rpc?: RPCReading;
  chainRpc?: RPCReading;
  nodeRpc?: RPCReading;
  nodeCheckedAt?: string;
  nodeSuccessAgeSeconds?: number;
  repeatedNodeTimeout?: boolean;
  nodeLabel?: string;
  knownNodes?: { label: string; firstSeen: string; lastSeen: string }[];
  nodeHistoryError?: boolean;
  dataStatus: keyof typeof dataIssues | "valid";
  progress: "unobserved" | "observed" | "advanced" | "unchanged" | "recovered";
  observing: boolean;
  monitoring: boolean;
  monitoringSchedule?: MonitoringSchedule;
  block?: { height: string; explorer: string };
  blockAgeSeconds?: number;
  blockStale: boolean;
  headIssue?: keyof typeof dataIssues;
  repeatedHeadRegression?: boolean;
  sampleAgeSeconds?: number;
  averageBlockSeconds?: number;
  averageSampledAt?: string;
  blockTimeIntervals?: number;
  blockTimeStale?: boolean;
  lastSuccessfulAt?: string;
};

const clock = new Intl.DateTimeFormat("en", {
  dateStyle: "medium",
  timeStyle: "medium",
  timeZone: "UTC",
  hourCycle: "h23",
});

const phases: Record<string, string> = {
  connection: "connecting", dns: "DNS lookup", tcp: "TCP connection", tls: "TLS handshake",
  request: "sending request", first_byte: "waiting for response", headers: "reading headers", body: "reading body",
};

function timeoutMessage(rpc: RPCReading) {
  const phase = rpc.timing && phases[rpc.timing.phase];
  return phase ? `Timed out · ${phase}` : "Timed out";
}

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
  const rpcIssue = rpc?.issue === "timeout" ? timeoutMessage(rpc) :
    rpc?.httpStatus === 429 ? "RPC provider rate limit (HTTP 429)" :
    rpc?.httpStatus && rpc.httpStatus !== 200 ? `HTTP ${rpc.httpStatus}` :
    rpc?.issue === "unavailable" && !rpc.httpStatus ? "Unreachable" :
    rpc?.issue ? dataIssues[rpc.issue] :
    rpc && rpc.responseTimeMs === undefined && transportIssue ? (dataStatus === "timeout" ? "Timed out" : "Unreachable") : undefined;
  const sampleIssue = data.headIssue ?? (dataStatus === "valid" || dataStatus === "pending" ? undefined : dataStatus);
  const shownInResponseTime = rpcIssue && (sampleIssue === rpc?.issue || (transportIssue && sampleIssue === dataStatus));
  let notice = actionError;
  if (!notice && !failed && !data.observing) {
    if (sampleIssue === "head_regressed") {
      if (!data.block) notice = dataIssues.invalid_block;
      else if (data.repeatedHeadRegression) notice = dataIssues.head_regressed;
    } else if (sampleIssue && !shownInResponseTime) {
      notice = !data.chainId && !rpc && sampleIssue === "timeout" ? "Chain ID check timed out" : dataIssues[sampleIssue];
      if (!data.chainId && data.chainRpc?.issue === "timeout" && data.chainRpc.timing) {
        notice = `Chain ID check · ${timeoutMessage(data.chainRpc)}`;
      }
    } else if (!sampleIssue && data.blockStale) {
      notice = "Block height unchanged across multiple samples";
    }
  }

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
          <div><span>{data.chainId ? "Checking latest block" : "Checking chain ID"}</span></div>
          <progress aria-label="Network observation" />
        </div>
      )}
      {data.monitoring && !data.observing && !failed && <MonitoringProgress schedule={data.monitoringSchedule} />}
      {!data.nodeRpc && data.dataStatus === "pending" && !data.observing && !data.monitoring && !failed && (
        <p className="network-notice" role="status">Checking RPC node</p>
      )}
      <div className="network-summary">
        {data.nodeRpc && <NodeReading data={data} rpc={data.nodeRpc} />}
        {(data.block || data.rpc) && <NetworkReading data={data} localFailure={failed} rpcIssue={rpcIssue} />}
        {notice && (
          <p className={data.blockStale && !actionError ? "network-notice network-warning" : "network-notice"} role="status">
            {notice}{!actionError && sampleIssue && data.lastSuccessfulAt && " · Last valid sample"}
          </p>
        )}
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

function NodeReading({ data, rpc }: { data: NetworkSnapshot; rpc: RPCReading }) {
  const firstTimeout = rpc.issue === "timeout" && !data.repeatedNodeTimeout;
  const issue = rpc.issue === "timeout" ? (firstTimeout ? undefined : timeoutMessage(rpc)) :
    rpc.httpStatus && rpc.httpStatus !== 200 ? `HTTP ${rpc.httpStatus}` :
    rpc.issue ? dataIssues[rpc.issue] : undefined;
  return (
    <dl className="network-metrics node-reading">
      {data.nodeLabel && <div><dt>Responding node</dt><dd>{data.nodeLabel}</dd></div>}
      <div>
        <dt>Node RPC response time</dt>
        <dd className={issue ? "rpc-issue" : firstTimeout ? "network-sample-age" : undefined}>
          {firstTimeout ? (
            data.nodeSuccessAgeSeconds === undefined ? "No successful check yet" :
              `Last success · ${formatUptime(data.nodeSuccessAgeSeconds)} ago`
          ) : issue ?? (rpc.responseTimeMs === undefined ? "—" : `${rpc.responseTimeMs} ms`)}
        </dd>
      </div>
      {data.nodeCheckedAt && (
        <div className="network-sample">
          <dt>Last node check</dt>
          <dd><time dateTime={data.nodeCheckedAt}>{clock.format(new Date(data.nodeCheckedAt))} UTC</time></dd>
        </div>
      )}
    </dl>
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
  const progress = data.progress === "recovered" ? "New head confirmed" :
    data.progress === "advanced" ? "Head advanced" :
    data.progress === "unchanged" && !data.blockStale ? "Head unchanged" : undefined;

  return (
    <div className="network-reading">
      <dl className="network-head">
        <dt>
          Latest observed block
          {blockAgeSeconds !== undefined && (
            <span className="network-age">
              {" "}(Age at last sample: {formatUptime(blockAgeSeconds)})
            </span>
          )}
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
        {averageBlockSeconds !== undefined && (
          <div>
            <dt>Average block time</dt>
            <dd>{averageBlockSeconds.toFixed(1)} s</dd>
            {(data.blockTimeStale || data.blockTimeIntervals === 1) && (
              <dd className="network-interval-note">
                {data.blockTimeStale ? "Last measured" : "1 interval"}
                {data.blockTimeStale && data.averageSampledAt && (
                  <> · <time dateTime={data.averageSampledAt}>{clock.format(new Date(data.averageSampledAt))} UTC</time></>
                )}
              </dd>
            )}
          </div>
        )}
        <div>
          <dt>Block RPC response time</dt>
          <dd className={rpcIssue ? "rpc-issue" : undefined}>
            {rpcIssue ?? (responseTime === undefined ? "—" : `${responseTime} ms`)}
          </dd>
        </div>
        <div className="network-sample">
          <dt>Last successful block check</dt>
          <dd>
            {lastSuccessfulAt ? <time dateTime={lastSuccessfulAt}>{clock.format(new Date(lastSuccessfulAt))} UTC</time> : "—"}
            {lastSuccessfulAt && data.sampleAgeSeconds !== undefined && (
              <span className="network-sample-age"> · {formatUptime(data.sampleAgeSeconds)} ago</span>
            )}
          </dd>
        </div>
      </dl>
    </div>
  );
}
