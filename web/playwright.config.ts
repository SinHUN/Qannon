import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: "./tests",
  timeout: 15_000,
  use: {
    baseURL: process.env.QANNON_BASE_URL || "http://127.0.0.1:8080",
    browserName: "chromium",
    channel: process.env.QANNON_BROWSER_CHANNEL || undefined,
  },
});
