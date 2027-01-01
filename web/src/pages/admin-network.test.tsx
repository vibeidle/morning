// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { toast } from "sonner";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client, type APIKey } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { shared } from "@/locales/shared";
import AdminNetworkPage from "./admin-network";

const fixedReason = "MORNING_HTTP_ADDR fixes the HTTP listener; change the environment and restart to use the sharing switch.";
const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;

vi.hoisted(() => {
  window.scrollTo = () => {};
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;
});

type SharingState = {
  enabled: boolean;
  httpEnabled: boolean;
  canToggleHTTP: boolean;
  port: number;
  readOnly: boolean;
  publicURL: string;
  lanURLs?: string[];
  localURL?: string;
  listening?: boolean;
  reason?: string;
};

function makeKey(partial: Partial<APIKey> & Pick<APIKey, "id" | "name" | "key">): APIKey {
  return {
    admin: true,
    readOnly: false,
    status: 1,
    allChannels: false,
    allChannelsReadOnly: false,
    channelAccess: false,
    morningAccess: false,
    libraryRead: false,
    channelPermissions: [],
    ...partial,
  };
}

beforeEach(() => chooseLocale("zh-Hans"));
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  delete window.morningBridge;
  delete window.mygo;
  Reflect.deleteProperty(navigator, "clipboard");
});

function renderGateway(query: QueryClient) {
  const router = createRouter({
    routeTree: createRootRoute({ component: AdminNetworkPage }),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });
  return render(
    <QueryClientProvider client={query}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

function mockNetworkReads(options: { sharing?: Partial<SharingState>; apiKeys?: APIKey[] } = {}) {
  const sharing: SharingState = {
    enabled: false,
    httpEnabled: true,
    canToggleHTTP: false,
    port: 5031,
    readOnly: false,
    publicURL: "http://127.0.0.1:5031",
    localURL: "http://127.0.0.1:5031",
    listening: false,
    ...options.sharing,
  };
  return vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") return ok({ version: "1.2.3", jwtConfigured: true, restartRequired: false, lanSharing: sharing });
    if (path === "/api/v1/lan-sharing") return ok(sharing);
    if (path === "/api/v1/apikeys") return ok({ items: options.apiKeys ?? [], pagination: { hasMoreAfter: false } });
    if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
    return ok({});
  });
}

