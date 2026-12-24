import { expect, test } from "@playwright/test";

test.use({ timezoneId: "America/Los_Angeles" });

test("two tabs share observation progress, results and monitoring state", async ({ context, page, baseURL }) => {
  test.setTimeout(25_000);
  const origin = new URL(baseURL!).origin;
  const externalRequests: string[] = [];
  context.on("request", (request) => {
    if (new URL(request.url()).origin !== origin) externalRequests.push(request.url());
  });

  const sampledAt = "2026-12-20T16:52:07Z";
  const snapshot = {
    enabled: true,
    name: "QAN TestNet",
    chainId: 1121,
    rpc: { httpStatus: 200, responseTimeMs: 141 },
    knownNodes: [{ label: "node-1-0", firstSeen: "2026-12-19T16:52:07Z", lastSeen: sampledAt }],
    dataStatus: "valid",
    progress: "advanced",
    block: {
      height: "4480800",
      timestamp: "2026-12-20T16:52:02Z",
      explorer: "https://testnet.qanscan.com/block/4480800",
    },
    blockAgeSeconds: 5,
    sampleAgeSeconds: 12,
    blockStale: false,
    averageBlockSeconds: 6,
    lastSuccessfulAt: sampledAt,
  };
  const runtime = await (await page.request.get("/api/v1/runtime")).json();
  let reading: object = { ...snapshot, observing: true };
  let monitoring = false;
  const commands: string[] = [];
  await context.route("**/api/v1/overview", (route) => route.fulfill({
    json: { runtime, network: { ...reading, monitoring } },
  }));
  await context.route("**/api/v1/network/monitoring/*", (route) => {
    expect(route.request().method()).toBe("POST");
    const action = new URL(route.request().url()).pathname.split("/").at(-1)!;
    commands.push(action);
    monitoring = action === "start";
    return route.fulfill({ status: 202 });
  });
  const second = await context.newPage();
  await second.setViewportSize({ width: 375, height: 812 });
  await Promise.all([page.goto("/"), second.goto("/")]);

  for (const tab of [page, second]) {
    const section = tab.getByRole("region", { name: "Network Overview" });
    await expect(section.getByText("QAN TestNet")).toBeVisible();
    await expect(section.getByText("Chain ID 1121")).toBeVisible();
    await expect(section.getByText("4,480,800")).toBeVisible();
    await expect(section.getByText("Latest observed block (Age at last sample: 5s)")).toBeVisible();
    await expect(section.locator(".network-sample dd")).toContainText("16:52:07 UTC · 12s ago");
    await expect(section.getByText("6.0 s", { exact: true })).toBeVisible();
    await expect(section.getByText("141 ms", { exact: true })).toBeVisible();
    await expect(section.getByText("RPC availability", { exact: true })).toHaveCount(0);
    await expect(section.getByText("node-1-0", { exact: true })).toBeVisible();
    await expect(section.getByText("Head advanced")).toBeVisible();
    await expect(section.getByRole("progressbar", { name: "Network observation" })).not.toHaveAttribute("value");
    await expect(tab.getByRole("button", { name: "Check block" })).toHaveCount(0);
    await expect(section.getByRole("button", { name: "Start monitoring" })).toHaveAttribute("disabled", "");
    await expect(section.getByRole("link", { name: "View on QANscan" })).toHaveAttribute("href", snapshot.block.explorer);
  }

  reading = {
    ...snapshot, observing: false,
    dataStatus: "missing_block", blockAgeSeconds: 50, blockStale: true,
    rpc: { httpStatus: 200, responseTimeMs: 80 },
    knownNodes: [...snapshot.knownNodes, { label: "node-6-0", firstSeen: sampledAt, lastSeen: sampledAt }],
  };
  for (const tab of [page, second]) {
    const section = tab.getByRole("region", { name: "Network Overview" });
    await expect(section.getByRole("status")).toHaveText("Requested block unavailable · Last valid sample", { timeout: 8000 });
    await expect(section.getByText("4,480,800")).toBeVisible();
    await expect(section.getByText("80 ms", { exact: true })).toBeVisible();
    const history = section.getByRole("table", { name: "Observed RPC nodes" });
    await expect(history.getByRole("columnheader", { name: "First Seen" })).toBeVisible();
    await expect(history.getByRole("columnheader", { name: "Last Seen" })).toBeVisible();
    await expect(history.getByRole("rowheader", { name: "node-1-0" })).toBeVisible();
    await expect(history.getByRole("rowheader", { name: "node-6-0" })).toBeVisible();
    await expect(section.getByText("Stale", { exact: true })).toHaveCount(0);
    await expect(section.locator(".network-sample time")).toHaveAttribute("datetime", sampledAt);
    await expect(section.getByText("Head advanced")).toHaveCount(0);
    await expect(section.getByRole("progressbar")).toHaveCount(0);
    await expect(tab.getByRole("button", { name: "Check block" })).toHaveCount(0);
  }
  expect(await second.evaluate(() => document.documentElement.scrollWidth)).toBe(375);
  await page.getByRole("button", { name: "Start monitoring" }).click();
  await expect(page.getByRole("button", { name: "Stop monitoring" })).toBeVisible();
  await expect(second.getByRole("button", { name: "Stop monitoring" })).toBeVisible({ timeout: 8000 });
  reading = {
    ...reading, dataStatus: "valid", progress: "recovered", blockTimeStale: true,
    observing: true, averageSampledAt: sampledAt,
  };
  await second.reload();
  await expect(second.getByRole("progressbar")).toBeVisible();
  await expect(second.getByText("New head confirmed")).toBeVisible();
  await expect(second.locator(".network-interval-note")).toContainText("Last measured · Dec 20, 2026, 16:52:07 UTC");
  await expect(second.getByRole("button", { name: "Stop monitoring" })).toBeEnabled();
  await second.getByRole("button", { name: "Stop monitoring" }).click();
  await expect(second.getByRole("button", { name: "Start monitoring" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Start monitoring" })).toBeVisible({ timeout: 8000 });
  expect(commands).toEqual(["start", "stop"]);
  expect(externalRequests).toEqual([]);
});

test("separates block age from sample freshness and warns only on failed or repeated reads", async ({ page }) => {
  const runtime = await (await page.request.get("/api/v1/runtime")).json();
  const sample = {
    enabled: true, name: "QAN TestNet", observing: false, monitoring: true, progress: "advanced",
    dataStatus: "valid", blockStale: false, blockAgeSeconds: 65, sampleAgeSeconds: 40,
    lastSuccessfulAt: "2026-12-20T16:52:07Z",
    block: { height: "100", explorer: "https://testnet.qanscan.com/block/100" },
  };
  let reading: object = sample;
  await page.route("**/api/v1/overview", (route) => route.fulfill({ json: { runtime, network: reading } }));
  const section = page.getByRole("region", { name: "Network Overview" });
  const notice = section.getByRole("status");
  await page.goto("/");
  await expect(section.getByText("Latest observed block (Age at last sample: 1m 5s)")).toBeVisible();
  await expect(section.locator(".network-sample dd")).toContainText("16:52:07 UTC · 40s ago");
  await expect(section.getByText("Average block time", { exact: true })).toHaveCount(0);
  await expect(section.getByText("Insufficient samples", { exact: true })).toHaveCount(0);
  await expect(notice).toHaveCount(0);
  reading = { ...sample, dataStatus: "head_regressed", headIssue: "head_regressed", blockStale: true };
  await page.reload();
  await expect(section.getByText("100", { exact: true })).toBeVisible();
  await expect(notice).toHaveCount(0);
  reading = { ...reading, repeatedHeadRegression: true };
  await page.reload();
  await expect(notice).toHaveText("RPC repeatedly returned older blocks · Last valid sample");
  reading = { ...sample, progress: "unchanged", blockStale: true };
  await page.reload();
  await expect(notice).toHaveText("Block height unchanged across multiple samples");
  reading = { ...sample, monitoring: false, blockStale: true, blockAgeSeconds: 2, sampleAgeSeconds: 65,
    headIssue: "timeout", rpc: { httpStatus: 200, responseTimeMs: 120 } };
  await page.reload();
  await expect(section.getByText("Latest observed block (Age at last sample: 2s)")).toBeVisible();
  await expect(section.locator(".network-sample dd")).toContainText("16:52:07 UTC · 1m 5s ago");
  await expect(notice).toHaveText("RPC timeout · Last valid sample");
  reading = {
    ...sample, monitoring: false, dataStatus: "timeout", headIssue: "timeout", blockStale: true,
    blockAgeSeconds: 0, sampleAgeSeconds: 19, rpc: { issue: "timeout" },
  };
  await page.reload();
  await expect(section.getByText("Latest observed block (Age at last sample: 0s)")).toBeVisible();
  await expect(section.getByText("Timed out", { exact: true })).toBeVisible();
  await expect(section.locator(".network-sample dd")).toContainText("16:52:07 UTC · 19s ago");
  await expect(notice).toHaveCount(0);
});

test("counts down to the scheduled sample and follows changes to the schedule", async ({ page }) => {
  const runtime = await (await page.request.get("/api/v1/runtime")).json();
  await page.clock.install({ time: new Date("2026-12-20T16:52:07Z") });
  await page.clock.pauseAt(new Date("2026-12-20T16:52:10Z"));
  let monitoring = false;
  let schedule: { remainingMs: number; totalMs: number } | undefined = { remainingMs: 40000, totalMs: 45000 };
  await page.route("**/api/v1/overview", (route) => route.fulfill({ json: {
    runtime,
    network: {
      enabled: true, name: "QAN TestNet", progress: "observed", observing: false,
      blockStale: false, dataStatus: "valid", monitoring, monitoringSchedule: monitoring ? schedule : undefined,
    },
  } }));
  await page.route("**/api/v1/network/monitoring/*", (route) => {
    monitoring = route.request().url().endsWith("/start");
    return route.fulfill({ status: 202 });
  });
  await page.goto("/");
  const section = page.getByRole("region", { name: "Network Overview" });
  const bar = section.getByRole("progressbar", { name: "Next network sample" });
  await expect(section.getByRole("progressbar")).toHaveCount(0);
  await section.getByRole("button", { name: "Start monitoring" }).click();
  await expect(bar).toHaveAttribute("value", "5000");
  await expect(section.getByText("in 40s", { exact: true })).toBeVisible();
  await page.clock.runFor(2000);
  await expect(section.getByText("in 38s", { exact: true })).toBeVisible();

  schedule = { remainingMs: 120000, totalMs: 120000 };
  await page.clock.runFor(3000);
  await expect(bar).toHaveAttribute("max", "120000");
  await expect(section.getByText("in 2m 0s", { exact: true })).toBeVisible();

  schedule = undefined;
  await page.clock.runFor(5000);
  await expect(section.getByRole("progressbar", { name: "Sampling TestNet" })).toBeVisible();
  await section.getByRole("button", { name: "Stop monitoring" }).click();
  await expect(section.getByRole("button", { name: "Start monitoring" })).toBeVisible();
  await expect(section.getByRole("progressbar")).toHaveCount(0);
});

test("Refresh reads local snapshots and both times remain in UTC", async ({ page }) => {
  let timestamp = "2026-12-20T16:52:07Z";
  let observations = 0;
  let overviewReads = 0;
  let separateReads = 0;
  const runtime = await (await page.request.get("/api/v1/runtime")).json();
  await page.clock.install({ time: new Date(timestamp) });
  await page.clock.pauseAt(new Date("2026-12-20T16:52:20Z"));
  await page.route(/\/api\/v1\/(runtime|network)$/, async (route) => {
    separateReads++;
    await route.continue();
  });
  await page.route("**/api/v1/overview", (route) => {
    overviewReads++;
    return route.fulfill({ json: {
      runtime: { ...runtime, sampledAt: timestamp },
      network: {
        enabled: true, name: "QAN TestNet", chainId: 1121, dataStatus: "valid",
        progress: "observed", observing: false, monitoring: false,
        blockStale: false, lastSuccessfulAt: timestamp, block: { height: "100", explorer: "https://testnet.qanscan.com/block/100" },
      },
    } });
  });
  await page.route("**/api/v1/network/refresh", (route) => {
    expect(route.request().method()).toBe("POST");
    observations++;
    return route.fulfill({ status: 202 });
  });
  await page.goto("/");

  const runtimeClock = page.locator(".sample time");
  const networkClock = page.getByRole("region", { name: "Network Overview" }).locator("time");
  await expect(page.getByText("Qannon runtime sample", { exact: true })).toBeVisible();
  await expect(runtimeClock).toHaveText("16:52:07 UTC");
  await expect(networkClock).toContainText("16:52:07 UTC");
  await page.clock.runFor(15000);
  expect(overviewReads).toBeGreaterThan(1);
  expect(separateReads).toBe(0);
  expect(observations).toBe(0);

  timestamp = "2026-12-20T16:52:12Z";
  await page.getByRole("button", { name: "Refresh" }).click();
  await expect(runtimeClock).toHaveText("16:52:12 UTC");
  await expect(networkClock).toContainText("16:52:12 UTC");
  await expect(page.getByRole("button", { name: "Check block" })).toHaveCount(0);
  expect(observations).toBe(0);
});

test("shows RPC failures in the latency field and hides an unverified chain ID", async ({ page }) => {
  const runtime = await (await page.request.get("/api/v1/runtime")).json();
  let reading: object = {};
  await page.route("**/api/v1/overview", (route) => route.fulfill({ json: {
    runtime,
    network: {
      enabled: true, name: "QAN TestNet", progress: "unobserved", observing: false,
      monitoring: false, blockStale: false, ...reading,
    },
  } }));
  const section = page.getByRole("region", { name: "Network Overview" });
  const responseTime = section.getByText("Block RPC response time", { exact: true }).locator("..").locator("dd");
  reading = { dataStatus: "timeout" };
  await page.goto("/");
  await expect(responseTime).toHaveCount(0);
  await expect(section.getByRole("status")).toHaveText("Chain ID check timed out");
  for (const [result, label] of [
    [{ dataStatus: "unavailable", rpc: {} }, "Unreachable"],
    [{ dataStatus: "timeout", rpc: {} }, "Timed out"],
    [{ dataStatus: "rate_limited", rpc: { httpStatus: 429, responseTimeMs: 80 } }, "RPC provider rate limit (HTTP 429)"],
    [{ dataStatus: "rate_limited", rpc: { httpStatus: 200, issue: "rate_limited" } }, "RPC rate limit"],
    [{ dataStatus: "valid", rpc: { issue: "timeout" } }, "Timed out"],
    [{ dataStatus: "valid", rpc: { httpStatus: 200, responseTimeMs: 0 } }, "0 ms"],
  ] as const) {
    reading = result;
    await page.goto("/");
    await expect(responseTime).toHaveText(label);
    await expect(section.getByRole("status")).toHaveCount(0);
    await expect(section.getByText(/Chain ID/)).toHaveCount(0);
    await expect(section.getByText("RPC availability", { exact: true })).toHaveCount(0);
  }
});

test("shows the responding node and its timing independently of block checks", async ({ page }) => {
  const runtime = await (await page.request.get("/api/v1/runtime")).json();
  let reading: object = { nodeLabel: "node-2-0", nodeRpc: { httpStatus: 200, responseTimeMs: 42 } };
  await page.route("**/api/v1/overview", (route) => route.fulfill({ json: {
    runtime,
    network: { enabled: true, name: "QAN TestNet", monitoring: true, dataStatus: "pending", ...reading },
  } }));
  await page.goto("/");
  const section = page.getByRole("region", { name: "Network Overview" });
  await expect(section.getByText("node-2-0", { exact: true })).toBeVisible();
  await expect(section.getByText("42 ms", { exact: true })).toBeVisible();
  await expect(section.getByText("Latest observed block")).toHaveCount(0);
  const nodeRpc = { issue: "timeout", timing: { phase: "first_byte", elapsedMs: 12000 } };
  reading = { nodeRpc };
  await page.reload();
  await expect(section.getByText("No successful check yet")).toBeVisible();
  reading = { nodeRpc, nodeSuccessAgeSeconds: 57 };
  await page.reload();
  await expect(section.getByText("Last success · 57s ago")).toBeVisible();
  await expect(section.locator(".rpc-issue")).toHaveCount(0);
  reading = { nodeRpc, nodeSuccessAgeSeconds: 129, repeatedNodeTimeout: true };
  await page.reload();
  await expect(section.getByText("Timed out · waiting for response")).toBeVisible();
  await expect(section.getByText("node-2-0", { exact: true })).toHaveCount(0);
});
