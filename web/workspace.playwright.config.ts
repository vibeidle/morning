import { defineConfig } from "@playwright/test";
if (
  !process.env.MORNING_HOME?.startsWith("/tmp/morning-") ||
  !process.env.WORKSPACE_BASE_URL?.startsWith("http://127.0.0.1:")
)
  throw new Error(
    "Workspace checks require a disposable MORNING_HOME under /tmp/morning-* and loopback WORKSPACE_BASE_URL",
  );
export default defineConfig({
  testDir: "./workspace-checks",
  workers: 1,
  retries: 0,
  timeout: 60000,
  outputDir:
    (process.env.WORKSPACE_EVIDENCE ?? `${process.env.MORNING_HOME}/workspace-results`) +
    "/playwright-results",
  reporter: [["list"]],
  use: {
    baseURL: process.env.WORKSPACE_BASE_URL,
    locale: "zh-CN",
    viewport: { width: 1100, height: 800 },
    ...(process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH
      ? { launchOptions: { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH } }
      : {}),
    screenshot: "only-on-failure",
    trace: "retain-on-failure",
  },
});