it("renders Gateway Plan A without device name editing, displays loopback & multi-IP LAN pills, and supports port/scope edits", async () => {
  let state: SharingState = {
    enabled: false,
    httpEnabled: true,
    canToggleHTTP: false,
    port: 5031,
    readOnly: false,
    publicURL: "http://127.0.0.1:5031",
    localURL: "http://127.0.0.1:5031",
    listening: true,
  };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") return ok({ version: "1.2.3", jwtConfigured: true, restartRequired: false, lanSharing: state });
    if (path === "/api/v1/lan-sharing") return ok(state);
    if (path === "/api/v1/apikeys") return ok({ items: [], pagination: { hasMoreAfter: false } });
    if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
    return ok({});
  });
  const put = vi.spyOn(client, "PUT").mockImplementation(async (path: string, req?: unknown) => {
    if (path === "/api/v1/lan-sharing") {
      const body = (req as { body: { enabled?: boolean; port?: number } }).body;
      const nextEnabled = body.enabled ?? state.enabled;
      const nextPort = body.port ?? state.port;
      state = {
        ...state,
        enabled: nextEnabled,
        port: nextPort,
        localURL: `http://127.0.0.1:${nextPort}`,
        publicURL: nextEnabled ? `http://192.0.2.10:${nextPort}` : `http://127.0.0.1:${nextPort}`,
        lanURLs: nextEnabled ? [`http://192.0.2.10:${nextPort}`, `http://100.64.2.15:${nextPort}`] : undefined,
      };
      return ok(state);
    }
    return ok({});
  });
  const toastSuccess = vi.spyOn(toast, "success").mockImplementation(() => "toast");
  const writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = renderGateway(query);

  expect(await screen.findByRole("heading", { level: 1, name: "网关" })).toBeTruthy();
  expect(container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");
  expect(await screen.findByText("已启用")).toBeTruthy();
  expect(screen.getAllByRole("heading", { level: 2 }).map((el) => el.textContent)).toEqual([
    "网关",
    "端口",
    "访问范围",
    "MCP",
    "工具模式",
    "让另一台 morning 连接本机",
  ]);
  expect(screen.queryByRole("heading", { level: 2, name: "浏览器访问" })).toBeNull();
  expect(screen.queryByLabelText("本机名称")).toBeNull();
  expect(screen.queryByLabelText("实例名称")).toBeNull();
  expect(screen.getByText("http://127.0.0.1:5031")).toBeTruthy();

  const portInput = screen.getByRole("spinbutton", { name: "端口" }) as HTMLInputElement;
  const savePort = within(portInput.closest("section")!).getByRole("button", { name: "保存" }) as HTMLButtonElement;
  expect(savePort.disabled).toBe(true);
  fireEvent.change(portInput, { target: { value: "5032" } });
  fireEvent.click(savePort);
  await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/lan-sharing", { body: { port: 5032 } }));
  expect(toastSuccess).toHaveBeenCalledWith("端口已保存");

  const scopeGroup = screen.getByRole("radiogroup", { name: "访问范围" });
  const lanRadio = within(scopeGroup).getByRole("radio", { name: "局域网" });
  fireEvent.click(lanRadio);
  await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/lan-sharing", { body: { enabled: true } }));
  expect(await screen.findByText("http://127.0.0.1:5032")).toBeTruthy();
  expect(await screen.findByRole("link", { name: "http://192.0.2.10:5032" })).toBeTruthy();
  expect(await screen.findByRole("link", { name: "http://100.64.2.15:5032" })).toBeTruthy();
  const copyButtons = screen.getAllByRole("button", { name: "复制访问地址" });
  fireEvent.click(copyButtons[0]);
  await waitFor(() => expect(writeText).toHaveBeenCalledWith("http://192.0.2.10:5032"));

  const allowLink = screen.getByRole("link", { name: "允许其他设备连接" });
  expect(allowLink.getAttribute("href")).toBe("/admin/apikeys/new?preset=device_link&from=network");
  expect(screen.queryByRole("dialog")).toBeNull();
  query.clear();
});

