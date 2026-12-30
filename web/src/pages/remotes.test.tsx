// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { APIKeysPanel } from "@/components/settings/api-keys-panel";
import { ApiError, client, type APIKey, type Schemas } from "@/lib/api";
import { adminKeys } from "@/lib/admin-queries";
import { invalidateDirectoryAndEntityCaches } from "@/lib/channels";
import { events } from "@/lib/events";
import { sharedToPeerSummary, writeLastRemovedReceipt } from "@/lib/remotes";
import { chooseLocale } from "@/locales/locale-state";
import { remotesChinese as copy } from "@/locales/remotes";
import { AdminAPIKeyNewPage } from "./admin-apikey-form";
import { RemoteConnectPage, RemoteNewPage } from "./remote-connect";
import RemotesPage from "./remotes";

vi.hoisted(() => {
  window.scrollTo = () => {};
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;
  window.matchMedia = ((media: string) => ({ matches: true, media, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });
let query: QueryClient;

beforeEach(() => {
  chooseLocale("zh-Hans");
  writeLastRemovedReceipt(undefined);
});

afterEach(() => {
  cleanup();
  query?.clear();
  writeLastRemovedReceipt(undefined);
  vi.restoreAllMocks();
});

function mount(initialPath = "/admin/remotes") {
  query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const listRoute = createRoute({ getParentRoute: () => root, path: "/admin/remotes", component: RemotesPage });
  const newRoute = createRoute({
    getParentRoute: () => root,
    path: "/admin/remotes/new",
    validateSearch: (s: Record<string, unknown>) => ({ url: typeof s.url === "string" ? s.url : undefined }),
    component: RemoteNewPage,
  });
  const detailRoute = createRoute({
    getParentRoute: () => root,
    path: "/admin/remotes/$remoteID",
    component: () => <div>REMOTE_DETAIL_PAGE</div>,
  });
  const connectRoute = createRoute({
    getParentRoute: () => root,
    path: "/admin/remotes/$remoteID/connect",
    validateSearch: (s: Record<string, unknown>) => ({ mode: typeof s.mode === "string" ? s.mode : undefined }),
    component: RemoteConnectPage,
  });
  const apiKeyNewRoute = createRoute({
    getParentRoute: () => root,
    path: "/admin/apikeys/new",
    validateSearch: (s: Record<string, unknown>) => ({
      preset: typeof s.preset === "string" ? s.preset : undefined,
      from: typeof s.from === "string" ? s.from : undefined,
    }),
    component: AdminAPIKeyNewPage,
  });
  const router = createRouter({
    routeTree: root.addChildren([listRoute, newRoute, detailRoute, connectRoute, apiKeyNewRoute]),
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

const sampleSharing = {
  enabled: true,
  httpEnabled: true,
  canToggleHTTP: false,
  port: 5031,
  readOnly: false,
  publicURL: "",
  lanURLs: ["http://192.168.1.36:5031"],
};

const hubDevice: Schemas["http.RemoteResp"] = {
  id: "mo_hub",
  name: "Team Hub",
  alias: "",
  local: false,
  url: "https://hub.example.com",
  enabled: true,
  outboundConnected: true,
  inboundConnected: false,
  outboundPaused: false,
  inboundPaused: false,
  newChannelPolicy: "ask",
  peerAcceptsShares: false,
  offeredCount: 30,
  enabledCount: 2,
  unseenCount: 3,
  pendingClaimsCount: 0,
  sharedChannelPermissions: [{ channelID: "ch_dc1", readOnly: true }],
  receivedChannelIDs: [],
};

it("renders MainEmpty with dual connect/allow links and navigates AllowDevice to full-page /admin/apikeys/new?preset=device_link", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/morning") return ok({ id: "mo_local", name: "Windows-PC", alias: "" });
    if (path === "/api/v1/system-settings") return ok({ version: "1.0.0", jwtConfigured: true, restartRequired: false, lanSharing: sampleSharing });
    if (path === "/api/v1/remotes") return ok({ items: [] });
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    if (path === "/api/v1/apikeys") return ok({ items: [], pagination: {} });
    return ok({ items: [], pagination: {} });
  }) as never);

  const post = vi.spyOn(client, "POST").mockResolvedValue(ok({
    id: "key_auto",
    name: "Device Link 12-24 23:30",
    key: "sk-auto-generated-key",
    admin: false,
    allChannels: true,
    allChannelsReadOnly: true,
    channelPermissions: [],
    channelAccess: false,
    morningAccess: true,
    workspaceRead: false,
    readOnly: false,
    status: 1,
  }) as never);

  const { router } = mount();
  expect(await screen.findByText(copy.emptyTitle)).toBeTruthy();
  expect(screen.getByText(copy.emptyFootnote)).toBeTruthy();
  expect(screen.getByText("Windows-PC")).toBeTruthy();
  expect(screen.getByRole("link", { name: copy.editDeviceName }).getAttribute("href")).toBe("/admin/system");

  fireEvent.click(screen.getByRole("link", { name: new RegExp(copy.allowDevice) }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/apikeys/new"));
  expect(screen.queryByRole("dialog")).toBeNull();
  fireEvent.click(await screen.findByRole("button", { name: "创建 API Key" }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/apikeys", expect.objectContaining({
    body: expect.objectContaining({
      name: expect.stringMatching(/^设备互联 · \d{2}-\d{2} \d{2}:\d{2}$/),
      allChannels: true,
      allChannelsReadOnly: true,
      morningAccess: true,
    }),
  })));
  expect(await screen.findByText("sk-auto-generated-key")).toBeTruthy();
  expect(screen.getByText("http://192.168.1.36:5031")).toBeTruthy();
});

it("renders Main list with connectivity summary, pending claims banner, AfterRemove receipt, and ImpactMatrix", async () => {
  writeLastRemovedReceipt({
    deviceID: "mo_old",
    deviceName: "Old Hub",
    url: "https://old.example.com",
    archivedCount: 24,
    mode: "standard",
    removedAt: Date.now(),
  });
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/morning") return ok({ id: "mo_local", name: "Windows-PC", alias: "" });
    if (path === "/api/v1/system-settings") return ok({ version: "1.0.0", jwtConfigured: true, restartRequired: false, lanSharing: sampleSharing });
    if (path === "/api/v1/remotes") return ok({ items: [hubDevice] });
    if (path === "/api/v1/channel-claims") {
      return ok({
        items: [{
          id: "cl_1",
          channelID: "ch_a3k9",
          kind: "replacement",
          status: "pending",
          currentMorningID: "mo_mac1",
          currentMorningName: "Mac Studio",
          incomingMorningID: "mo_mac2",
          incomingMorningName: "Mac Studio 2",
          incomingPeerDeviceID: "mo_mac2",
        }],
      });
    }
    if (path === "/api/v1/apikeys") {
      return ok({
        items: [{ id: "k_1", name: "Hub", status: 1, readOnly: false, morningAccess: true, linkedDevices: [] }],
        pagination: {},
      });
    }
    return ok({ items: [], pagination: {} });
  }) as never);

  const { container } = mount();
  expect(await screen.findByText("Team Hub")).toBeTruthy();
  expect(container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");
  expect(screen.getByText("1 台设备的通道归属待确认")).toBeTruthy();
  expect(screen.getByText("上次移除 Old Hub 时保留了 24 个归档的人与群")).toBeTruthy();
  expect(screen.getByRole("link", { name: copy.viewArchived }).getAttribute("href")).toBe(
    "/entities?view=archived&archiveReason=channel_removed",
  );
  expect(screen.getByText("http://192.168.1.36:5031")).toBeTruthy();
  expect(screen.getByText("1 个，其中 1 个还没有设备使用")).toBeTruthy();
  expect(screen.getByText(/已启用 2 \/ 30 个通道/)).toBeTruthy();
  expect(screen.getByText("3 个新通道待选择")).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: copy.impactGuide }));
  const matrixDialog = within(await screen.findByRole("dialog"));
  expect(matrixDialog.getByRole("heading", { name: copy.impactMatrixTitle })).toBeTruthy();
  expect(matrixDialog.getByText(copy.impactColRemoveDeep)).toBeTruthy();
});

