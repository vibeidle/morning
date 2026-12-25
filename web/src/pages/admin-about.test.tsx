// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { toast } from "sonner";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import AdminAboutPage from "./admin-about";

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;

beforeEach(() => chooseLocale("zh-Hans"));
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  delete window.morningBridge;
  delete window.mygo;
  Reflect.deleteProperty(navigator, "clipboard");
});

function mockAboutReads() {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") {
      return ok({
        version: "v0.9.4",
        jwtConfigured: true,
        restartRequired: false,
        lanSharing: { enabled: false, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: false, publicURL: "" },
      });
    }
    if (path === "/api/v1/morning") return ok({ id: "mo_about_01", name: "Studio" });
    return ok({});
  });
}

it("renders version, copyable instance ID, GitHub links, Web OpenAPI link, and live server update check on Web", async () => {
  mockAboutReads();
  let available = false;
  const post = vi.spyOn(client, "POST").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system/update-check") {
      return ok(available ? {
        currentVersion: "v0.9.4",
        latestVersion: "v1.2.0",
        updateAvailable: true,
        releaseURL: "https://github.com/vibeidle/morning/releases/tag/v1.2.0",
        checkedAt: "2026-12-14T00:00:00Z",
      } : {
        currentVersion: "v0.9.4",
        updateAvailable: false,
        checkedAt: "2026-12-14T00:00:00Z",
      });
    }
    return ok({});
  });
  const writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<QueryClientProvider client={query}><AdminAboutPage /></QueryClientProvider>);

  expect(await screen.findByRole("heading", { level: 1, name: "关于" })).toBeTruthy();
  expect(container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");
  expect(screen.queryByRole("button", { name: "帮助" })).toBeNull();

  expect(await screen.findByText("v0.9.4")).toBeTruthy();
  expect(await screen.findByText("mo_about_01")).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: "复制设备 ID" }));
  await waitFor(() => expect(writeText).toHaveBeenCalledWith("mo_about_01"));

  const github = screen.getByRole("link", { name: "GitHub" });
  expect(github.getAttribute("href")).toBe("https://github.com/vibeidle/morning");
  const releases = screen.getByRole("link", { name: "发行版" });
  expect(releases.getAttribute("href")).toBe("https://github.com/vibeidle/morning/releases");
  const issues = screen.getByRole("link", { name: "问题反馈" });
  expect(issues.getAttribute("href")).toBe("https://github.com/vibeidle/morning/issues");
  const docs = screen.getByRole("link", { name: "打开接口文档" });
  expect(docs.getAttribute("href")).toBe("/docs");

  expect(screen.queryByRole("button", { name: "打开日志文件夹" })).toBeNull();

  const checkButton = screen.getByRole("button", { name: "检查更新" });
  fireEvent.click(checkButton);
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/system/update-check"));
  expect(await screen.findByText("已是最新版本")).toBeTruthy();

  available = true;
  fireEvent.click(checkButton);
  expect(await screen.findByText("发现新版本 v1.2.0")).toBeTruthy();
  const releaseLink = screen.getByRole("link", { name: "查看版本" });
  expect(releaseLink.getAttribute("href")).toBe("https://github.com/vibeidle/morning/releases/tag/v1.2.0");

  act(() => chooseLocale("en"));
  expect(screen.getByRole("button", { name: "Check for updates" })).toBeTruthy();
  expect(container.textContent).not.toMatch(/[\u3400-\u9fff]/);
  query.clear();
});