it("keeps Access scope editable while Gateway is off, folds desktop browser access with multi-IP LAN pills under Access scope, and hides MCP primary button when off", async () => {
  let state: SharingState = {
    enabled: true,
    httpEnabled: false,
    canToggleHTTP: true,
    port: 5031,
    readOnly: false,
    publicURL: "",
    localURL: "",
    listening: false,
  };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") return ok({ version: "1.2.3", jwtConfigured: true, restartRequired: false, lanSharing: state });
    if (path === "/api/v1/lan-sharing") return ok(state);
    if (path === "/api/v1/apikeys") return ok({ items: [], pagination: { hasMoreAfter: false } });
    return ok({});
  });
  const put = vi.spyOn(client, "PUT").mockImplementation(async (path: string, req?: unknown) => {
    if (path === "/api/v1/lan-sharing") {
      const body = (req as { body: { httpEnabled?: boolean; port?: number; enabled?: boolean } }).body;
      const nextHTTP = body.httpEnabled ?? state.httpEnabled;
      const nextEnabled = body.enabled ?? state.enabled;
      const nextPort = body.port ?? state.port;
      state = {
        ...state,
        httpEnabled: nextHTTP,
        port: nextPort,
        enabled: nextEnabled,
        listening: nextHTTP,
        localURL: nextHTTP ? `http://127.0.0.1:${nextPort}` : "",
        publicURL: nextHTTP ? (nextEnabled ? `http://192.168.1.42:${nextPort}` : `http://127.0.0.1:${nextPort}`) : "",
        lanURLs: nextHTTP && nextEnabled ? [`http://192.168.1.42:${nextPort}`, `http://100.64.2.15:${nextPort}`] : undefined,
      };
      return ok(state);
    }
    return ok({});
  });
  const bridgeCalls: string[] = [];
  const call = vi.fn(async (method: string) => {
    bridgeCalls.push(method);
    if (method.endsWith("BrowserAddress")) return { address: "http://127.0.0.1:5039/", error: "" };
    return undefined;
  });
  Object.defineProperty(window, "morningBridge", { configurable: true, value: { localAdministrator: true } });
  Object.defineProperty(window, "mygo", { configurable: true, value: { call } });
  const toastSuccess = vi.spyOn(toast, "success").mockImplementation(() => "toast");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderGateway(query);

  const httpSwitch = await screen.findByRole("switch", { name: "网关" });
  expect(httpSwitch.getAttribute("aria-checked")).toBe("false");
  expect(screen.queryByRole("heading", { level: 2, name: "浏览器访问" })).toBeNull();
  expect(screen.queryByRole("button", { name: "在浏览器中打开" })).toBeNull();
  expect(screen.queryByRole("button", { name: "创建密钥并复制提示词" })).toBeNull();
  expect(screen.queryByRole("button", { name: "复制配置提示词" })).toBeNull();
  expect(screen.getByText(/morning CLI/)).toBeTruthy();

  const scopeGroup = screen.getByRole("radiogroup", { name: "访问范围" });
  const localRadio = within(scopeGroup).getByRole("radio", { name: "本机" }) as HTMLButtonElement;
  expect(localRadio.disabled).toBe(false);
  fireEvent.click(localRadio);
  await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/lan-sharing", { body: { enabled: false } }));

  fireEvent.click(httpSwitch);
  await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/lan-sharing", { body: { httpEnabled: true } }));
  expect(await screen.findByText("http://127.0.0.1:5039")).toBeTruthy();
  const openBtn = await screen.findByRole("button", { name: "在浏览器中打开" });
  fireEvent.click(openBtn);
  await waitFor(() => expect(bridgeCalls.some((m) => m.endsWith("OpenBrowserAddress"))).toBe(true));

  fireEvent.click(screen.getByRole("button", { name: "复制本机地址" }));
  await waitFor(() => expect(bridgeCalls.some((m) => m.endsWith("CopyBrowserAddress"))).toBe(true));

  fireEvent.click(within(scopeGroup).getByRole("radio", { name: "局域网" }));
  await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/lan-sharing", { body: { enabled: true } }));
  expect(await screen.findByText("http://127.0.0.1:5039")).toBeTruthy();
  expect(await screen.findByRole("link", { name: "http://192.168.1.42:5031" })).toBeTruthy();
  expect(await screen.findByRole("link", { name: "http://100.64.2.15:5031" })).toBeTruthy();
  expect(toastSuccess).toHaveBeenCalledWith("已开启网关");
  query.clear();
});

it("hides 127.0.0.1 and displays all reachable LAN/public addresses when opened from a non-loopback host", async () => {
  const originalLocation = window.location;
  Object.defineProperty(window, "location", {
    configurable: true,
    value: new URL("http://192.168.1.99:5031/admin/network"),
  });
  try {
    mockNetworkReads({
      sharing: {
        enabled: true,
        httpEnabled: true,
        canToggleHTTP: false,
        port: 5031,
        readOnly: false,
        localURL: "http://127.0.0.1:5031",
        publicURL: "https://morning.example.com",
        lanURLs: ["http://192.168.1.10:5031", "http://100.64.2.15:5031"],
        listening: true,
      },
      apiKeys: [makeKey({ id: "key_mcp_active", name: "MCP", key: "mk_existing_mcp_secret" })],
    });
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });

    const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderGateway(query);

    expect(await screen.findByRole("link", { name: "https://morning.example.com" })).toBeTruthy();
    expect(await screen.findByRole("link", { name: "http://192.168.1.10:5031" })).toBeTruthy();
    expect(await screen.findByRole("link", { name: "http://100.64.2.15:5031" })).toBeTruthy();
    expect(screen.queryByText("http://127.0.0.1:5031")).toBeNull();
    expect(screen.queryByText("http://127.0.0.1:5031/mcp")).toBeNull();
    expect(screen.getByText("https://morning.example.com/mcp")).toBeTruthy();

    fireEvent.click(await screen.findByRole("button", { name: "复制配置提示词" }));
    await waitFor(() => expect(writeText).toHaveBeenCalledTimes(1));
    const prompt = writeText.mock.calls[0][0] as string;
    expect(prompt).toContain("https://morning.example.com/mcp");
    expect(prompt).toContain("http://192.168.1.10:5031/mcp");
    expect(prompt).toContain("http://100.64.2.15:5031/mcp");
    expect(prompt).toContain("https://morning.example.com/SKILL.md");
    expect(prompt).not.toContain("/api/v1/mcp/skill");
    expect(prompt).not.toContain("Morning");
    expect(prompt).toContain("Authorization: Bearer mk_existing_mcp_secret");
    query.clear();
  } finally {
    Object.defineProperty(window, "location", { configurable: true, value: originalLocation });
  }
});