it("handles full-page /admin/remotes/new auto-enable policy, ConnectErrors (503/502/423/409), and ClaimIdentity replacement flow with zero form modals", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/morning") return ok({ id: "mo_local", name: "Windows-PC", alias: "" });
    if (path === "/api/v1/system-settings") return ok({ version: "1.0.0", jwtConfigured: true, restartRequired: false, lanSharing: sampleSharing });
    if (path === "/api/v1/remotes") return ok({ items: [hubDevice] });
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    if (path === "/api/v1/apikeys") return ok({ items: [], pagination: {} });
    return ok({ items: [], pagination: {} });
  }) as never);

  let mode: "503" | "502" | "423" | "409_conflict" | "409_identity" | "ok" = "503";
  const post = vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: unknown) => {
    if (path === "/api/v1/remotes/{ref}/replace") {
      return ok({ ...hubDevice, id: "mo_new_id", name: "Backup-New", url: (opts as { body: { url: string } }).body.url });
    }
    if (mode === "503") throw new ApiError(503, "Cannot connect to the remote instance.");
    if (mode === "502") throw new ApiError(502, "Remote refused the link (HTTP 401); update its key.");
    if (mode === "423") throw new ApiError(423, "The remote device has paused this connection.", "", undefined, "link.paused");
    if (mode === "409_conflict") throw new ApiError(409, "Link protocol mismatch: local morning-link/1, remote morning-link/2.");
    if (mode === "409_identity") {
      throw new ApiError(409, "The URL now identifies a different instance.", "", {
        candidate: {
          previousMorningID: "mo_backup_old",
          previousMorningName: "备用服务器",
          newMorningID: "mo_backup_new",
          newMorningName: "备用服务器 2",
          url: "http://10.0.8.12:5031",
          matchedChannels: [
            { channelID: "ch_k8wz", name: "门店Discord", type: "discord", online: true, accountMatch: "matched" },
          ],
        },
      });
    }
    return ok({ ...hubDevice, id: "mo_added" });
  }) as never);
  const patch = vi.spyOn(client, "PATCH").mockResolvedValue(ok({ items: [] }) as never);

  const { router } = mount();
  fireEvent.click(await screen.findByRole("link", { name: copy.connectDevice }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/remotes/new"));
  expect(screen.queryByRole("dialog")).toBeNull();

  fireEvent.change(await screen.findByLabelText(new RegExp(copy.addressLabel)), { target: { value: "http://10.0.8.12:5031" } });
  fireEvent.change(screen.getByLabelText(new RegExp(copy.keyLabel)), { target: { value: "sk-test-123" } });

  fireEvent.click(screen.getByRole("button", { name: copy.connectAction }));
  expect(await screen.findByText(copy.errorUnreachable)).toBeTruthy();

  mode = "502";
  fireEvent.click(screen.getByRole("button", { name: copy.connectAction }));
  expect(await screen.findByText(copy.errorAuthRefused)).toBeTruthy();

  mode = "423";
  fireEvent.click(screen.getByRole("button", { name: copy.connectAction }));
  expect(await screen.findByText(copy.errorPeerPausedTitle)).toBeTruthy();

  mode = "409_conflict";
  fireEvent.click(screen.getByRole("button", { name: copy.connectAction }));
  expect(await screen.findByText(/Link protocol mismatch/)).toBeTruthy();

  mode = "409_identity";
  fireEvent.click(screen.getByRole("button", { name: copy.connectAction }));
  expect(await screen.findByText(copy.identityChangedTitle)).toBeTruthy();
  expect(screen.getByText("门店Discord")).toBeTruthy();
  expect(screen.getByText(copy.identityMatchMatched)).toBeTruthy();

  fireEvent.click(screen.getByRole("radio", { name: new RegExp(copy.identitySeparateTitle) }));
  fireEvent.click(screen.getByRole("button", { name: copy.identitySeparateAction }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/remotes/{ref}/replace", {
    params: { path: { ref: "mo_backup_old" } },
    body: { url: "http://10.0.8.12:5031", key: "sk-test-123", mode: "keep_separate", expectedMorningID: "mo_backup_new" },
  }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/remotes/mo_new_id"));

  mode = "ok";
  await router.navigate({ to: "/admin/remotes/new", search: {} });
  fireEvent.change(await screen.findByLabelText(new RegExp(copy.addressLabel)), { target: { value: "https://peer2.example.com" } });
  fireEvent.change(screen.getByLabelText(new RegExp(copy.keyLabel)), { target: { value: "sk-peer2" } });
  fireEvent.click(screen.getByRole("radio", { name: new RegExp(copy.policyEnableTitle) }));
  fireEvent.click(screen.getByRole("button", { name: copy.connectAction }));
  await waitFor(() => expect(patch).toHaveBeenCalledWith("/api/v1/remotes/{ref}/channels", {
    params: { path: { ref: "mo_added" } },
    body: { newChannelPolicy: "enable" },
  }));
});

it("M1: shares one QueryClient between Remotes and API Keys without crashing and counts 101 paginated keys", async () => {
  const page1Items = Array.from({ length: 100 }, (_, i) => ({
    id: `key_${i + 1}`,
    name: `Device Key ${i + 1}`,
    key: `sk-key-${i + 1}-secret`,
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
  }));
  const page2Items = [
    {
      id: "key_101",
      name: "Device Key 101",
      key: "sk-key-101-secret",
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
  ];
  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { query?: { after?: string } } }) => {
    if (path === "/api/v1/morning") return ok({ id: "mo_local", name: "Windows-PC", alias: "" });
    if (path === "/api/v1/system-settings") return ok({ version: "1.0.0", jwtConfigured: true, restartRequired: false, lanSharing: sampleSharing });
    if (path === "/api/v1/remotes") return ok({ items: [hubDevice] });
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    if (path === "/api/v1/apikeys") {
      if (opts?.params?.query?.after === "cursor_100") {
        return ok({ items: page2Items, pagination: { has_more_after: false } });
      }
      return ok({ items: page1Items, pagination: { has_more_after: true, after_cursor: "cursor_100" } });
    }
    return ok({ items: [], pagination: {} });
  }) as never);

  const sharedClient = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 15_000 } } });
  query = sharedClient;

  const r1 = createRouter({
    routeTree: createRootRoute({ component: RemotesPage }),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });
  const view1 = render(
    <QueryClientProvider client={sharedClient}>
      <RouterProvider router={r1} />
    </QueryClientProvider>,
  );
  expect(await screen.findByText("101 个，其中 101 个还没有设备使用")).toBeTruthy();
  view1.unmount();

  const r2 = createRouter({
    routeTree: createRootRoute({ component: APIKeysPanel }),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });
  const view2 = render(
    <QueryClientProvider client={sharedClient}>
      <RouterProvider router={r2} />
    </QueryClientProvider>,
  );
  expect(await screen.findByText("Device Key 1")).toBeTruthy();
  expect(screen.getByText("101 个，其中 101 个还没有设备使用")).toBeTruthy();
  view2.unmount();

  const r3 = createRouter({
    routeTree: createRootRoute({ component: RemotesPage }),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });
  render(
    <QueryClientProvider client={sharedClient}>
      <RouterProvider router={r3} />
    </QueryClientProvider>,
  );
  expect(await screen.findByText("101 个，其中 101 个还没有设备使用")).toBeTruthy();
});

