type CgroupMemory = {
  version: 1 | 2;
  usageBytes?: number;
  limitBytes?: number;
  limitIsMax?: boolean;
};

type CgroupCPU = {
  version: 1 | 2;
  quotaCores?: number;
};

export type Runtime = {
  version: string;
  containerControls: boolean;
  sampledAt: string;
  startedAt: string;
  uptimeSeconds: number;
  os: string;
  architecture: string;
  process: {
    cpuSeconds?: number;
    cpuPercent?: number;
    memoryBytes?: number;
    memorySource?: string;
  };
  cgroups: { memory?: CgroupMemory; cpu?: CgroupCPU };
};

export function formatBytes(bytes: number) {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 ** 2) return `${(bytes / 1024).toFixed(1)} KiB`;
  if (bytes < 1024 ** 3) return `${(bytes / 1024 ** 2).toFixed(1)} MiB`;
  return `${(bytes / 1024 ** 3).toFixed(2)} GiB`;
}

export function formatUptime(seconds: number) {
  const days = Math.floor(seconds / 86400);
  const hours = Math.floor((seconds % 86400) / 3600);
  const minutes = Math.floor((seconds % 3600) / 60);
  if (days) return `${days}d ${hours}h ${minutes}m`;
  if (hours) return `${hours}h ${minutes}m`;
  if (minutes) return `${minutes}m ${seconds % 60}s`;
  return `${seconds}s`;
}