it("creates MCP admin key and copies prompt when only readOnly MORNING_ADMIN_KEY exists, switches modes to ?tools=on-demand, and includes all LAN endpoints", async () => {
  const sharing: SharingState = {
    enabled: true,
    httpEnabled: true,
    canToggleHTTP: true,
    port: 5031,
    readOnly: false,
    publicURL: "http://192.168.1.10:5031",
    localURL: "http://127.0.0.1:5031",
    lanURLs: ["http://192.168.1.10:5031", "http://100.64.2.15:5031"],
    listening: true,
  };
  let apiKeys: APIKey[] = [
    makeKey({ id: "env_admin", name: "MORNING_ADMIN_KEY", key: "mk_env_readonly_secret", readOnly: true }),
    makeKey({ id: "key_non_admin", name: "MCP", key: "mk_member_secret", admin: false }),
  ];
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") return ok({ version: "1.2.3", jwtConfigured: true, restartRequired: false, lanSharing: sharing });
    if (path === "/api/v1/lan-sharing") return ok(sharing);
    if (path === "/api/v1/apikeys") return ok({ items: apiKeys, pagination: { hasMoreAfter: false } });
    return ok({});
  });
  const post = vi.spyOn(client, "POST").mockImplementation(async (path: string, req?: unknown) => {
    if (path === "/api/v1/apikeys") {
      const body = (req as { body: { name: string; admin: boolean } }).body;
      const created = makeKey({ id: "key_created_mcp", name: body.name, key: "mk_created_admin_secret", admin: body.admin });
      apiKeys = [created, ...apiKeys];
      return ok(created);
    }
    return ok({});
  });
  const writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  const toastSuccess = vi.spyOn(toast, "success").mockImplementation(() => "toast");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = renderGateway(query);

  expect(screen.queryByRole("combobox")).toBeNull();
  expect(screen.queryByRole("button", { name: "复制 Skill" })).toBeNull();
  const createAndCopyBtn = await screen.findByRole("button", { name: "创建密钥并复制提示词" });
  expect(screen.getByText(/将自动创建名为「MCP」的管理员 Key/)).toBeTruthy();

  fireEvent.click(createAndCopyBtn);
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/apikeys", { body: { name: "MCP", admin: true } }));
  await waitFor(() => expect(writeText).toHaveBeenCalledTimes(1));
  expect(toastSuccess).toHaveBeenCalledWith("已创建密钥「MCP」并复制配置提示词");
  expect(await screen.findByRole("button", { name: "复制配置提示词" })).toBeTruthy();

  const fullPrompt = writeText.mock.calls[0][0] as string;
  expect(fullPrompt).toContain("http://127.0.0.1:5031/mcp");
  expect(fullPrompt).toContain("http://127.0.0.1:5031/mcp?tools=on-demand");
  expect(fullPrompt).toContain("http://192.168.1.10:5031/mcp");
  expect(fullPrompt).toContain("http://100.64.2.15:5031/mcp");
  expect(fullPrompt).toContain("Authorization: Bearer mk_created_admin_secret");
  expect(fullPrompt).toContain("http://127.0.0.1:5031/SKILL.md");
  expect(fullPrompt).not.toContain("/api/v1/mcp/skill");
  expect(fullPrompt).not.toContain("Morning");
  expect(fullPrompt).toContain("morning skill print");
  expect(fullPrompt).toContain("NO_PROXY=127.0.0.1,localhost");
  expect(container.textContent).not.toContain("Morning");

  const modeGroup = screen.getByRole("radiogroup", { name: "工具模式" });
  expect(screen.getByText(/直接暴露全部内置工具/)).toBeTruthy();
  expect(screen.queryByText(/仅暴露 search、call、execute/)).toBeNull();
  fireEvent.click(within(modeGroup).getByRole("radio", { name: "按需加载" }));
  expect(screen.getByText(/仅暴露 search、call、execute/)).toBeTruthy();
  expect(screen.queryByText(/直接暴露全部内置工具/)).toBeNull();
  expect(screen.getByText("?tools=on-demand")).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: "复制配置提示词" }));
  await waitFor(() => expect(writeText).toHaveBeenCalledTimes(2));
  const onDemandPrompt = writeText.mock.calls[1][0] as string;
  expect(onDemandPrompt).toContain("端点：http://127.0.0.1:5031/mcp?tools=on-demand");
  expect(onDemandPrompt).toContain("http://192.168.1.10:5031/mcp?tools=on-demand");
  expect(onDemandPrompt).toContain("http://100.64.2.15:5031/mcp?tools=on-demand");
  expect(onDemandPrompt).not.toContain("Morning");
  expect(toastSuccess).toHaveBeenCalledWith("已复制配置提示词（使用密钥 MCP）");

  act(() => chooseLocale("en"));
  expect(container.textContent).not.toMatch(/[\u3400-\u9fff]/);
  expect(container.textContent).not.toContain("Morning");
  fireEvent.click(screen.getByRole("button", { name: "Copy Setup Prompt" }));
  await waitFor(() => expect(writeText).toHaveBeenCalledTimes(3));
  const enPrompt = writeText.mock.calls[2][0] as string;
  expect(enPrompt).toContain("http://127.0.0.1:5031/SKILL.md");
  expect(enPrompt).not.toContain("/api/v1/mcp/skill");
  expect(enPrompt).not.toContain("Morning");
  query.clear();
});

