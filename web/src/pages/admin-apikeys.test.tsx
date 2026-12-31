// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import type { Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { adminKeys } from "@/lib/admin-queries";
import { client } from "@/lib/api";
import { events } from "@/lib/events";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { adminAPIKeysChinese as copy, adminAPIKeysEnglish } from "@/locales/admin-apikeys";
import { operationsControlsText } from "@/locales/operations-controls";
import AdminAPIKeysPage from "./admin-apikeys";
import { AdminAPIKeyEditPage, AdminAPIKeyNewPage } from "./admin-apikey-form";

const mounted = vi.hoisted(() => {
  window.matchMedia = ((media: string) => ({ matches: true, media, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
  return { root: undefined as Root | undefined };
});

beforeEach(() => {
  chooseLocale("zh-Hans");
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
});
vi.mock("react-dom/client", async (importOriginal) => {
  const original = await importOriginal<typeof import("react-dom/client")>();
  return { ...original, createRoot: (...args: Parameters<typeof original.createRoot>) => (mounted.root = original.createRoot(...args)) };
});

afterEach(async () => {
  cleanup();
  await act(async () => mounted.root?.unmount());
  mounted.root = undefined;
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  Reflect.deleteProperty(navigator, "clipboard");
  window.history.replaceState(null, "", "/");
  document.body.innerHTML = "";
});

function renderAPIKeys(query: QueryClient, initialPath = "/admin/apikeys") {
  const root = createRootRoute();
  const listRoute = createRoute({ getParentRoute: () => root, path: "/admin/apikeys", component: AdminAPIKeysPage });
  const newRoute = createRoute({
    getParentRoute: () => root,
    path: "/admin/apikeys/new",
    validateSearch: (s: Record<string, unknown>) => ({
      preset: typeof s.preset === "string" ? s.preset : undefined,
      from: typeof s.from === "string" ? s.from : undefined,
      remoteID: typeof s.remoteID === "string" ? s.remoteID : undefined,
    }),
    component: AdminAPIKeyNewPage,
  });
  const editRoute = createRoute({
    getParentRoute: () => root,
    path: "/admin/apikeys/$apiKeyID",
    validateSearch: (s: Record<string, unknown>) => ({
      from: typeof s.from === "string" ? s.from : undefined,
      remoteID: typeof s.remoteID === "string" ? s.remoteID : undefined,
    }),
    component: AdminAPIKeyEditPage,
  });
  const router = createRouter({
    routeTree: root.addChildren([listRoute, newRoute, editRoute]),
    history: createMemoryHistory({ initialEntries: [initialPath] }),
  });
  return {
    router,
    ...render(
      <QueryClientProvider client={query}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    ),
  };
}

it.each([true, false])("keeps the rotated key visible and console access usable (self=%s)", async (self) => {
  vi.resetModules();
  window.scrollTo = () => {};
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  window.matchMedia = ((media: string) => ({ matches: true, media, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
  window.history.replaceState(null, "", "/admin/apikeys");
  document.body.innerHTML = '<div id="root"></div>';
  const NativeRequest = globalThis.Request;
  vi.stubGlobal("Request", class extends NativeRequest {
    constructor(input: RequestInfo | URL, init?: RequestInit) {
      super(typeof input === "string" ? new URL(input, window.location.origin) : input, init);
    }
  });
  let currentValue = "sk-old-secret";
  let sessionValue = currentValue;
  let refreshed = false;
  const principal = { kind: "apikey", admin: true, apiKeyID: self ? "key_target" : "key_other", channelAccess: false, allChannels: false, channelPermissions: [] };
  let sessionPrincipal = principal;
  let copied = "";
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText: async (value: string) => { copied = value; } } });
  const ok = (data: unknown) => new Response(JSON.stringify({ code: "ok", data }), { headers: { "Content-Type": "application/json" } });
  const denied = () => new Response(JSON.stringify({ code: "auth.session_expired", message: "Session revoked" }), { status: 401, headers: { "Content-Type": "application/json" } });
  vi.stubGlobal("fetch", vi.fn(async (req: Request) => {
    const path = new URL(req.url).pathname;
    if (path === "/api/v1/login") {
      const body = await req.json();
      if (body.key !== currentValue) return denied();
      sessionValue = body.key;
      sessionPrincipal = { ...principal, apiKeyID: "key_target" };
      return ok(sessionPrincipal);
    }
    if (self && sessionValue !== currentValue) return denied();
    if (req.method === "PUT" && path === "/api/v1/apikeys/key_target/key") {
      currentValue = "sk-new-secret";
      return ok({ id: "key_target", key: currentValue });
    }
    if (path === "/api/v1/me") return ok(sessionPrincipal);
    if (path === "/api/v1/system-settings") return ok({ version: "1.0.0", jwtConfigured: true, restartRequired: false, lanSharing: { enabled: true, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: false, publicURL: "", lanURLs: ["http://192.168.1.36:5031"] } });
    if (path === "/api/v1/apikeys") {
      refreshed = currentValue === "sk-new-secret";
      return ok({ items: [{ id: "key_target", name: refreshed ? "Refreshed key" : "Target key", key: currentValue, admin: true, readOnly: false, status: 1, allChannels: false, allChannelsReadOnly: false, channelPermissions: [], channelAccess: false, morningAccess: false, workspaceRead: false }], pagination: {} });
    }
    return ok({ items: [], pagination: {} });
  }));
  await act(async () => { await import("../main"); });
  fireEvent.pointerDown(await screen.findByRole("button", { name: formatMessage(operationsControlsText.actionsFor, { name: "Target key" }) }), { button: 0, ctrlKey: false, pointerType: "mouse" });
  fireEvent.click(await screen.findByRole("menuitem", { name: copy.replaceAction }));
  fireEvent.click(await screen.findByRole("button", { name: copy.replace }));
  await waitFor(() => expect(refreshed || !!screen.queryByRole("button", { name: "登录" })).toBe(true));
  expect(document.body.textContent).toContain("sk-new-secret");
  expect(refreshed).toBe(true);
  const dialog = screen.getByRole("dialog");
  expect(within(dialog).getByText("sk-new-secret")).toBeTruthy();
  fireEvent.click(within(dialog).getByRole("button", { name: copy.copied }));
  await waitFor(() => expect(copied).toBe("sk-new-secret"));
  fireEvent.click(within(dialog).getByRole("button", { name: copy.done }));
  expect(await screen.findByRole("button", { name: "Refreshed key 的操作" })).toBeTruthy();
  expect(window.location.pathname).toBe("/admin/apikeys");
});

it("renders 6-column API keys layout with linked devices, registered channels, lastUsed, SecretDialog, and connectivity summary", async () => {
  window.scrollTo = () => {};
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") {
      return ok({
        version: "1.0.0",
        jwtConfigured: true,
        restartRequired: false,
        lanSharing: { enabled: true, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: false, publicURL: "", lanURLs: ["http://192.168.1.36:5031"] },
      });
    }
    if (path === "/api/v1/apikeys") {
      return ok({
        items: [
          {
            id: "key_dev",
            name: "AlexMBP",
            key: "sk-device-secret-1234",
            admin: false,
            readOnly: false,
            status: 1,
            allChannels: true,
            allChannelsReadOnly: true,
            channelPermissions: [],
            channelAccess: false,
            morningAccess: true,
            workspaceRead: false,
            linkedDevices: [{ id: "mo_mbp5", name: "AlexMBP" }],
          },
          {
            id: "key_unused",
            name: "Device Link 12-24 23:30",
            key: "sk-unused-secret-5678",
            admin: false,
            readOnly: false,
            status: 1,
            allChannels: false,
            allChannelsReadOnly: false,
            channelPermissions: [],
            channelAccess: false,
            morningAccess: true,
            workspaceRead: false,
            linkedDevices: [],
          },
          {
            id: "key_ch",
            name: "Discord接入",
            key: "sk-chan-secret-9999",
            admin: false,
            readOnly: false,
            status: 1,
            allChannels: false,
            allChannelsReadOnly: false,
            channelPermissions: [],
            channelAccess: true,
            morningAccess: false,
            workspaceRead: false,
            registeredChannels: [{ id: "ch_dc1", name: "家庭Discord", type: "discord" }],
          },
        ],
        pagination: {},
      });
    }
    return ok({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, apiKeyID: "key_other", channelPermissions: [] });
  const { container } = renderAPIKeys(query);
  try {
    expect(await screen.findByText("Device Link 12-24 23:30")).toBeTruthy();
    expect(container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");

    const headers = screen.getAllByRole("columnheader").map((th) => th.textContent?.trim());
    expect(headers).toEqual(["名称", "Key", "权限", "关联", "最近使用", "状态", ""]);

    const devLinks = screen.getAllByRole("link", { name: "AlexMBP" });
    expect(devLinks.some((el) => el.getAttribute("href") === "/admin/apikeys/key_dev")).toBe(true);
    expect(devLinks.some((el) => el.getAttribute("href") === "/admin/remotes/mo_mbp5")).toBe(true);

    const chLink = screen.getByRole("link", { name: "家庭Discord" });
    expect(chLink.getAttribute("href")).toBe("/channels/ch_dc1/info");

    expect(screen.getByText(copy.noLinkedDeviceYet)).toBeTruthy();
    expect(screen.getByText(copy.channelRegisterSummary)).toBeTruthy();
    expect(screen.getByText("http://192.168.1.36:5031")).toBeTruthy();
    expect(screen.getByText("2 个，其中 1 个还没有设备使用")).toBeTruthy();

    fireEvent.pointerDown(screen.getByRole("button", { name: formatMessage(operationsControlsText.actionsFor, { name: "AlexMBP" }) }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(await screen.findByRole("menuitem", { name: copy.viewKeyAction }));
    const secretDlg = await screen.findByRole("dialog");
    expect(within(secretDlg).getByText("sk-device-secret-1234")).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("navigates to full-page /admin/apikeys/new, guards empty permission, handles embedded gateway states, and renders receipt view with zero form modal", async () => {
  window.scrollTo = () => {};
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;
  let sharing = { enabled: false, httpEnabled: false, canToggleHTTP: true, port: 5031, readOnly: false, publicURL: "", lanURLs: [] as string[] };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") return ok({ version: "1.0.0", jwtConfigured: true, restartRequired: false, lanSharing: sharing });
    if (path === "/api/v1/apikeys") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/channels") return ok({ items: [{ id: "ch_1", name: "家庭Discord", type: "discord" }], pagination: {} });
    return ok({ items: [], pagination: {} });
  });
  const put = vi.spyOn(client, "PUT").mockImplementation(async (path: string) => {
    if (path === "/api/v1/lan-sharing") {
      sharing = { ...sharing, httpEnabled: true, enabled: true, lanURLs: ["http://192.168.1.36:5031"] };
      return ok(sharing);
    }
    return ok({});
  });
  const post = vi.spyOn(client, "POST").mockImplementation(async (_path: string, opts: unknown) => {
    const body = (opts as { body: Record<string, unknown> }).body;
    return ok({ ...body, id: "key_new", name: body.name || "Device Link 12-24 23:30", key: "sk-hub-only-secret" });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { router } = renderAPIKeys(query);
  try {
    fireEvent.click(await screen.findByRole("link", { name: copy.createKey }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/admin/apikeys/new"));
    expect(screen.queryByRole("dialog")).toBeNull();

    expect(await screen.findByText("网关还没有开启")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "开启并允许局域网访问" }));
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/lan-sharing", { body: { httpEnabled: true, enabled: true } }));
    expect(await screen.findByText("http://192.168.1.36:5031")).toBeTruthy();

    const scopeGroup = screen.getByRole("radiogroup", { name: copy.channelScopeAria });
    fireEvent.click(within(scopeGroup).getByRole("radio", { name: copy.scopeNone }));
    const submitBtn = screen.getByRole("button", { name: copy.create }) as HTMLButtonElement;
    expect(submitBtn.disabled).toBe(false);

    const shareBackSwitch = screen.getByRole("switch", { name: copy.allowPeerShare });
    fireEvent.click(shareBackSwitch);
    expect(submitBtn.disabled).toBe(true);
    expect(screen.getByRole("alert").textContent).toContain(copy.emptyDeviceLinkPermission);

    fireEvent.click(shareBackSwitch);
    expect(submitBtn.disabled).toBe(false);
    fireEvent.click(submitBtn);

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/apikeys", {
      body: {
        name: expect.stringMatching(/^设备互联 · \d{2}-\d{2} \d{2}:\d{2}$/),
        status: 1,
        admin: false,
        allChannels: false,
        allChannelsReadOnly: false,
        channelPermissions: [],
        channelAccess: false,
        morningAccess: true,
        workspaceRead: false,
      },
    }));
    expect(await screen.findByText("sk-hub-only-secret")).toBeTruthy();
    expect(screen.getByText("http://192.168.1.36:5031")).toBeTruthy();
    expect(screen.getByText(copy.createdPasswordHint)).toBeTruthy();
    expect(screen.queryByRole("dialog")).toBeNull();
  } finally {
    query.clear();
  }
});

it.each([
  ["zh-Hans", copy.active, copy.disabled],
  ["en", adminAPIKeysEnglish.active, adminAPIKeysEnglish.disabled],
] as const)("renders legacy non-1 statuses (0, 4, 5) as disabled (%s)", async (locale, activeLabel, disabledLabel) => {
  chooseLocale(locale);
  window.scrollTo = () => {};
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/apikeys") {
      return ok({
        items: [
          { id: "key_active", name: "Active key", key: "sk-active-secret-1111", admin: false, readOnly: false, status: 1, allChannels: false, allChannelsReadOnly: false, channelPermissions: [], channelAccess: false, morningAccess: false, workspaceRead: false },
          { id: "key_reset", name: "Legacy reset", key: "sk-reset-secret-0000", admin: false, readOnly: false, status: 0, allChannels: false, allChannelsReadOnly: false, channelPermissions: [], channelAccess: false, morningAccess: false, workspaceRead: false },
          { id: "key_expired", name: "Legacy expired", key: "sk-expired-secret-4444", admin: false, readOnly: false, status: 4, allChannels: false, allChannelsReadOnly: false, channelPermissions: [], channelAccess: false, morningAccess: false, workspaceRead: false },
        ],
        pagination: {},
      });
    }
    return ok({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderAPIKeys(query);
  try {
    expect(await screen.findByText("Legacy expired")).toBeTruthy();
    const activeCells = within(screen.getByText("Active key").closest("tr")!).getAllByRole("cell");
    expect(activeCells[5].textContent?.trim()).toBe(activeLabel);

    for (const name of ["Legacy reset", "Legacy expired"] as const) {
      const statusText = within(screen.getByText(name).closest("tr")!).getAllByRole("cell")[5].textContent?.trim();
      expect(statusText).toBe(disabledLabel);
    }
  } finally {
    query.clear();
  }
});

it("renders GatewayStates on full-page /admin/apikeys/new for env-locked and Docker missing external URL", async () => {
  window.scrollTo = () => {};
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;
  let sharing = { enabled: false, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: true, publicURL: "http://127.0.0.1:5031", lanURLs: [] as string[] };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") return ok({ version: "1.0.0", jwtConfigured: true, restartRequired: false, lanSharing: sharing });
    if (path === "/api/v1/apikeys") return ok({ items: [], pagination: {} });
    return ok({ items: [], pagination: {} });
  });
  vi.spyOn(client, "POST").mockResolvedValue(ok({ id: "k_docker", name: "Docker", key: "sk-docker-key", status: 1 }) as never);

  const q1 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderAPIKeys(q1, "/admin/apikeys/new");
  expect(await screen.findByText("监听地址由 MORNING_HTTP_ADDR 固定")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "开启并允许局域网访问" })).toBeNull();
  expect(screen.queryByRole("button", { name: "允许局域网访问" })).toBeNull();
  cleanup();
  q1.clear();

  sharing = { enabled: true, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: false, publicURL: "http://172.17.0.2:5031", publicURLExplicit: false, lanURLs: ["http://172.17.0.2:5031"] } as never;
  const q2 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderAPIKeys(q2);
  expect(await screen.findByText(copy.summaryAddressMissingBadge)).toBeTruthy();
  expect(screen.getByText(copy.summaryAddressMissingHint)).toBeTruthy();
  expect(screen.queryByText("http://172.17.0.2:5031")).toBeNull();
  fireEvent.click(await screen.findByRole("link", { name: copy.createKey }));
  const extInput = await screen.findByLabelText("外部访问地址");
  fireEvent.change(extInput, { target: { value: "https://docker.example.com" } });
  fireEvent.click(screen.getByRole("button", { name: copy.create }));
  expect(await screen.findByText("https://docker.example.com")).toBeTruthy();
  expect(screen.getByText("sk-docker-key")).toBeTruthy();
  cleanup();
  q2.clear();

  sharing = { enabled: false, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: true, publicURL: "http://127.0.0.1:5031", lanURLs: [] };
  const q3 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderAPIKeys(q3, "/admin/apikeys/new");
  fireEvent.click(await screen.findByRole("button", { name: copy.create }));
  expect(await screen.findByText(copy.addressUnavailableTitle)).toBeTruthy();
  expect(screen.getByText("sk-docker-key")).toBeTruthy();
  expect(screen.queryByText(/127\.0\.0\.1/)).toBeNull();
  q3.clear();
});

it("M16: intercepts leaving a dirty /admin/apikeys/new page with DirtyLeaveDialog and preserves draft on keep editing", async () => {
  window.scrollTo = () => {};
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") return ok({ version: "1.0.0", jwtConfigured: true, restartRequired: false, lanSharing: { enabled: true, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: false, publicURL: "https://hub.example.com", publicURLExplicit: true, lanURLs: ["https://hub.example.com"] } });
    if (path === "/api/v1/apikeys") return ok({ items: [], pagination: {} });
    return ok({ items: [], pagination: {} });
  });

  const q = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { router } = renderAPIKeys(q, "/admin/apikeys/new");
  fireEvent.change(await screen.findByLabelText(copy.name), { target: { value: "Unsaved Draft Key" } });

  fireEvent.click(screen.getByRole("button", { name: copy.cancel }));
  const confirm = await screen.findByRole("alertdialog");
  expect(within(confirm).getByText(copy.discardDraftPrompt)).toBeTruthy();
  fireEvent.click(within(confirm).getByRole("button", { name: copy.discardDraftKeepEditing }));
  expect((screen.getByLabelText(copy.name) as HTMLInputElement).value).toBe("Unsaved Draft Key");
  expect(router.state.location.pathname).toBe("/admin/apikeys/new");

  fireEvent.click(screen.getByRole("button", { name: copy.cancel }));
  const confirm2 = await screen.findByRole("alertdialog");
  fireEvent.click(within(confirm2).getByRole("button", { name: copy.discardDraftConfirm }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/apikeys"));
  q.clear();
});

it("edits an existing API key on /admin/apikeys/$apiKeyID", async () => {
  window.scrollTo = () => {};
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/apikeys/{apiKeyID}") {
      return ok({
        id: "key_edit_1",
        name: "Office Mac",
        key: "sk-office-1234",
        admin: false,
        readOnly: false,
        status: 1,
        allChannels: true,
        allChannelsReadOnly: true,
        channelPermissions: [],
        channelAccess: false,
        morningAccess: true,
        workspaceRead: false,
      });
    }
    return ok({ items: [], pagination: {} });
  });
  const put = vi.spyOn(client, "PUT").mockResolvedValue(ok({ id: "key_edit_1", name: "Studio Mac", status: 1 }));

  const q = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { router } = renderAPIKeys(q, "/admin/apikeys/key_edit_1");
  try {
    expect(await screen.findByRole("heading", { level: 1, name: "Office Mac" })).toBeTruthy();
    fireEvent.change(screen.getByLabelText(copy.name), { target: { value: "Studio Mac" } });
    fireEvent.click(screen.getByRole("button", { name: copy.save }));
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith("/api/v1/apikeys/{apiKeyID}", {
        params: { path: { apiKeyID: "key_edit_1" } },
        body: expect.objectContaining({ name: "Studio Mac", status: 1 }),
      }),
    );
    await waitFor(() => expect(router.state.location.pathname).toBe("/admin/apikeys"));
  } finally {
    q.clear();
  }
});

