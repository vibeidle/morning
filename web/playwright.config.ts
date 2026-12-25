import { defineConfig } from "@playwright/test";
import { ARTIFACT_DIR, BASE_URL } from "./e2e/env";

// The specs share one isolated server instance, so they run serially in a fixed order.
export default defineConfig({
  testDir: "./e2e",
  globalSetup: "./e2e/global-setup.ts",
  fullyParallel: false,
  workers: 1,
  retries: 0,
  timeout: 30_000,
  expect: { timeout: 10_000 },
  // Both directories share this run's host mount, never another variant's output.
  outputDir: `${ARTIFACT_DIR}/test-results`,
  reporter: [["list"], ["html", { outputFolder: `${ARTIFACT_DIR}/playwright-report`, open: "never" }]],
  use: {
    baseURL: BASE_URL,
    // The Chromium shipped in the runner image; no host browser and no browser download.
    viewport: { width: 1440, height: 900 },
    locale: "zh-CN",
    // Fixed timezone so server timestamps and page rendering agree regardless of the host timezone.
    timezoneId: "Asia/Shanghai",
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
  },
});
