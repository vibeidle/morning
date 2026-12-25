import { defineConfig } from "@playwright/test";

const home = process.env.MORNING_HOME;
const baseURL = process.env.SHELL_BASE_URL;
const browser = process.env.SHELL_BROWSER ?? "chromium";
if (!home?.startsWith("/tmp/morning-") || !baseURL || !/^http:\/\/127\.0\.0\.1:\d+$/.test(baseURL) || ["5031", "8080"].includes(new URL(baseURL).port) || !process.env.E2E_ADMIN_KEY) {
  throw new Error("Shell checks require a disposable MORNING_HOME, its loopback SHELL_BASE_URL and its E2E_ADMIN_KEY");
}
if (browser !== "chromium" && browser !== "webkit") {
  throw new Error(`Unsupported SHELL_BROWSER: ${browser}`);
}
export default defineConfig({
  testDir: ".", testMatch: "*.spec.ts", workers: 1, retries: 0, outputDir: `${home}/shell-results`,
  use: browser === "webkit"
    ? { baseURL, browserName: "webkit", locale: "zh-CN", viewport: { width: 1440, height: 900 } }
    : { baseURL, channel: "chromium", locale: "zh-CN", viewport: { width: 1440, height: 900 }, launchOptions: { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH } },
});