it("M6/M17: updates linked devices and unused device key count live on AdminAPIKeysPage when remote.updated arrives", async () => {
  window.scrollTo = () => {};
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;

  const listeners: ((ev: { id: string; source: string; type: string; data: unknown }) => void)[] = [];
  vi.spyOn(events, "subscribe").mockImplementation(((cb: (ev: { id: string; source: string; type: string; data: unknown }) => void) => {
    listeners.push(cb);
    return () => {};
  }) as never);

  let linkedDevices: { id: string; name: string }[] = [];
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return ok({ admin: true, subject: "admin" });
    if (path === "/api/v1/system-settings") {
      return ok({
        version: "1.0.0",
        jwtConfigured: true,
        restartRequired: false,
        lanSharing: {
          enabled: true,
          httpEnabled: true,
          canToggleHTTP: false,
          port: 5031,
          readOnly: false,
          publicURL: "https://hub.example.com",
          publicURLExplicit: true,
          lanURLs: ["https://hub.example.com"],
        },
      });
    }
    if (path === "/api/v1/apikeys") {
      return ok({
        items: [
          {
            id: "key_live_1",
            name: "Studio Pairing Key",
            key: "sk-live-pair-1234",
            status: 1,
            admin: false,
            readOnly: false,
            allChannels: false,
            allChannelsReadOnly: false,
            channelAccess: false,
            morningAccess: true,
            workspaceRead: false,
            channelPermissions: [],
            linkedDevices,
          },
        ],
        pagination: {},
      });
    }
    return ok({ items: [], pagination: {} });
  });

  const q = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderAPIKeys(q);
  expect(await screen.findByText("Studio Pairing Key")).toBeTruthy();
  expect(await screen.findByText("1 个，其中 1 个还没有设备使用")).toBeTruthy();
  expect(screen.queryByText("Alex Studio")).toBeNull();

  await waitFor(() => expect(listeners.length).toBeGreaterThan(0));
  linkedDevices = [{ id: "mo_studio", name: "Alex Studio" }];
  await act(async () => {
    for (const cb of listeners) {
      cb({ id: "ev_1", source: "/remotes/mo_studio", type: "remote.updated", data: { reason: "inbound_connected" } });
    }
  });

  expect(await screen.findByText("Alex Studio")).toBeTruthy();
  expect(await screen.findByText("共 1 个")).toBeTruthy();
  expect(screen.queryByText("1 个，其中 1 个还没有设备使用")).toBeNull();
  q.clear();
});

