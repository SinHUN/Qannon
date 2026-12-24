import { createRoot } from "react-dom/client";
import { useState } from "react";
import type { ReactNode } from "react";
import { ContainerControls } from "./controls";
import type { ContainerAction } from "./controls";
import { NetworkOverview } from "./network";
import type { NetworkSnapshot } from "./network";
import { useSnapshot } from "./snapshot";
import { formatBytes, formatUptime } from "./runtime";
import type { Runtime } from "./runtime";
import "./style.css";

const routes = [
  { path: "/", title: "Overview", icon: "overview" },
  { path: "/system", title: "System", icon: "system" },
  { path: "/settings", title: "Settings", icon: "settings" },
] as const;
const page = routes.find(({ path }) => path === window.location.pathname) ?? routes[0];
const isSettings = page.path === "/settings";
const isOverview = page.path === "/";
document.title = `${page.title} · Qannon`;

const sampleClock = new Intl.DateTimeFormat("en", {
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hourCycle: "h23",
  timeZone: "UTC",
});

function pollContainerControls(data: Runtime) {
  return data.containerControls;
}

function App() {
  const [revision, setRevision] = useState(0);
  const overview = useSnapshot<{ runtime: Runtime; network: NetworkSnapshot }>(isOverview ? "/api/v1/overview" : null, revision);
  const runtime = useSnapshot<Runtime>(isOverview ? null : "/api/v1/runtime", revision, isSettings ? pollContainerControls : true);
  const { failed, refreshing } = isOverview ? overview : runtime;
  const data = isOverview ? overview.data?.runtime ?? null : runtime.data;
  const network = overview.data?.network ?? null;
  const [request, setRequest] = useState<{ action: ContainerAction; startedAt: string } | null>(null);
  const awaiting = request && request.startedAt === data?.startedAt ? request.action : null;
  const showNetwork = isOverview && network?.enabled === true;
  const [networkBusy, setNetworkBusy] = useState(false);
  const [networkError, setNetworkError] = useState<string | null>(null);
  const busy = networkBusy || (refreshing && !data);
  const observing = !failed && network?.observing === true;
  const refreshDisabled = busy || observing;
  const monitoringDisabled = busy || failed || (observing && !network.monitoring);

  async function sendNetworkAction(path: "refresh" | "monitoring/start" | "monitoring/stop", errorMessage: string) {
    setNetworkBusy(true);
    setNetworkError(null);
    try {
      const response = await fetch(`/api/v1/network/${path}`, {
        method: "POST",
        mode: "same-origin",
        signal: AbortSignal.timeout(3500),
      });
      if (response.status === 429) {
        const seconds = Number(response.headers.get("Retry-After"));
        const body = await response.json().catch(() => null);
        const reason = body?.reason === "rpc_cooldown" ? "RPC provider cooldown" :
          body?.reason === "local_budget" ? "Qannon request budget exhausted" : "Refresh temporarily unavailable";
        setNetworkError(seconds > 0 ? `${reason} · Try again in ${formatUptime(seconds)}` : reason);
      } else if (response.status === 409 && path === "monitoring/start") {
        setNetworkError("The TestNet observation blocked monitoring from starting");
      } else if (response.status !== 202) {
        setNetworkError(errorMessage);
      }
    } catch {
      setNetworkError(errorMessage);
    } finally {
      setNetworkBusy(false);
      setRevision((value) => value + 1);
    }
  }

  function refresh() {
    if (refreshDisabled) return;
    if (showNetwork && !failed) {
      void sendNetworkAction("refresh", "Could not start a network observation");
    } else {
      setRevision((value) => value + 1);
    }
  }

  function toggleMonitoring() {
    if (monitoringDisabled || !network) return;
    if (network.monitoring) {
      void sendNetworkAction("monitoring/stop", "Could not stop monitoring");
    } else {
      void sendNetworkAction("monitoring/start", "Could not start monitoring");
    }
  }

  return (
    <div className="shell">
      <a className="skip" href="#main">Skip to content</a>
      <aside className="sidebar">
        <a className="brand" href="/">
          <span className="mark" aria-hidden="true" />
          Qannon
        </a>
        <nav className="nav" aria-label="Primary">
          {routes.map(({ path, title, icon }) => (
            <a key={path} href={path} aria-current={page.path === path ? "page" : undefined}>
              <span className={`icon icon-${icon}`} aria-hidden="true" />
              {title}
            </a>
          ))}
        </nav>
      </aside>

      <main className="main" id="main" tabIndex={-1}>
        <div className="content">
          <header className="page-header">
            <h1>{page.title}</h1>
            {(!isSettings || (failed && !awaiting)) && (
              <div className="sample-tools">
                {!isSettings && data && (
                  <div className="sample">
                    <span>{failed ? "Last Qannon runtime sample" : "Qannon runtime sample"}</span>
                    <time className="mono" dateTime={data.sampledAt} title={new Date(data.sampledAt).toISOString()}>
                      {sampleClock.format(new Date(data.sampledAt))} UTC
                    </time>
                  </div>
                )}
                <button type="button" className="refresh" onClick={refresh} disabled={refreshDisabled}>
                  <span className="icon icon-refresh" aria-hidden="true" />
                  {isSettings ? "Retry" : "Refresh"}
                </button>
              </div>
            )}
          </header>

          {awaiting && (
            <p className="notice" role="status">
              {awaiting === "stop"
                ? "Stop requested for the Qannon container. Start it from Docker."
                : "Restart requested for the Qannon container."}
            </p>
          )}
          {failed && !awaiting && (
            <p className="notice" role="status">
              {data ? "Connection lost. Showing the last successful sample." : "Unable to reach Qannon."}
            </p>
          )}
          {!data && !failed && <p className="loading" role="status">{isSettings ? "Reading settings…" : "Reading runtime data…"}</p>}
          {data && isOverview && <RuntimeStrip data={data} />}
          {showNetwork && network && <NetworkOverview data={network} failed={failed} actionError={networkError}
            monitoringDisabled={monitoringDisabled} onToggleMonitoring={toggleMonitoring} />}
          {data && page.path === "/system" && <System data={data} />}
          {data && isSettings && (
            <div className="settings">
              {data.containerControls && !awaiting && !failed && (
                <section className="settings-container" aria-labelledby="qannon-container">
                  <h2 id="qannon-container">Qannon container</h2>
                  <ContainerControls restartReady={data.uptimeSeconds >= 10}
                    onAccepted={(action) => setRequest({ action, startedAt: data.startedAt })} />
                </section>
              )}
              <Details title="About"><Row label="Version">{data.version}</Row></Details>
            </div>
          )}
        </div>
      </main>
    </div>
  );
}