it("handles async clipboard failure after key creation gracefully without creating duplicate keys on second click", async () => {
  const sharing: SharingState = {
    enabled: false,
    httpEnabled: true,
    canToggleHTTP: true,
    port: 5031,
    readOnly: false,
    publicURL: "http://127.0.0.1:5031",
    localURL: "http://127.0.0.1:5031",
    listening: true,
  };
  let apiKeys: APIKey[] = [];
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") return ok({ version: "1.2.3", jwtConfigured: true, restartRequired: false, lanSharing: sharing });
    if (path === "/api/v1/lan-sharing") return ok(sharing);
    if (path === "/api/v1/apikeys") return ok({ items: apiKeys, pagination: { hasMoreAfter: false } });
    return ok({});
  });
  const post = vi.spyOn(client, "POST").mockImplementation(async (path: string) => {
    if (path === "/api/v1/apikeys") {
      const created = makeKey({ id: "key_safari_mcp", name: "MCP", key: "mk_safari_secret" });
      apiKeys = [created];
      return ok(created);
    }
    return ok({});
  });
  const writeText = vi.fn()
    .mockRejectedValueOnce(new Error("NotAllowedError"))
    .mockResolvedValueOnce(undefined);
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  const toastInfo = vi.spyOn(toast, "info").mockImplementation(() => "toast");
  const toastSuccess = vi.spyOn(toast, "success").mockImplementation(() => "toast");
  const toastError = vi.spyOn(toast, "error").mockImplementation(() => "toast");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderGateway(query);

  fireEvent.click(await screen.findByRole("button", { name: "创建密钥并复制提示词" }));
  await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
  await waitFor(() => expect(toastInfo).toHaveBeenCalledWith("已创建密钥「MCP」，请再次点击复制提示词"));
  expect(toastError).not.toHaveBeenCalled();

  const copyBtn = await screen.findByRole("button", { name: "复制配置提示词" });
  fireEvent.click(copyBtn);
  await waitFor(() => expect(writeText).toHaveBeenCalledTimes(2));
  expect(post).toHaveBeenCalledTimes(1);
  expect(toastSuccess).toHaveBeenCalledWith("已复制配置提示词（使用密钥 MCP）");
  query.clear();
});