it.each([
  ["zh-Hans", copy.createKey, copy.create, "设备互联 · "],
  ["en", adminAPIKeysEnglish.createKey, adminAPIKeysEnglish.create, "Device Link · "],
] as const)("F5: formats blank API key default name with locale and browser local time (%s)", async (locale, openLabel, submitLabel, expectedPrefix) => {
  chooseLocale(locale);
  const fixedLocal = new Date(2026, 11, 25, 10, 35, 0);
  vi.useFakeTimers({ now: fixedLocal, shouldAdvanceTime: true });
  window.scrollTo = () => {};
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/system-settings") {
      return ok({ version: "1.0.0", jwtConfigured: true, restartRequired: false, lanSharing: { enabled: true, httpEnabled: true, canToggleHTTP: true, port: 5031, readOnly: false, lanURLs: ["http://192.168.1.36:5031"] } });
    }
    if (path === "/api/v1/apikeys") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
    return ok({ items: [], pagination: {} });
  });
  const post = vi.spyOn(client, "POST").mockImplementation(async (_path: string, opts: unknown) => {
    const body = (opts as { body: Record<string, unknown> }).body;
    return ok({ ...body, id: "key_loc", key: "sk-local-name-secret" });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderAPIKeys(query);
  try {
    fireEvent.click(await screen.findByRole("link", { name: openLabel }));
    fireEvent.click(await screen.findByRole("button", { name: submitLabel }));
    await waitFor(() =>
      expect(post).toHaveBeenCalledWith(
        "/api/v1/apikeys",
        expect.objectContaining({
          body: expect.objectContaining({
            name: `${expectedPrefix}12-25 10:35`,
          }),
        }),
      ),
    );
  } finally {
    vi.useRealTimers();
    query.clear();
  }
});