function RuntimeStrip({ data }: { data: Runtime }) {
  const { process } = data;
  return (
    <section className="runtime-strip" aria-label="Qannon runtime">
      <dl className="runtime-metrics">
        <Metric label="Uptime" value={formatUptime(data.uptimeSeconds)} />
        {process.cpuPercent !== undefined && (
          <Metric label="CPU usage" value={`${process.cpuPercent.toFixed(1)}%`} />
        )}
        {process.memoryBytes !== undefined && (
          <Metric label="Resident memory" value={formatBytes(process.memoryBytes)} />
        )}
        {process.cpuSeconds !== undefined && (
          <Metric label="CPU time" value={`${process.cpuSeconds.toFixed(2)} s`} />
        )}
      </dl>
    </section>
  );
}

function Metric({ label, value }: { label: string; value: string }) {
  return (
    <div>
      <dt>{label}</dt>
      <dd>{value}</dd>
    </div>
  );
}

function System({ data }: { data: Runtime }) {
  const { process, cgroups } = data;
  const { memory, cpu } = cgroups;
  return (
    <div className="system">
      <Details title="Application process">
        <Row label="Operating system" source="Go runtime">{data.os}</Row>
        <Row label="Architecture" source="Go runtime">{data.architecture}</Row>
        {process.cpuPercent !== undefined && (
          <Row label="CPU usage" source="getrusage · 100% = one logical CPU">{process.cpuPercent.toFixed(1)}%</Row>
        )}
        {process.cpuSeconds !== undefined && (
          <Row label="CPU time" source="getrusage · user and kernel">{process.cpuSeconds.toFixed(2)} s</Row>
        )}
        {process.memoryBytes !== undefined && (
          <Row label="Resident memory" source={`${process.memorySource} · approximate RSS`}>{formatBytes(process.memoryBytes)}</Row>
        )}
      </Details>

      {(memory || cpu) && (
        <Details title="Linux control groups">
          {memory?.usageBytes !== undefined && (
            <Row label="Memory usage" source={memory.version === 2 ? "cgroup v2 · memory.current" : "cgroup v1 · memory.usage_in_bytes"}>
              {formatBytes(memory.usageBytes)}
            </Row>
          )}
          {memory && (memory.limitIsMax || memory.limitBytes !== undefined) && (
            <Row label="Local memory limit" source={memory.version === 2 ? "cgroup v2 · memory.max" : "cgroup v1 · memory.limit_in_bytes"}>
              {memory.limitBytes === undefined ? "No local limit" : formatBytes(memory.limitBytes)}
            </Row>
          )}
          {cpu && (
            <Row label="Local CPU quota" source={cpu.version === 2 ? "cgroup v2 · cpu.max" : "cgroup v1 · cpu.cfs_quota_us / cpu.cfs_period_us"}>
              {cpu.quotaCores === undefined ? "No local quota" : `${cpu.quotaCores.toLocaleString("en")} CPU`}
            </Row>
          )}
        </Details>
      )}
    </div>
  );
}

function Details({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="details">
      <h2>{title}</h2>
      <dl className="detail-list">{children}</dl>
    </section>
  );
}

function Row({ label, source, children }: { label: string; source?: string; children: ReactNode }) {
  return (
    <div className="detail-row">
      <dt>{label}{source && <small>{source}</small>}</dt>
      <dd>{children}</dd>
    </div>
  );
}

const root = document.getElementById("root");
if (!root) throw new Error("Missing Qannon application root");
createRoot(root).render(<App />);
