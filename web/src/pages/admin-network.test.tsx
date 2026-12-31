// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { toast } from "sonner";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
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

function mockNetworkReads(options: { sharing?: Partial<SharingState> } = {}) {
  const sharing: SharingState = {
    enabled: false,
    httpEnabled: true,
    canToggleHTTP: false,
    port: 5031,
    readOnly: false,
    publicURL: "http://127.0.0.1:5031",
    ...options.sharing,
  };
  return vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") return ok({ version: "1.2.3", jwtConfigured: true, restartRequired: false, lanSharing: sharing });
    if (path === "/api/v1/lan-sharing") return ok(sharing);
    if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
    return ok({});
  });
}

it("renders Gateway without device name editing, supports port/scope edits, and launches AllowDevice dialog from next-step guidance", async () => {
  let state: SharingState = {
    enabled: false,
    httpEnabled: true,
    canToggleHTTP: false,
    port: 5031,
    readOnly: false,
    publicURL: "http://127.0.0.1:5031",
  };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") return ok({ version: "1.2.3", jwtConfigured: true, restartRequired: false, lanSharing: state });
    if (path === "/api/v1/lan-sharing") return ok(state);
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
    "让另一台 morning 连接本机",
  ]);
  expect(screen.queryByLabelText("本机名称")).toBeNull();
  expect(screen.queryByLabelText("实例名称")).toBeNull();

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

it("keeps Port and Access scope editable while Gateway is off, hides Browser access until turned on", async () => {
  let state: SharingState = {
    enabled: false,
    httpEnabled: false,
    canToggleHTTP: true,
    port: 5031,
    readOnly: false,
    publicURL: "",
  };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") return ok({ version: "1.2.3", jwtConfigured: true, restartRequired: false, lanSharing: state });
    if (path === "/api/v1/lan-sharing") return ok(state);
    return ok({});
  });
  const put = vi.spyOn(client, "PUT").mockImplementation(async (path: string, req?: unknown) => {
    if (path === "/api/v1/lan-sharing") {
      const body = (req as { body: { httpEnabled?: boolean; port?: number; enabled?: boolean } }).body;
      state = {
        ...state,
        httpEnabled: body.httpEnabled ?? state.httpEnabled,
        port: body.port ?? state.port,
        enabled: body.enabled ?? state.enabled,
        publicURL: (body.httpEnabled ?? state.httpEnabled) ? `http://127.0.0.1:${body.port ?? state.port}` : "",
      };
      return ok(state);
    }
    return ok({});
  });
  const call = vi.fn(async (method: string) => method.endsWith("BrowserAddress") ? { address: "http://127.0.0.1:5039/", error: "" } : undefined);
  Object.defineProperty(window, "morningBridge", { configurable: true, value: { localAdministrator: true } });
  Object.defineProperty(window, "mygo", { configurable: true, value: { call } });
  const toastSuccess = vi.spyOn(toast, "success").mockImplementation(() => "toast");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderGateway(query);

  const httpSwitch = await screen.findByRole("switch", { name: "网关" });
  expect(httpSwitch.getAttribute("aria-checked")).toBe("false");
  expect(screen.queryByRole("heading", { level: 2, name: "浏览器访问" })).toBeNull();

  fireEvent.click(httpSwitch);
  await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/lan-sharing", { body: { httpEnabled: true } }));
  expect(await screen.findByRole("heading", { level: 2, name: "浏览器访问" })).toBeTruthy();
  expect(toastSuccess).toHaveBeenCalledWith("已开启网关");
  query.clear();
});

it("shows read-only lock explanation, disables gateway controls, and preserves custom server reasons", async () => {
  mockNetworkReads({ sharing: { enabled: false, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: true, publicURL: "http://127.0.0.1:5031", reason: fixedReason } });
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

  mockNetworkReads({ sharing: { enabled: false, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: true, publicURL: "http://127.0.0.1:5031", reason: "Different service-provided reason." } });
  const query2 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderGateway(query2);
  expect(await screen.findByText("Different service-provided reason.")).toBeTruthy();
  query.clear();
  query2.clear();
});