it("reuses an existing non-MCP revocable admin key and falls back to Create Key & Copy Prompt if deleted externally", async () => {
  const sharing: SharingState = {
    enabled: false,
    httpEnabled: true,
    canToggleHTTP: true,
    port: 5031,
    readOnly: false,
    publicURL: "http://127.0.0.1:5031",
    localURL: "http://127.0.0.1:5031",
    listening: true,
  };
  let serverKeys: APIKey[] = [
    makeKey({ id: "key_ops_admin", name: "Ops Admin", key: "mk_ops_secret" }),
  ];
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") return ok({ version: "1.2.3", jwtConfigured: true, restartRequired: false, lanSharing: sharing });
    if (path === "/api/v1/lan-sharing") return ok(sharing);
    if (path === "/api/v1/apikeys") return ok({ items: serverKeys, pagination: { hasMoreAfter: false } });
    return ok({});
  });
  const post = vi.spyOn(client, "POST");
  const writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  const toastSuccess = vi.spyOn(toast, "success").mockImplementation(() => "toast");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderGateway(query);

  expect(await screen.findByText(/使用管理员 Key「Ops Admin」/)).toBeTruthy();
  const copyBtn = await screen.findByRole("button", { name: "复制配置提示词" });
  fireEvent.click(copyBtn);
  await waitFor(() => expect(writeText).toHaveBeenCalledTimes(1));
  expect(post).not.toHaveBeenCalled();
  expect(writeText.mock.calls[0][0] as string).toContain("Authorization: Bearer mk_ops_secret");
  expect(toastSuccess).toHaveBeenCalledWith("已复制配置提示词（使用密钥 Ops Admin）");

  serverKeys = [];
  await act(async () => {
    await query.refetchQueries({ queryKey: ["admin", "apikeys-summary"] });
  });

  expect(await screen.findByRole("button", { name: "创建密钥并复制提示词" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: "复制配置提示词" })).toBeNull();
  query.clear();
});

it("shows read-only lock explanation, disables gateway controls, and preserves custom server reasons", async () => {
  mockNetworkReads({ sharing: { enabled: false, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: true, publicURL: "http://127.0.0.1:5031", localURL: "http://127.0.0.1:5031", listening: true, reason: fixedReason } });
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = renderGateway(query);

  expect(await screen.findByText("由环境锁定")).toBeTruthy();
  expect((screen.getByRole("spinbutton", { name: "端口" }) as HTMLInputElement).disabled).toBe(true);
  for (const radio of within(screen.getByRole("radiogroup", { name: "访问范围" })).getAllByRole("radio")) {
    expect((radio as HTMLButtonElement).disabled).toBe(true);
  }
  expect(screen.getByText(/MORNING_HTTP_ADDR/)).toBeTruthy();

  act(() => chooseLocale("en"));
  expect(screen.getByRole("heading", { level: 1, name: "Gateway" })).toBeTruthy();
  expect(container.textContent).not.toMatch(/[\u3400-\u9fff]/);
  cleanup();

  mockNetworkReads({ sharing: { enabled: false, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: true, publicURL: "http://127.0.0.1:5031", localURL: "http://127.0.0.1:5031", listening: true, reason: "Different service-provided reason." } });
  const query2 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderGateway(query2);
  expect(await screen.findByText("Different service-provided reason.")).toBeTruthy();
  query.clear();
  query2.clear();
});

it("shows error recovery states when system settings fail to load on Gateway", async () => {
  let mode = "forbidden";
  const sharing: SharingState = { enabled: false, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: false, publicURL: "http://127.0.0.1:5031", localURL: "http://127.0.0.1:5031", listening: true };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/lan-sharing") return ok(sharing);
    if (path === "/api/v1/apikeys") return ok({ items: [], pagination: { hasMoreAfter: false } });
    if (path === "/api/v1/system-settings" && mode === "forbidden") {
      return { error: { code: "common.permission_denied", message: "System settings forbidden." }, response: new Response(null, { status: 403 }) } as never;
    }
    return ok({ version: "1.2.3", jwtConfigured: true, restartRequired: false, lanSharing: sharing });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderGateway(query);
  fireEvent.click(await screen.findByText(shared.details));
  expect(await screen.findByText("System settings forbidden.")).toBeTruthy();
  mode = "ready";
  fireEvent.click(screen.getByRole("button", { name: shared.retry }));
  expect(await screen.findByRole("radiogroup", { name: "访问范围" })).toBeTruthy();
  query.clear();
});

