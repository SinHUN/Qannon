import { useEffect, useState } from "react";

type SnapshotState<T> = {
  data: T | null;
  failed: boolean;
  refreshing: boolean;
};

export function useSnapshot<T>(path: string | null, revision: number, autoRefresh: boolean | ((data: T) => boolean) = true) {
  const [state, setState] = useState<SnapshotState<T>>({
    data: null,
    failed: false,
    refreshing: true,
  });
  useEffect(() => {
    if (path === null) return;
    const url = path;
    const lifetime = new AbortController();
    let timer: number | undefined;
    let poll = autoRefresh === true;

    async function refresh() {
      setState((previous) => ({ ...previous, refreshing: true }));
      try {
        const response = await fetch(url, {
          cache: "no-store",
          credentials: "same-origin",
          mode: "same-origin",
          signal: AbortSignal.any([lifetime.signal, AbortSignal.timeout(3500)]),
        });
        if (!response.ok) throw new Error(`Snapshot request returned ${response.status}`);
        const data = (await response.json()) as T;
        if (!lifetime.signal.aborted) {
          if (typeof autoRefresh === "function") poll = autoRefresh(data);
          setState({ data, failed: false, refreshing: false });
        }
      } catch {
        if (!lifetime.signal.aborted) {
          setState((previous) => ({ ...previous, failed: true, refreshing: false }));
        }
      }

      if (poll && !lifetime.signal.aborted) timer = window.setTimeout(refresh, 5000);
    }

    void refresh();
    return () => {
      lifetime.abort();
      window.clearTimeout(timer);
    };
  }, [autoRefresh, path, revision]);

  return state;
}