it("shows error recovery states when system settings fail to load on Gateway", async () => {
  let mode = "forbidden";
  const sharing: SharingState = { enabled: false, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: false, publicURL: "http://127.0.0.1:5031" };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/lan-sharing") return ok(sharing);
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

it("hides fake MCP URLs and disables Copy Setup Prompt when HTTP gateway is off or not listening", async () => {
  const sharing: SharingState = {
    enabled: false,
    httpEnabled: false,
    canToggleHTTP: true,
    port: 5031,
    readOnly: false,
    publicURL: "",
    localURL: "",
    listening: false,
  };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") return ok({ version: "1.2.3", jwtConfigured: true, restartRequired: false, lanSharing: sharing });
    if (path === "/api/v1/lan-sharing") return ok(sharing);
    if (path === "/api/v1/mcp/skill") return ok({ content: "# Morning Skill\nUse /mcp or morning CLI." });
    return ok({});
  });
  const writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderGateway(query);

  expect(await screen.findByText(/morning CLI/)).toBeTruthy();
  expect(screen.queryByText(/127\.0\.0\.1:5031\/mcp/)).toBeNull();
  const copyPromptBtn = screen.getByRole("button", { name: "复制配置提示词" }) as HTMLButtonElement;
  expect(copyPromptBtn.disabled).toBe(true);

  fireEvent.click(screen.getByRole("button", { name: "复制 Skill" }));
  await waitFor(() => expect(writeText).toHaveBeenCalledWith("# Morning Skill\nUse /mcp or morning CLI."));
  query.clear();
});

it("never auto-selects readOnly MORNING_ADMIN_KEY, creates MCP admin key in place without navigation, and copies exact setup prompt", async () => {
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
  let apiKeys = [
    {
      id: "env_admin",
      name: "MORNING_ADMIN_KEY",
      key: "mk_env_readonly_secret",
      admin: true,
      readOnly: true,
      status: 1 as const,
      allChannels: false,
      allChannelsReadOnly: false,
      channelAccess: false,
      morningAccess: false,
      libraryRead: false,
      channelPermissions: [],
    },
    {
      id: "key_non_admin",
      name: "MCP",
      key: "mk_member_secret",
      admin: false,
      readOnly: false,
      status: 1 as const,
      allChannels: false,
      allChannelsReadOnly: false,
      channelAccess: false,
      morningAccess: false,
      libraryRead: false,
      channelPermissions: [],
    },
  ];
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") return ok({ version: "1.2.3", jwtConfigured: true, restartRequired: false, lanSharing: sharing });
    if (path === "/api/v1/lan-sharing") return ok(sharing);
    if (path === "/api/v1/apikeys") return ok({ items: apiKeys, pagination: { hasMoreAfter: false } });
    if (path === "/api/v1/mcp/skill") return ok({ content: "# Skill" });
    return ok({});
  });
  const post = vi.spyOn(client, "POST").mockImplementation(async (path: string, req?: unknown) => {
    if (path === "/api/v1/apikeys") {
      const body = (req as { body: { name: string; admin: boolean } }).body;
      const created = {
        id: "key_created_mcp",
        name: body.name,
        key: "mk_created_admin_secret",
        admin: body.admin,
        readOnly: false,
        status: 1 as const,
        allChannels: false,
        allChannelsReadOnly: false,
        channelAccess: false,
        morningAccess: false,
        libraryRead: false,
        channelPermissions: [],
      };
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

  const keySelect = (await screen.findByLabelText("管理员 API Key")) as HTMLSelectElement;
  expect(keySelect.value).toBe("");
  expect((screen.getByRole("button", { name: "复制配置提示词" }) as HTMLButtonElement).disabled).toBe(true);
  expect(screen.getByRole("option", { name: "MORNING_ADMIN_KEY (只读)" })).toBeTruthy();
  expect(screen.queryByRole("option", { name: "MCP" })).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: "一键创建管理员 Key" }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/apikeys", { body: { name: "MCP", admin: true } }));
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(screen.getByRole("heading", { level: 1, name: "网关" })).toBeTruthy();
  await waitFor(() => expect((screen.getByLabelText("管理员 API Key") as HTMLSelectElement).value).toBe("key_created_mcp"));
  expect(toastSuccess).toHaveBeenCalledWith("已创建管理员 Key「MCP」");

  const copyPromptBtn = screen.getByRole("button", { name: "复制配置提示词" }) as HTMLButtonElement;
  expect(copyPromptBtn.disabled).toBe(false);
  fireEvent.click(copyPromptBtn);
  await waitFor(() => expect(writeText).toHaveBeenCalledTimes(1));
  const fullPrompt = writeText.mock.calls[0][0] as string;
  expect(fullPrompt).toContain("http://127.0.0.1:5031/mcp");
  expect(fullPrompt).toContain("/mcp/compact");
  expect(fullPrompt).toContain("Authorization: Bearer mk_created_admin_secret");
  expect(fullPrompt).toContain("NO_PROXY=127.0.0.1,localhost");
  expect(fullPrompt).toContain("morning skill print");

  const modeGroup = screen.getByRole("radiogroup", { name: "工具模式" });
  fireEvent.click(within(modeGroup).getByRole("radio", { name: "精简按需 (/mcp/compact)" }));
  fireEvent.click(copyPromptBtn);
  await waitFor(() => expect(writeText).toHaveBeenCalledTimes(2));
  const compactPrompt = writeText.mock.calls[1][0] as string;
  expect(compactPrompt).toContain("端点：http://127.0.0.1:5031/mcp/compact");

  act(() => chooseLocale("en"));
  expect(container.textContent).not.toMatch(/[\u3400-\u9fff]/);
  query.clear();
});