it("uses desktop bridge for updater controls, OpenAPI docs, and log folder in local administrator mode", async () => {
  mockAboutReads();
  let updateState = {
    status: "idle",
    currentVersion: "v0.9.4",
    supported: true,
    canRestart: false,
  };
  const call = vi.fn(async (method: string) => {
    if (method === "WebBridge.UpdateState") return updateState;
    if (method === "WebBridge.CheckUpdate") {
      updateState = {
        status: "ready_to_restart",
        currentVersion: "v0.9.4",
        latestVersion: "v1.0.0",
        supported: true,
        canRestart: true,
      } as typeof updateState;
      return updateState;
    }
    if (method === "WebBridge.RestartToUpdate") return undefined;
    if (method === "WebBridge.OpenLogs") throw new Error("Finder could not open the folder");
    return undefined;
  });
  Object.defineProperty(window, "morningBridge", { configurable: true, value: { localAdministrator: true } });
  Object.defineProperty(window, "mygo", { configurable: true, value: { call } });
  const errorToast = vi.spyOn(toast, "error").mockImplementation(() => "toast");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={query}><AdminAboutPage /></QueryClientProvider>);

  expect(await screen.findByText("v0.9.4")).toBeTruthy();
  expect(screen.queryByRole("link", { name: "打开接口文档" })).toBeNull();

  await waitFor(() => expect(call).toHaveBeenCalledWith("WebBridge.UpdateState"));
  const checkButton = screen.getByRole("button", { name: "检查更新" }) as HTMLButtonElement;
  await waitFor(() => expect(checkButton.disabled).toBe(false));
  fireEvent.click(checkButton);
  await waitFor(() => expect(call).toHaveBeenCalledWith("WebBridge.CheckUpdate"));
  expect(await screen.findByText("已准备好更新至 v1.0.0")).toBeTruthy();

  const restartButton = screen.getByRole("button", { name: "重启以更新" });
  fireEvent.click(restartButton);
  await waitFor(() => expect(call).toHaveBeenCalledWith("WebBridge.RestartToUpdate"));

  fireEvent.click(screen.getByRole("button", { name: "打开接口文档" }));
  await waitFor(() => expect(call).toHaveBeenCalledWith("WebBridge.OpenAPIDocs"));

  fireEvent.click(screen.getByRole("button", { name: "打开日志文件夹" }));
  await waitFor(() => expect(call).toHaveBeenCalledWith("WebBridge.OpenLogs"));
  await waitFor(() => expect(errorToast).toHaveBeenCalledWith("Finder could not open the folder"));
  query.clear();
});

it("disables desktop check button when updates are unsupported", async () => {
  mockAboutReads();
  const call = vi.fn(async (method: string) => {
    if (method === "WebBridge.UpdateState") {
      return { status: "unsupported", currentVersion: "(dev)", supported: false, canRestart: false };
    }
    return undefined;
  });
  Object.defineProperty(window, "morningBridge", { configurable: true, value: { localAdministrator: true } });
  Object.defineProperty(window, "mygo", { configurable: true, value: { call } });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={query}><AdminAboutPage /></QueryClientProvider>);

  const checkButton = await screen.findByRole("button", { name: "检查更新" }) as HTMLButtonElement;
  await waitFor(() => expect(call).toHaveBeenCalledWith("WebBridge.UpdateState"));
  expect(checkButton.disabled).toBe(true);
  expect(screen.queryByRole("button", { name: "重启以更新" })).toBeNull();
  query.clear();
});

it("renders the restartRequired status banner when signing key changes are pending restart", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") {
      return ok({
        version: "v0.9.4",
        jwtConfigured: true,
        restartRequired: true,
        lanSharing: { enabled: false, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: false, publicURL: "" },
      });
    }
    if (path === "/api/v1/morning") return ok({ id: "mo_about_01", name: "Studio" });
    return ok({});
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={query}><AdminAboutPage /></QueryClientProvider>);

  const banner = await screen.findByRole("status");
  expect(banner.textContent).toContain("重启服务");
  query.clear();
});

it("polls desktop update state while a background update is installing and reveals Restart to update when ready", async () => {
  mockAboutReads();
  let polls = 0;
  const call = vi.fn(async (method: string) => {
    if (method === "WebBridge.UpdateState") {
      polls += 1;
      if (polls === 1) {
        return {
          status: "installing",
          currentVersion: "v0.9.4",
          latestVersion: "v1.1.0",
          supported: true,
          canRestart: false,
        };
      }
      return {
        status: "ready_to_restart",
        currentVersion: "v0.9.4",
        latestVersion: "v1.1.0",
        supported: true,
        canRestart: true,
      };
    }
    return undefined;
  });
  Object.defineProperty(window, "morningBridge", { configurable: true, value: { localAdministrator: true } });
  Object.defineProperty(window, "mygo", { configurable: true, value: { call } });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={query}><AdminAboutPage /></QueryClientProvider>);

  expect(await screen.findByText(/v1\.1\.0/)).toBeTruthy();
  expect(await screen.findByRole("button", { name: "重启以更新" }, { timeout: 4000 })).toBeTruthy();
  expect(polls).toBeGreaterThanOrEqual(2);
  query.clear();
});