it("M8/M9: distinguishes duplicate/protocol/self-link 409s, unverifiable match count, and retries failed policy without re-POSTing", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/morning") return ok({ id: "mo_local", name: "Windows-PC", alias: "" });
    if (path === "/api/v1/system-settings") return ok({ version: "1.0.0", jwtConfigured: true, restartRequired: false, lanSharing: sampleSharing });
    if (path === "/api/v1/remotes") return ok({ items: [hubDevice] });
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    if (path === "/api/v1/apikeys") return ok({ items: [], pagination: {} });
    return ok({ items: [], pagination: {} });
  }) as never);

  let mode: "duplicate" | "protocol" | "self" | "identity_mixed" | "partial_policy" = "duplicate";
  const post = vi.spyOn(client, "POST").mockImplementation((async () => {
    if (mode === "duplicate") {
      throw new ApiError(409, "Already connected", "", { remoteID: "mo_hub", remoteName: "Team Hub" }, "link.duplicate");
    }
    if (mode === "protocol") {
      throw new ApiError(409, "Mismatch", "", { localVersion: "morning-link/1", remoteVersion: "morning-link/2" }, "link.protocol_mismatch");
    }
    if (mode === "self") {
      throw new ApiError(409, "Cannot link to itself", "", undefined, "link.self");
    }
    if (mode === "identity_mixed") {
      throw new ApiError(409, "Identity changed", "", {
        candidate: {
          previousMorningID: "mo_hub",
          previousMorningName: "Team Hub",
          newMorningID: "mo_hub_v2",
          newMorningName: "Team Hub V2",
          url: "https://hub.example.com",
          matchedChannels: [
            { channelID: "ch_m1", name: "通道1", type: "discord", online: true, accountMatch: "matched" },
            { channelID: "ch_u1", name: "通道2", type: "discord", online: true, accountMatch: "unverifiable" },
            { channelID: "ch_x1", name: "通道3", type: "discord", online: true, accountMatch: "account_mismatch" },
          ],
        },
      });
    }
    return ok({ ...hubDevice, id: "mo_partial" });
  }) as never);

  let patchAttempts = 0;
  const patch = vi.spyOn(client, "PATCH").mockImplementation((async () => {
    patchAttempts += 1;
    if (patchAttempts === 1) throw new ApiError(503, "Temporary error");
    return ok({ items: [] });
  }) as never);

  const { router } = mount("/admin/remotes/new");
  fireEvent.change(await screen.findByLabelText(new RegExp(copy.addressLabel)), { target: { value: "https://hub.example.com" } });
  fireEvent.change(screen.getByLabelText(new RegExp(copy.keyLabel)), { target: { value: "sk-key-1" } });

  fireEvent.click(screen.getByRole("button", { name: copy.connectAction }));
  expect(await screen.findByText(copy.errorDuplicateTitle)).toBeTruthy();
  expect(screen.getByRole("link", { name: copy.errorDuplicateOpen }).getAttribute("href")).toBe("/admin/remotes/mo_hub");

  mode = "protocol";
  fireEvent.click(screen.getByRole("button", { name: copy.connectAction }));
  expect(await screen.findByText(copy.errorProtocolTitle)).toBeTruthy();
  expect(screen.getByText(/morning-link\/1.*morning-link\/2/)).toBeTruthy();

  mode = "self";
  fireEvent.click(screen.getByRole("button", { name: copy.connectAction }));
  expect(await screen.findByText(copy.errorSelfLinkTitle)).toBeTruthy();

  mode = "partial_policy";
  fireEvent.click(screen.getByRole("radio", { name: new RegExp(copy.policyEnableTitle) }));
  const postCountBefore = post.mock.calls.length;
  fireEvent.click(screen.getByRole("button", { name: copy.connectAction }));
  expect(await screen.findByText(copy.partialPolicyFailedTitle)).toBeTruthy();
  expect(post.mock.calls.length).toBe(postCountBefore + 1);
  fireEvent.click(screen.getByRole("button", { name: copy.partialPolicyRetry }));
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(2));
  expect(post.mock.calls.length).toBe(postCountBefore + 1);

  mode = "identity_mixed";
  await router.navigate({ to: "/admin/remotes/new", search: {} });
  fireEvent.change(await screen.findByLabelText(new RegExp(copy.addressLabel)), { target: { value: "https://hub.example.com" } });
  fireEvent.change(screen.getByLabelText(new RegExp(copy.keyLabel)), { target: { value: "sk-key-2" } });
  fireEvent.click(screen.getByRole("button", { name: copy.connectAction }));
  expect(await screen.findByText(/1 个通道类型、账号一致；另有 1 个无法核对/)).toBeTruthy();
});