it("prefers publicURL or lanURLs over localURL when accessed from a non-loopback hostname and auto-selects active non-readOnly MCP key", async () => {
  const originalLocation = window.location;
  Object.defineProperty(window, "location", {
    configurable: true,
    value: new URL("http://192.168.1.99:5031/admin/network"),
  });
  try {
    const sharing: SharingState = {
      enabled: true,
      httpEnabled: true,
      canToggleHTTP: false,
      port: 5031,
      readOnly: false,
      localURL: "http://127.0.0.1:5031",
      publicURL: "https://morning.example.com",
      lanURLs: ["http://192.168.1.10:5031"],
      listening: true,
    };
    vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
      if (path === "/api/v1/system-settings") return ok({ version: "1.2.3", jwtConfigured: true, restartRequired: false, lanSharing: sharing });
      if (path === "/api/v1/lan-sharing") return ok(sharing);
      if (path === "/api/v1/apikeys") {
        return ok({
          items: [
            {
              id: "key_mcp_active",
              name: "MCP",
              key: "mk_existing_mcp_secret",
              admin: true,
              readOnly: false,
              status: 1 as const,
              allChannels: false,
              allChannelsReadOnly: false,
              channelAccess: false,
              morningAccess: false,
              libraryRead: false,
              channelPermissions: [],
            },
          ],
          pagination: { hasMoreAfter: false },
        });
      }
      return ok({});
    });
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });

    const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderGateway(query);

    const addressSelect = (await screen.findByLabelText("接入地址")) as HTMLSelectElement;
    expect(addressSelect.value).toBe("https://morning.example.com");
    await waitFor(() => expect((screen.getByLabelText("管理员 API Key") as HTMLSelectElement).value).toBe("key_mcp_active"));

    fireEvent.click(screen.getByRole("button", { name: "复制配置提示词" }));
    await waitFor(() => expect(writeText).toHaveBeenCalledTimes(1));
    const prompt = writeText.mock.calls[0][0] as string;
    expect(prompt).toContain("https://morning.example.com/mcp");
    expect(prompt).toContain("Authorization: Bearer mk_existing_mcp_secret");
    query.clear();
  } finally {
    Object.defineProperty(window, "location", { configurable: true, value: originalLocation });
  }
});

it("drops a newly created MCP key when a subsequent apikeys refetch omits it", async () => {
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
  let serverKeys: {
    id: string;
    name: string;
    key: string;
    admin: boolean;
    readOnly: boolean;
    status: 1 | 2;
    allChannels: boolean;
    allChannelsReadOnly: boolean;
    channelAccess: boolean;
    morningAccess: boolean;
    libraryRead: boolean;
    channelPermissions: never[];
  }[] = [];

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") return ok({ version: "1.2.3", jwtConfigured: true, restartRequired: false, lanSharing: sharing });
    if (path === "/api/v1/lan-sharing") return ok(sharing);
    if (path === "/api/v1/apikeys") return ok({ items: serverKeys, pagination: { hasMoreAfter: false } });
    return ok({});
  });
  vi.spyOn(client, "POST").mockImplementation(async (path: string) => {
    if (path === "/api/v1/apikeys") {
      const created = {
        id: "key_ephemeral_mcp",
        name: "MCP",
        key: "mk_ephemeral_secret",
        admin: true,
        readOnly: false,
        status: 1 as const,
        allChannels: false,
        allChannelsReadOnly: false,
        channelAccess: false,
        morningAccess: false,
        libraryRead: false,
        channelPermissions: [],
      };
      serverKeys = [created];
      return ok(created);
    }
    return ok({});
  });
  vi.spyOn(toast, "success").mockImplementation(() => "toast");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderGateway(query);

  fireEvent.click(await screen.findByRole("button", { name: "一键创建管理员 Key" }));
  await waitFor(() => expect((screen.getByLabelText("管理员 API Key") as HTMLSelectElement).value).toBe("key_ephemeral_mcp"));
  expect((screen.getByRole("button", { name: "复制配置提示词" }) as HTMLButtonElement).disabled).toBe(false);

  serverKeys = [];
  await act(async () => {
    await query.refetchQueries({ queryKey: ["admin", "apikeys-summary"] });
  });

  await waitFor(() => expect((screen.getByLabelText("管理员 API Key") as HTMLSelectElement).value).toBe(""));
  expect(screen.queryByRole("option", { name: "MCP" })).toBeNull();
  expect((screen.getByRole("button", { name: "复制配置提示词" }) as HTMLButtonElement).disabled).toBe(true);
  query.clear();
});