it("M1: preserves disabled status when cancelling edit, disabling key in list, re-entering edit, and renaming", async () => {
  window.scrollTo = () => {};
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;

  let keyRecord = {
    id: "key_m1",
    name: "Office Key",
    key: "sk-m1-secret-1234",
    admin: false,
    readOnly: false,
    status: 1,
    allChannels: true,
    allChannelsReadOnly: true,
    channelPermissions: [],
    channelAccess: false,
    morningAccess: true,
    workspaceRead: false,
  };

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/apikeys") return ok({ items: [{ ...keyRecord }], pagination: {} });
    if (path === "/api/v1/apikeys/{apiKeyID}") return ok({ ...keyRecord });
    return ok({ items: [], pagination: {} });
  });
  const put = vi.spyOn(client, "PUT").mockImplementation(async (_path: string, opts: unknown) => {
    const body = (opts as { body: Partial<typeof keyRecord> }).body;
    keyRecord = { ...keyRecord, ...body };
    return ok({ ...keyRecord });
  });

  const q = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { router } = renderAPIKeys(q, "/admin/apikeys/key_m1");
  try {
    expect(await screen.findByRole("heading", { level: 1, name: "Office Key" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: copy.status }).getAttribute("aria-checked")).toBe("true");

    fireEvent.click(screen.getByRole("button", { name: copy.cancel }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/admin/apikeys"));

    fireEvent.pointerDown(
      await screen.findByRole("button", { name: formatMessage(operationsControlsText.actionsFor, { name: "Office Key" }) }),
      { button: 0, ctrlKey: false, pointerType: "mouse" },
    );
    fireEvent.click(await screen.findByRole("menuitem", { name: copy.disable }));
    await waitFor(() => expect(keyRecord.status).toBe(2));

    fireEvent.click(await screen.findByRole("link", { name: "Office Key" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/admin/apikeys/key_m1"));
    await waitFor(() => expect(screen.getByRole("switch", { name: copy.status }).getAttribute("aria-checked")).toBe("false"));

    fireEvent.change(screen.getByLabelText(copy.name), { target: { value: "Office Key Renamed" } });
    fireEvent.click(screen.getByRole("button", { name: copy.save }));
    await waitFor(() =>
      expect(put).toHaveBeenLastCalledWith("/api/v1/apikeys/{apiKeyID}", {
        params: { path: { apiKeyID: "key_m1" } },
        body: expect.objectContaining({ name: "Office Key Renamed", status: 2 }),
      }),
    );
    expect(keyRecord.status).toBe(2);
  } finally {
    q.clear();
  }
});

it("M7: navigates to API key edit page when clicking a non-interactive cell on an editable row, while ignoring buttons and read-only env rows", async () => {
  window.scrollTo = () => {};
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;
  const editableKey = {
    id: "key_click_1",
    name: "Clickable Key",
    key: "sk-click-secret-1234",
    admin: false,
    readOnly: false,
    status: 1,
    allChannels: false,
    allChannelsReadOnly: false,
    channelPermissions: [],
    channelAccess: true,
    morningAccess: false,
    workspaceRead: false,
  };
  const envKey = {
    id: "key_env_1",
    name: "Env Key",
    key: "sk-env-secret-9999",
    admin: true,
    readOnly: true,
    status: 1,
    allChannels: false,
    allChannelsReadOnly: false,
    channelPermissions: [],
    channelAccess: false,
    morningAccess: false,
    workspaceRead: false,
  };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/apikeys") return ok({ items: [editableKey, envKey], pagination: {} });
    if (path === "/api/v1/apikeys/{apiKeyID}") return ok(editableKey);
    return ok({ items: [], pagination: {} });
  });

  const q = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { router } = renderAPIKeys(q);
  try {
    const envRow = (await screen.findByText("Env Key")).closest("tr")!;
    fireEvent.click(within(envRow).getAllByRole("cell")[2]);
    expect(router.state.location.pathname).toBe("/admin/apikeys");

    const editableRow = screen.getByText("Clickable Key").closest("tr")!;
    fireEvent.click(within(editableRow).getAllByRole("cell")[2]);
    await waitFor(() => expect(router.state.location.pathname).toBe("/admin/apikeys/key_click_1"));
  } finally {
    q.clear();
  }
});

it("syncs background detail refetches when API key edit form is clean, and preserves unsaved edits and leave guard when dirty", async () => {
  window.scrollTo = () => {};
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;

  let serverRecord = {
    id: "key_bg",
    name: "Initial Name",
    key: "sk-bg-secret-1234",
    admin: false,
    readOnly: false,
    status: 1,
    allChannels: true,
    allChannelsReadOnly: true,
    channelPermissions: [],
    channelAccess: false,
    morningAccess: true,
    workspaceRead: false,
  };

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/apikeys/{apiKeyID}") return ok({ ...serverRecord });
    return ok({ items: [], pagination: {} });
  });

  const q = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { router } = renderAPIKeys(q, "/admin/apikeys/key_bg");
  try {
    expect(await screen.findByRole("heading", { level: 1, name: "Initial Name" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: copy.status }).getAttribute("aria-checked")).toBe("true");

    serverRecord = { ...serverRecord, status: 2 };
    await act(async () => {
      await q.invalidateQueries({ queryKey: adminKeys.apiKeyDetail("key_bg") });
    });
    await waitFor(() => expect(screen.getByRole("switch", { name: copy.status }).getAttribute("aria-checked")).toBe("false"));

    const nameInput = screen.getByLabelText(copy.name) as HTMLInputElement;
    fireEvent.change(nameInput, { target: { value: "Unsaved Local Edit" } });
    expect(nameInput.value).toBe("Unsaved Local Edit");

    serverRecord = { ...serverRecord, name: "Remote Changed Name", status: 1 };
    await act(async () => {
      await q.invalidateQueries({ queryKey: adminKeys.apiKeyDetail("key_bg") });
    });
    await waitFor(() => expect(q.isFetching({ queryKey: adminKeys.apiKeyDetail("key_bg") })).toBe(0));

    expect((screen.getByLabelText(copy.name) as HTMLInputElement).value).toBe("Unsaved Local Edit");
    expect(screen.getByRole("switch", { name: copy.status }).getAttribute("aria-checked")).toBe("false");

    fireEvent.click(screen.getByRole("button", { name: copy.cancel }));
    const confirm = await screen.findByRole("alertdialog");
    expect(within(confirm).getByText(copy.discardDraftPrompt)).toBeTruthy();
    expect(router.state.location.pathname).toBe("/admin/apikeys/key_bg");
  } finally {
    q.clear();
  }
});
