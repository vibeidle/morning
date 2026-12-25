import { defineConfig } from "@playwright/test";
if (!process.env.MORNING_HOME?.startsWith("/tmp/morning-"))
    throw new Error("Plugin checks require a disposable MORNING_HOME under /tmp/morning-*");
if (!process.env.PLUGIN_BASE_URL?.startsWith("http://127.0.0.1:"))
    throw new Error("Plugin checks require an isolated loopback server");
export default defineConfig({
    testDir: "./plugin-checks", testMatch: ["plugin-views.spec.ts"], workers: 1, retries: 0, timeout: 30000,
    outputDir: `${process.env.MORNING_HOME}/plugin-results`,
    reporter: [["list"]],
    use: {
        baseURL: process.env.PLUGIN_BASE_URL, locale: "zh-CN", viewport: { width: 1280, height: 850 },
        ...(process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH ? { launchOptions: { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH } } : {}),
        screenshot: "only-on-failure", trace: "retain-on-failure",
    },
});
