import { expect, test } from "@playwright/test";

test("shows real process data and navigates to a reloadable System page", async ({ page }) => {
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));

  await page.goto("/");
  await expect(page.getByRole("heading", { name: "Overview", level: 1 })).toBeVisible();
  const runtime = page.getByRole("region", { name: "Qannon runtime" });
  await expect(runtime.getByText("Operational", { exact: true })).toHaveCount(0);
  await expect(runtime.getByText("Resident memory", { exact: true })).toBeVisible();
  await expect(runtime.getByText("CPU usage", { exact: true })).toBeVisible();
  await expect(runtime.getByText("Uptime", { exact: true })).toBeVisible();
  await expect(page.getByText("Version", { exact: true })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Restart", exact: true })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Stop", exact: true })).toHaveCount(0);

  const nav = page.getByRole("navigation", { name: "Primary" });
  await nav.getByRole("link", { name: "System" }).click();
  await expect(page).toHaveURL(/\/system$/);
  await expect(nav.getByRole("link", { name: "System" })).toHaveAttribute("aria-current", "page");
  await expect(page.getByRole("heading", { name: "Application process" })).toBeVisible();
  await expect(page.getByText("/proc/self/statm", { exact: false })).toBeVisible();

  await page.reload();
  await expect(page.getByRole("heading", { name: "System", exact: true })).toBeVisible();
  await nav.getByRole("link", { name: "Overview" }).click();
  await expect(page.getByRole("heading", { name: "Overview", level: 1 })).toBeVisible();
  expect(errors).toEqual([]);
});

test("shows the running version in Settings and redirects the old About URL", async ({ page }) => {
  const response = await page.request.get("/api/v1/runtime");
  expect(response.ok()).toBe(true);
  const { version, containerControls } = await response.json();

  await page.goto("/");
  const nav = page.getByRole("navigation", { name: "Primary" });
  const settings = nav.getByRole("link", { name: "Settings" });
  await expect(nav.getByRole("link", { name: "About" })).toHaveCount(0);
  await settings.click();
  await expect(page).toHaveURL(/\/settings$/);
  await expect(settings).toHaveAttribute("aria-current", "page");
  await expect(page.getByRole("heading", { name: "Settings" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "About" })).toBeVisible();
  await expect(page.getByRole("region", { name: "Qannon container" })).toHaveCount(containerControls ? 1 : 0);
  await expect(page.getByText(version, { exact: true })).toBeVisible();
  await page.goto("/about");
  await expect(page).toHaveURL(/\/settings$/);
  await expect(page.getByText(version, { exact: true })).toBeVisible();
});

test("keeps the previous sample and recovers after a refresh fails", async ({ page }) => {
  const target = "**/api/v1/overview";
  await page.goto("/");
  await expect(page.getByText("Uptime", { exact: true })).toBeVisible();

  await page.route(target, (route) => route.abort());
  const refresh = page.getByRole("button", { name: "Refresh" });
  const notice = page.getByText("Connection lost. Showing the last successful sample.", { exact: true });
  await refresh.click();
  await expect(notice).toBeVisible();
  await expect(page.getByText("Resident memory", { exact: true })).toBeVisible();

  await page.unroute(target);
  await refresh.click();
  await expect(notice).toHaveCount(0);
});

test("keeps navigation and runtime controls inside a narrow viewport", async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 812 });
  await page.goto("/");
  await expect(page.getByText("Uptime", { exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "Refresh" })).toBeInViewport();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(375);
  await page.getByRole("link", { name: "System", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Application process" })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(375);
});

test("restarts and stops the Qannon container from Settings", { tag: "@container-lifecycle" }, async ({ page }) => {
  const token = process.env.QANNON_TEST_CONTROL_TOKEN;
  test.skip(!token, "Requires the isolated lifecycle deployment");
  if (!token) return;
  test.setTimeout(55_000);

  const initial = await page.request.get("/api/v1/runtime");
  expect(initial.ok()).toBe(true);
  const { startedAt } = await initial.json();
  await page.goto("/settings");

  const container = page.getByRole("region", { name: "Qannon container" });
  const restart = container.getByRole("button", { name: "Restart", exact: true });
  await expect(restart).toBeEnabled({ timeout: 20_000 });
  await restart.click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toHaveAccessibleName("Restart Qannon container");
  await dialog.getByLabel("Control token").fill(token);
  const restarting = page.waitForResponse((response) =>
    response.url().endsWith("/api/v1/container/restart") && response.status() === 202);
  await dialog.getByRole("button", { name: "Restart", exact: true }).click();
  await restarting;
  await expect.poll(async () => {
    try {
      const response = await page.request.get("/api/v1/runtime", { timeout: 1000 });
      if (response.ok()) return (await response.json()).startedAt;
    } catch {
      // The service can refuse connections while Docker restarts it.
    }
    return startedAt;
  }, { timeout: 20_000 }).not.toBe(startedAt);

  await container.getByRole("button", { name: "Stop", exact: true }).click();
  await expect(dialog).toHaveAccessibleName("Stop Qannon container");
  await dialog.getByLabel("Control token").fill(token);
  const stopping = page.waitForResponse((response) =>
    response.url().endsWith("/api/v1/container/stop") && response.status() === 202);
  await dialog.getByRole("button", { name: "Stop", exact: true }).click();
  await stopping;
  await expect(page.getByRole("status")).toContainText("Stop requested for the Qannon container.");
});