it("M6/M7/M10: hides container bridge IP in summary, decouples bidirectional waiting share counts, and invalidates entity-detail/channel-directory/apikeys-summary", async () => {
  const probeClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  probeClient.setQueryData(["identity-detail", "morning://channels/ch_1/contacts/u1", "default"], { uri: "u1" });
  probeClient.setQueryData(["channel-directory", "ch_1"], { state: { status: "synced" } });
  invalidateDirectoryAndEntityCaches(probeClient);
  expect(probeClient.getQueryState(["identity-detail", "morning://channels/ch_1/contacts/u1", "default"])?.isInvalidated).toBe(true);
  expect(probeClient.getQueryState(["channel-directory", "ch_1"])?.isInvalidated).toBe(true);
  probeClient.clear();

  const bidirRemote: Schemas["http.RemoteResp"] = {
    ...hubDevice,
    peerAcceptsShares: false,
    sharedChannelPermissions: [{ channelID: "ch_out_a", readOnly: true }],
  };
  const activeInboundKey: APIKey = {
    id: "key_in",
    name: "Inbound",
    status: 1,
    admin: false,
    allChannels: false,
    allChannelsReadOnly: false,
    channelAccess: false,
    morningAccess: false,
    readOnly: false,
    workspaceRead: false,
    channelPermissions: [{ channelID: "ch_in_b", readOnly: true }],
  };
  expect(sharedToPeerSummary(bidirRemote, activeInboundKey)).toEqual({
    count: 1,
    waitingCount: 1,
    allChannels: false,
    waitingPeerAllow: true,
  });
  expect(sharedToPeerSummary(bidirRemote, { ...activeInboundKey, channelPermissions: [{ channelID: "ch_out_a", readOnly: true }] })).toEqual({
    count: 1,
    waitingCount: 0,
    allChannels: false,
    waitingPeerAllow: false,
  });
  expect(sharedToPeerSummary(bidirRemote, { ...activeInboundKey, status: 2 })).toEqual({
    count: 0,
    waitingCount: 1,
    allChannels: false,
    waitingPeerAllow: true,
  });

  const eventHandlers: ((ev: { type: string; data?: unknown }) => void)[] = [];
  vi.spyOn(events, "subscribe").mockImplementation(((cb: (ev: { type: string; data?: unknown }) => void) => {
    eventHandlers.push(cb);
    return () => {};
  }) as never);

  const dockerSharing: Schemas["http.LANSharingResp"] = {
    enabled: true,
    httpEnabled: true,
    canToggleHTTP: false,
    port: 5031,
    readOnly: false,
    publicURL: "http://172.17.0.2:5031",
    publicURLExplicit: false,
    lanURLs: ["http://172.17.0.2:5031"],
  };
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/me") return ok({ admin: true, subject: "admin" });
    if (path === "/api/v1/morning") return ok({ id: "mo_local", name: "Docker-Node", alias: "" });
    if (path === "/api/v1/system-settings") return ok({ version: "1.0.0", jwtConfigured: true, restartRequired: false, lanSharing: dockerSharing });
    if (path === "/api/v1/remotes") return ok({ items: [{ ...bidirRemote, accessor: "key_in" }] });
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    if (path === "/api/v1/apikeys") return ok({ items: [activeInboundKey], pagination: {} });
    return ok({ items: [], pagination: {} });
  }) as never);

  mount();
  expect(await screen.findByText(copy.addressMissingBadge)).toBeTruthy();
  expect(screen.getByText(copy.addressMissingHint)).toBeTruthy();
  expect(screen.queryByText("http://172.17.0.2:5031")).toBeNull();
  expect(screen.getByText(/共享给对方 1 个.*1 个共享等待对方允许/)).toBeTruthy();

  await waitFor(() => expect(eventHandlers.length).toBeGreaterThan(0));
  const invalidateSpy = vi.spyOn(query, "invalidateQueries");
  for (const handler of eventHandlers) {
    handler({ type: "remote.updated", data: { reason: "inbound_connected" } });
  }
  expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: adminKeys.apiKeysSummary() });
  expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: adminKeys.apiKeys() });
});