it("disables Create Key & Copy Prompt and avoids loopback fallback on a non-loopback host when only loopback origins exist", async () => {
  const originalLocation = window.location;
  Object.defineProperty(window, "location", {
    configurable: true,
    value: new URL("http://192.168.1.99:5031/admin/network"),
  });
  try {
    mockNetworkReads({
      sharing: {
        enabled: true,
        httpEnabled: true,
        canToggleHTTP: false,
        port: 5031,
        readOnly: false,
        localURL: "http://127.0.0.1:5031",
        publicURL: "http://127.0.0.1:5031",
        lanURLs: [],
        listening: true,
      },
      apiKeys: [],
    });
    const post = vi.spyOn(client, "POST");
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });

    const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderGateway(query);

    const createBtn = (await screen.findByRole("button", { name: "创建密钥并复制提示词" })) as HTMLButtonElement;
    expect(createBtn.disabled).toBe(true);
    expect(screen.getByText("当前无可用的 HTTP 接入地址。")).toBeTruthy();
    expect(screen.queryByText(/127\.0\.0\.1/)).toBeNull();

    fireEvent.click(createBtn);
    expect(post).not.toHaveBeenCalled();
    expect(writeText).not.toHaveBeenCalled();
    query.clear();
  } finally {
    Object.defineProperty(window, "location", { configurable: true, value: originalLocation });
  }
});

it("disables Copy Setup Prompt and avoids loopback fallback on a non-loopback host with an existing admin key when only loopback origins exist", async () => {
  const originalLocation = window.location;
  Object.defineProperty(window, "location", {
    configurable: true,
    value: new URL("http://192.168.1.99:5031/admin/network"),
  });
  try {
    mockNetworkReads({
      sharing: {
        enabled: true,
        httpEnabled: true,
        canToggleHTTP: false,
        port: 5031,
        readOnly: false,
        localURL: "http://127.0.0.1:5031",
        publicURL: "http://127.0.0.1:5031",
        lanURLs: [],
        listening: true,
      },
      apiKeys: [makeKey({ id: "key_mcp_only_loopback", name: "MCP", key: "mk_loopback_test" })],
    });
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });

    const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderGateway(query);

    const copyBtn = (await screen.findByRole("button", { name: "复制配置提示词" })) as HTMLButtonElement;
    expect(copyBtn.disabled).toBe(true);
    expect(screen.getByText("当前无可用的 HTTP 接入地址。")).toBeTruthy();
    expect(screen.queryByText(/127\.0\.0\.1/)).toBeNull();

    fireEvent.click(copyBtn);
    expect(writeText).not.toHaveBeenCalled();
    query.clear();
  } finally {
    Object.defineProperty(window, "location", { configurable: true, value: originalLocation });
  }
});

