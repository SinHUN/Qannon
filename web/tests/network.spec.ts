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
    blockStale: false,
    averageBlockSeconds: 6,
    lastSuccessfulAt: sampledAt,
  };
  const runtime = await (await page.request.get("/api/v1/runtime")).json();
  let reading: object = { ...snapshot, observing: true, observationElapsed: 35 };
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
    await expect(section.getByText("Latest observed block (Age: 5s)")).toBeVisible();
    await expect(section.getByText("6.0 s", { exact: true })).toBeVisible();
    await expect(section.getByText("141 ms", { exact: true })).toBeVisible();
    await expect(section.getByText("RPC availability", { exact: true })).toHaveCount(0);
    await expect(section.getByText("node-1-0", { exact: true })).toBeVisible();
    await expect(section.getByText("Head advanced")).toBeVisible();
    await expect(section.getByRole("progressbar", { name: "Network observation" })).toHaveAttribute("value", "35");
    await expect(tab.getByRole("button", { name: "Refresh" })).toHaveAttribute("disabled", "");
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
    await expect(section.getByText("Stale", { exact: true })).toBeVisible();
    await expect(section.locator(".network-sample time")).toHaveAttribute("datetime", sampledAt);
    await expect(section.getByText("Head advanced")).toHaveCount(0);
    await expect(section.getByRole("progressbar")).toHaveCount(0);
    await expect(tab.getByRole("button", { name: "Refresh" })).toBeEnabled();
  }
  expect(await second.evaluate(() => document.documentElement.scrollWidth)).toBe(375);
  await page.getByRole("button", { name: "Start monitoring" }).click();
  await expect(page.getByRole("button", { name: "Stop monitoring" })).toBeVisible();
  await expect(second.getByRole("button", { name: "Stop monitoring" })).toBeVisible({ timeout: 8000 });
  reading = {
    ...reading, dataStatus: "valid", progress: "recovered", blockTimeStale: true,
    observing: true, observationElapsed: 4,
  };
  await second.reload();
  await expect(second.getByRole("progressbar")).toBeVisible();
  await expect(second.getByText("New head confirmed")).toBeVisible();
  await expect(second.getByText("Last measured", { exact: true })).toBeVisible();
  await expect(second.getByRole("button", { name: "Stop monitoring" })).toBeEnabled();
  await second.getByRole("button", { name: "Stop monitoring" }).click();
  await expect(second.getByRole("button", { name: "Start monitoring" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Start monitoring" })).toBeVisible({ timeout: 8000 });
  expect(commands).toEqual(["start", "stop"]);
  expect(externalRequests).toEqual([]);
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

test("only Refresh starts another observation and both times remain in UTC", async ({ page }) => {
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
        progress: "observed", observing: observations > 0, monitoring: false,
        observationElapsed: 0, blockStale: false, lastSuccessfulAt: timestamp,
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
  await expect(page.getByRole("progressbar", { name: "Network observation" })).toBeVisible();
  expect(observations).toBe(1);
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
  const responseTime = section.getByText("RPC response time", { exact: true }).locator("..").locator("dd");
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
    await expect(section.getByText(/Chain ID/)).toHaveCount(0);
    await expect(section.getByText("RPC availability", { exact: true })).toHaveCount(0);
  }
});

test("distinguishes the local budget from the provider cooldown on refresh", async ({ page }) => {
  const runtime = await (await page.request.get("/api/v1/runtime")).json();
  await page.route("**/api/v1/overview", (route) => route.fulfill({ json: {
    runtime,
    network: { enabled: true, name: "QAN TestNet", dataStatus: "valid", observing: false, monitoring: false },
  } }));
  let reason = "local_budget";
  await page.route("**/api/v1/network/refresh", (route) => route.fulfill({
    status: 429, headers: { "Retry-After": "30" }, json: { reason },
  }));
  await page.goto("/");
  const refresh = page.getByRole("button", { name: "Refresh" });
  const notice = page.getByRole("region", { name: "Network Overview" }).getByRole("status");
  await refresh.click();
  await expect(notice).toHaveText("Qannon request budget exhausted · Try again in 30s");
  reason = "rpc_cooldown";
  await refresh.click();
  await expect(notice).toHaveText("RPC provider cooldown · Try again in 30s");
});