it("prioritizes link.identity_changed over pending_claims even while inbound is connected, localizes error, and opens full-page replace-preview in one click", async () => {
  const identityChangedPeer: Schemas["http.RemoteResp"] = {
    ...hubDevice,
    id: "mo_mac_old",
    name: "WorkstationA",
    enabled: false,
    outboundConnected: false,
    inboundConnected: true,
    pendingClaimsCount: 2,
    lastErrorCode: "link.identity_changed",
    lastError: "error [link.identity_changed]: peer identity changed",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/morning") return ok({ id: "mo_local", name: "Windows-PC", alias: "" });
    if (path === "/api/v1/system-settings") return ok({ version: "1.0.0", jwtConfigured: true, restartRequired: false, lanSharing: sampleSharing });
    if (path === "/api/v1/remotes") return ok({ items: [identityChangedPeer] });
    if (path === "/api/v1/remotes/{ref}") return ok(identityChangedPeer);
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    if (path === "/api/v1/apikeys") return ok({ items: [], pagination: {} });
    return ok({ items: [], pagination: {} });
  }) as never);

  const post = vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}/replace-preview") {
      return ok({
        previousMorningID: "mo_mac_old",
        previousMorningName: "WorkstationA",
        newMorningID: "mo_mac_new",
        newMorningName: "WorkstationA",
        url: "https://hub.example.com",
        keyValid: true,
        probeStatus: "ok",
        matchedChannels: [],
        cleanableChannels: [],
      });
    }
    return ok({});
  }) as never);

  const { router } = mount();
  expect(await screen.findByText(copy.identityChangedErrorSummary)).toBeTruthy();
  expect(document.body.textContent).not.toContain("error [link.identity_changed]");
  expect(screen.getByText(copy.statusAttention)).toBeTruthy();
  expect(screen.queryByText(copy.statusPending)).toBeNull();

  fireEvent.click(screen.getByRole("link", { name: copy.confirmAndReplaceDevice }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/remotes/mo_mac_old/connect"));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/remotes/{ref}/replace-preview", {
    params: { path: { ref: "mo_mac_old" } },
    body: {},
  }));
  expect(await screen.findByText(copy.identityChangedTitle)).toBeTruthy();
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(screen.queryByText(/新的 Key 可以使用/)).toBeNull();
});