it("renders frameless aligned address rows with first-row group tags and collapses overflow past 3 addresses", async () => {
  mockNetworkReads({
    sharing: {
      enabled: true,
      httpEnabled: true,
      canToggleHTTP: true,
      port: 4128,
      readOnly: false,
      localURL: "http://127.0.0.1:4128",
      publicURL: "http://192.168.1.42:4128",
      lanURLs: [
        "http://192.168.1.42:4128",
        "http://100.71.121.75:4128",
        "http://10.0.8.42:4128",
        "http://172.20.10.42:4128",
      ],
      listening: true,
    },
    apiKeys: [makeKey({ id: "key_mcp_fold", name: "MCP", key: "mk_fold_secret" })],
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderGateway(query);

  const scopeHeading = await screen.findByRole("heading", { level: 2, name: "访问范围" });
  const scopeSection = scopeHeading.closest("section")!;
  expect(within(scopeSection).getByText("http://127.0.0.1:4128")).toBeTruthy();
  expect(within(scopeSection).getByRole("link", { name: "http://192.168.1.42:4128" })).toBeTruthy();
  expect(within(scopeSection).getByRole("link", { name: "http://100.71.121.75:4128" })).toBeTruthy();
  expect(within(scopeSection).queryByRole("link", { name: "http://10.0.8.42:4128" })).toBeNull();
  expect(within(scopeSection).queryByRole("link", { name: "http://172.20.10.42:4128" })).toBeNull();

  const localTags = within(scopeSection).getAllByText("本机").filter((el) => el.tagName === "SPAN");
  const lanTags = within(scopeSection).getAllByText("局域网").filter((el) => el.tagName === "SPAN");
  expect(localTags).toHaveLength(1);
  expect(lanTags).toHaveLength(1);

  const expandBtn = within(scopeSection).getByRole("button", { name: "展开其余 2 个地址" });
  expect(expandBtn.getAttribute("aria-expanded")).toBe("false");
  fireEvent.click(expandBtn);

  expect(within(scopeSection).getByRole("link", { name: "http://10.0.8.42:4128" })).toBeTruthy();
  expect(within(scopeSection).getByRole("link", { name: "http://172.20.10.42:4128" })).toBeTruthy();
  expect(within(scopeSection).getAllByText("局域网").filter((el) => el.tagName === "SPAN")).toHaveLength(1);

  const collapseBtn = within(scopeSection).getByRole("button", { name: "收起" });
  expect(collapseBtn.getAttribute("aria-expanded")).toBe("true");
  fireEvent.click(collapseBtn);
  expect(within(scopeSection).queryByRole("link", { name: "http://10.0.8.42:4128" })).toBeNull();

  act(() => chooseLocale("en"));
  expect(within(scopeSection).getByRole("button", { name: "Show 2 more addresses" })).toBeTruthy();
  expect(within(scopeSection).getAllByText("This device").filter((el) => el.tagName === "SPAN")).toHaveLength(1);
  expect(within(scopeSection).getAllByText("Local network").filter((el) => el.tagName === "SPAN")).toHaveLength(1);
  query.clear();
});

it("deduplicates synchronous double-clicks on Create Key & Copy Prompt to a single POST request", async () => {
  const sharing: SharingState = {
    enabled: false,
    httpEnabled: true,
    canToggleHTTP: true,
    port: 5031,
    readOnly: false,
    publicURL: "http://127.0.0.1:5031",
    localURL: "http://127.0.0.1:5031",
    listening: true,
  };
  let apiKeys: APIKey[] = [];
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") return ok({ version: "1.2.3", jwtConfigured: true, restartRequired: false, lanSharing: sharing });
    if (path === "/api/v1/lan-sharing") return ok(sharing);
    if (path === "/api/v1/apikeys") return ok({ items: apiKeys, pagination: { hasMoreAfter: false } });
    return ok({});
  });
  let resolvePost!: (value: unknown) => void;
  const post = vi.spyOn(client, "POST").mockImplementation(
    () => new Promise((resolve) => { resolvePost = resolve; }) as never,
  );
  const writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  vi.spyOn(toast, "success").mockImplementation(() => "toast");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderGateway(query);

  const createBtn = await screen.findByRole("button", { name: "创建密钥并复制提示词" });
  fireEvent.click(createBtn);
  fireEvent.click(createBtn);
  await waitFor(() => expect(post).toHaveBeenCalledTimes(1));

  const created = makeKey({ id: "key_sync_guard", name: "MCP", key: "mk_sync_secret" });
  apiKeys = [created];
  resolvePost(ok(created));
  expect(await screen.findByRole("button", { name: "复制配置提示词" })).toBeTruthy();
  expect(post).toHaveBeenCalledTimes(1);
  query.clear();
});

it("treats full 127.0.0.0/8 addresses like 127.0.0.2 as loopback and excludes them on non-loopback hosts", async () => {
  const originalLocation = window.location;
  Object.defineProperty(window, "location", {
    configurable: true,
    value: new URL("http://192.168.1.99:5031/admin/network"),
  });
  try {
    mockNetworkReads({
      sharing: {
        enabled: true,
        httpEnabled: true,
        canToggleHTTP: false,
        port: 5031,
        readOnly: false,
        localURL: "http://127.0.0.1:5031",
        publicURL: "http://127.0.0.2:5031",
        lanURLs: ["http://127.0.0.2:5031"],
        listening: true,
      },
      apiKeys: [makeKey({ id: "key_mcp_127_2", name: "MCP", key: "mk_127_2_secret" })],
    });

    const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderGateway(query);

    const copyBtn = (await screen.findByRole("button", { name: "复制配置提示词" })) as HTMLButtonElement;
    expect(copyBtn.disabled).toBe(true);
    expect(screen.queryByText(/127\.0\.0\.2/)).toBeNull();
    expect(screen.getByText("当前无可用的 HTTP 接入地址。")).toBeTruthy();
    query.clear();
  } finally {
    Object.defineProperty(window, "location", { configurable: true, value: originalLocation });
  }
});
