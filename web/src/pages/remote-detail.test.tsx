// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ApiError, client, type Schemas } from "@/lib/api";
import { events } from "@/lib/events";
import { readLastRemovedReceipt, writeLastRemovedReceipt } from "@/lib/remotes";
import { chooseLocale } from "@/locales/locale-state";
import { formatMessage } from "@/locales/format-message";
import { remotesChinese as copy } from "@/locales/remotes";
import { RemoteConnectPage } from "./remote-connect";
import RemoteDetailPage from "./remote-detail";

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
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
});

afterEach(() => {
  cleanup();
  query?.clear();
  writeLastRemovedReceipt(undefined);
  vi.restoreAllMocks();
});

function mountDetail(remoteID = "mo_hub", initialPath = `/admin/remotes/${remoteID}`) {
  query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const listRoute = createRoute({ getParentRoute: () => root, path: "/admin/remotes", component: () => <div>LIST_PAGE</div> });
  const detailRoute = createRoute({ getParentRoute: () => root, path: "/admin/remotes/$remoteID", component: RemoteDetailPage });
  const connectRoute = createRoute({
    getParentRoute: () => root,
    path: "/admin/remotes/$remoteID/connect",
    validateSearch: (s: Record<string, unknown>) => ({ mode: typeof s.mode === "string" ? s.mode : undefined }),
    component: RemoteConnectPage,
  });
  const router = createRouter({
    routeTree: root.addChildren([listRoute, detailRoute, connectRoute]),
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

const baseRemote: Schemas["http.RemoteResp"] = {
  id: "mo_hub",
  name: "team-hub-prod",
  alias: "Team Hub",
  local: false,
  url: "https://hub.example.com",
  enabled: true,
  outboundConnected: true,
  inboundConnected: false,
  outboundPaused: false,
  inboundPaused: false,
  newChannelPolicy: "ask",
  peerAcceptsShares: false,
  offeredCount: 6,
  enabledCount: 4,
  unseenCount: 1,
  pendingClaimsCount: 0,
  sharedChannelPermissions: [{ channelID: "ch_local1", readOnly: true }],
  sharedChannelStatuses: { ch_local1: "refused" },
  receivedChannelIDs: [],
};

const syncOffers: Schemas["http.RemoteChannelOfferResp"][] = [
  {
    channelID: "ch_a7rk",
    originMorningID: "mo_cs01",
    originMorningName: "客服-01",
    type: "discord",
    name: "客服一号",
    permission: "read_only",
    online: true,
    ownerOffline: false,
    seen: true,
    enablementState: "enabled",
    directoryState: { status: "synced", contactsCount: 1204, groupsCount: 86, membersCount: 23110, lastSyncedAt: "2026-12-24T10:00:00Z" },
  },
  {
    channelID: "ch_p7wd",
    originMorningID: "mo_sales",
    originMorningName: "销售-PC",
    type: "mattermost",
    name: "华东销售",
    permission: "read_write",
    online: true,
    ownerOffline: false,
    seen: true,
    enablementState: "enabled",
    directoryState: { status: "syncing", receivedCount: 3100 },
  },
  {
    channelID: "ch_q1",
    originMorningID: "mo_rd",
    originMorningName: "研发-PC",
    type: "feishu",
    name: "研发协作",
    permission: "read_only",
    online: true,
    ownerOffline: false,
    seen: true,
    enablementState: "enabled",
    directoryState: { status: "queued" },
  },
  {
    channelID: "ch_backup",
    originMorningID: "mo_cs02",
    originMorningName: "客服-02",
    type: "discord",
    name: "客服二号",
    permission: "read_only",
    online: false,
    ownerOffline: false,
    hasOwnerBackup: true,
    seen: true,
    enablementState: "enabled",
    directoryState: { status: "idle" },
  },
  {
    channelID: "ch_err",
    originMorningID: "mo_sc",
    originMorningName: "供应链-PC",
    type: "discord",
    name: "供应链",
    permission: "read_only",
    online: true,
    ownerOffline: false,
    seen: true,
    enablementState: "enabled",
    directoryState: { status: "error", error: "Upstream timeout", lastSyncedAt: "2026-12-24T09:00:00Z" },
  },
  {
    channelID: "ch_new",
    originMorningID: "mo_new",
    originMorningName: "产品-PC",
    type: "feishu",
    name: "产品反馈群助手",
    permission: "read_only",
    online: true,
    ownerOffline: false,
    seen: false,
    enablementState: "undecided",
  },
];

it("renders 30-pick-2 offered channels, all SyncStates (zero fake %), search/filter, undo bar, and policy switch", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}") return ok(baseRemote);
    if (path === "/api/v1/remotes/{ref}/channels") return ok({ items: syncOffers });
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    return ok({ items: [] });
  }) as never);
  const patch = vi.spyOn(client, "PATCH").mockResolvedValue(ok({ items: syncOffers }) as never);
  const post = vi.spyOn(client, "POST").mockResolvedValue(ok({ status: "queued" }) as never);

  mountDetail();
  expect(await screen.findByText("客服一号")).toBeTruthy();
  expect(screen.getByText("联系人 1,204 · 群 86 · 群成员 23,110")).toBeTruthy();
  expect(screen.getByText("首次同步 · 已收到 3,100 条")).toBeTruthy();
  expect(screen.queryByText(/%/)).toBeNull();
  expect(screen.getByText(copy.syncQueued)).toBeTruthy();
  expect(screen.getByText(copy.syncChannelOfflineBackup)).toBeTruthy();
  expect(screen.getByText(copy.syncError)).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: copy.retrySyncAction }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/channels/{channelID}/directory/sync", { params: { path: { channelID: "ch_err" } } }));

  const policyGroup = screen.getByRole("radiogroup", { name: copy.newChannelPolicyLabel });
  fireEvent.click(within(policyGroup).getByRole("radio", { name: copy.policyEnableShort }));
  await waitFor(() => expect(patch).toHaveBeenCalledWith("/api/v1/remotes/{ref}/channels", {
    params: { path: { ref: "mo_hub" } },
    body: { newChannelPolicy: "enable" },
  }));

  const sw = screen.getByRole("switch", { name: "在本机启用 客服一号" });
  fireEvent.click(sw);
  expect(await screen.findByText("已停用「客服一号」，目录缓存仍保留")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: copy.undoAction }));
  await waitFor(() => expect(patch).toHaveBeenLastCalledWith("/api/v1/remotes/{ref}/channels", {
    params: { path: { ref: "mo_hub" } },
    body: { updates: [{ channelID: "ch_a7rk", state: "enabled" }] },
  }));

  fireEvent.change(screen.getByPlaceholderText(copy.searchChannelsPlaceholder), { target: { value: "产品反馈" } });
  expect(screen.getByText("产品反馈群助手")).toBeTruthy();
  expect(screen.queryByText("客服一号")).toBeNull();
});

it("handles ShareRequest one-click allow and Outbound HubShare with peerAcceptsShares=false and refused ACK reassign-id", async () => {
  let remoteState: Schemas["http.RemoteResp"] = {
    ...baseRemote,
    accessor: "key_ded_1",
    keyMode: "dedicated",
    peerAcceptsShares: false,
    pendingShareRequest: {
      count: 1,
      requestedAt: "2026-12-24T12:00:00Z",
      channels: [{ channelID: "ch_t6pn4", name: "家庭Discord", type: "discord", permission: "read_only" }],
    },
  };
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}") return ok(remoteState);
    if (path === "/api/v1/remotes/{ref}/channels") return ok({ items: [] });
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    if (path === "/api/v1/apikeys/{apiKeyID}") {
      return ok({ id: "key_ded_1", name: "Hub Dedicated", admin: false, readOnly: false, allChannels: false, allChannelsReadOnly: false, channelPermissions: [], morningAccess: false, status: 1 });
    }
    if (path === "/api/v1/channels") {
      return ok({
        items: [
          { id: "ch_local1", name: "本机Discord", type: "discord", remote: false },
          { id: "ch_remote1", name: "他人通道", type: "discord", remote: true },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/morning") return ok({ id: "mo_local", name: "Windows-PC", alias: "" });
    return ok({ items: [] });
  }) as never);
  const post = vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}/allow-shares") {
      remoteState = { ...remoteState, pendingShareRequest: undefined, peerAcceptsShares: true };
      return ok(remoteState);
    }
    if (path === "/api/v1/channels/{channelID}/reassign-id") {
      return ok({ id: "ch_local1_new", name: "本机Discord", type: "discord" });
    }
    return ok({});
  }) as never);

  mountDetail();
  expect(await screen.findByText("Team Hub 想把 1 个通道共享给本机")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: copy.shareRequestAllow }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/remotes/{ref}/allow-shares", {
    params: { path: { ref: "mo_hub" } },
    body: { allow: true },
  }));
  expect(await screen.findByText("已允许 Team Hub 共享通道")).toBeTruthy();

  fireEvent.click(screen.getByRole("tab", { name: new RegExp(copy.tabShared) }));
  expect(await screen.findByText("本机Discord")).toBeTruthy();
  expect(screen.queryByText("他人通道")).toBeNull();
  expect(screen.getByText(copy.ackRefusedHint)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: copy.reassignIDAction }));
  const confirmDialog = within(await screen.findByRole("alertdialog"));
  fireEvent.click(confirmDialog.getByRole("button", { name: copy.reassignIDConfirm }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/channels/{channelID}/reassign-id", {
    params: { path: { channelID: "ch_local1" } },
  }));
});

it.each(["dedicated", "shared", "admin", "readonly"] as const)(
  "renders KeyShare & KeyStates accurately for keyMode=%s",
  async (keyMode) => {
    const inboundRemote: Schemas["http.RemoteResp"] = {
      id: "mo_in",
      name: "AlexMBP",
      alias: "",
      local: false,
      enabled: false,
      outboundConnected: false,
      inboundConnected: true,
      accessor: "key_in_1",
      keyMode,
      keySharedDevices: keyMode === "shared" ? [{ id: "mo_living", name: "客厅电脑" }] : [],
      sharedChannelPermissions: [],
      sharedChannelStatuses: { ch_1: "pending" },
      receivedChannelIDs: [],
    };
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/remotes/{ref}") return ok(inboundRemote);
      if (path === "/api/v1/remotes/{ref}/channels") return ok({ items: [] });
      if (path === "/api/v1/channel-claims") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [{ id: "ch_1", name: "家庭Discord", type: "discord", remote: false }], pagination: {} });
      if (path === "/api/v1/morning") return ok({ id: "mo_local", name: "Windows-PC", alias: "" });
      if (path === "/api/v1/apikeys/{apiKeyID}") {
        return ok({
          id: "key_in_1",
          name: keyMode === "shared" ? "家用设备" : "AlexMBP",
          admin: keyMode === "admin",
          readOnly: keyMode === "readonly",
          allChannels: false,
          allChannelsReadOnly: false,
          channelPermissions: [],
          channelAccess: false,
          morningAccess: true,
          workspaceRead: false,
          status: 1,
        });
      }
      return ok({ items: [] });
    }) as never);
    const put = vi.spyOn(client, "PUT").mockResolvedValue(ok(inboundRemote) as never);

    mountDetail("mo_in", "/admin/remotes/mo_in");
    fireEvent.click(await screen.findByRole("tab", { name: new RegExp(copy.tabShared) }));

    if (keyMode === "dedicated") {
      expect(await screen.findByText("访问凭据：API Key「AlexMBP」")).toBeTruthy();
      const sw = screen.getByRole("switch", { name: copy.inboundAllowShareTitle });
      fireEvent.click(sw);
      await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/remotes/{ref}/shares", {
        params: { path: { ref: "mo_in" } },
        body: { direction: "inbound", morningAccess: false },
      }));
    } else if (keyMode === "shared") {
      expect(await screen.findByText(/与其他设备共用/)).toBeTruthy();
      expect(screen.getByText(/客厅电脑/)).toBeTruthy();
      expect(screen.getByRole("link", { name: copy.inboundKeyEditAnyway }).getAttribute("href")).toBe(
        "/admin/apikeys/key_in_1?from=remote-detail&remoteID=mo_in",
      );
      expect(screen.getByRole("link", { name: copy.inboundKeySwitchDedicated }).getAttribute("href")).toBe(
        "/admin/apikeys/new?preset=device_link&from=remote-detail&remoteID=mo_in",
      );
    } else if (keyMode === "admin") {
      expect(await screen.findByText(/管理员 API Key/)).toBeTruthy();
      expect(screen.getByRole("link", { name: copy.inboundKeySwitchDedicated }).getAttribute("href")).toBe(
        "/admin/apikeys/new?preset=device_link&from=remote-detail&remoteID=mo_in",
      );
    } else {
      expect(await screen.findByText(copy.inboundKeyReadOnlyTitle)).toBeTruthy();
      expect(screen.getByRole("link", { name: copy.inboundKeySwitchDedicated }).getAttribute("href")).toBe(
        "/admin/apikeys/new?preset=device_link&from=remote-detail&remoteID=mo_in",
      );
    }
    expect(screen.getByText(copy.inboundAckStatusTitle)).toBeTruthy();
    expect(screen.getByText(/等待 AlexMBP 确认/)).toBeTruthy();
  },
);

it("renders ClaimReplace (with unverifiable gate), ClaimOnline (defaults to keep), and ClaimType (no take_over button)", async () => {
  const claims: Schemas["http.ChannelOwnershipClaimResp"][] = [
    {
      id: "cl_replace",
      channelID: "ch_a3k9",
      kind: "replacement",
      status: "pending",
      currentMorningID: "mo_mac1",
      currentMorningName: "Mac Studio",
      currentType: "discord",
      currentOnline: false,
      incomingMorningID: "mo_hub",
      incomingMorningName: "Mac Studio 2",
      incomingPeerDeviceID: "mo_hub",
      incomingType: "discord",
      incomingName: "工作Discord",
      incomingOnline: true,
      selfIDUnverifiable: true,
      revision: 3,
      impact: { automations: 2, webhooks: 1, pendingOutbox: 0 },
    },
    {
      id: "cl_online",
      channelID: "ch_both",
      kind: "both_online",
      status: "pending",
      currentMorningID: "mo_mac1",
      currentMorningName: "Mac Studio",
      currentType: "discord",
      currentSelfID: "uid_1",
      currentOnline: true,
      incomingMorningID: "mo_hub",
      incomingMorningName: "Team Hub",
      incomingPeerDeviceID: "mo_hub",
      incomingType: "discord",
      incomingName: "客服群",
      incomingSelfID: "uid_1",
      incomingOnline: true,
      revision: 5,
      impact: { automations: 1, webhooks: 0, pendingOutbox: 1 },
    },
    {
      id: "cl_type",
      channelID: "ch_clash",
      kind: "type_mismatch",
      status: "pending",
      currentMorningID: "mo_mac1",
      currentMorningName: "Mac Studio",
      currentType: "discord",
      currentOnline: true,
      incomingMorningID: "mo_hub",
      incomingMorningName: "Team Hub",
      incomingPeerDeviceID: "mo_hub",
      incomingType: "mattermost",
      incomingName: "华东渠道",
      incomingOnline: true,
      revision: 2,
    },
  ];
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}") return ok(baseRemote);
    if (path === "/api/v1/remotes/{ref}/channels") return ok({ items: [] });
    if (path === "/api/v1/channel-claims") return ok({ items: claims });
    return ok({ items: [] });
  }) as never);
  const post = vi.spyOn(client, "POST").mockResolvedValue(ok({ ...claims[0], status: "resolved" }) as never);

  mountDetail();
  expect(await screen.findByText("Mac Studio 可能重装过")).toBeTruthy();

  const takeOverBtn = screen.getByRole("button", { name: "仍要接管 (1)" }) as HTMLButtonElement;
  expect(takeOverBtn.disabled).toBe(true);
  fireEvent.click(screen.getByRole("checkbox", { name: copy.claimUnverifiableAck }));
  expect(takeOverBtn.disabled).toBe(false);
  fireEvent.click(takeOverBtn);
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/channel-claims/{id}/resolve", {
    params: { path: { id: "cl_replace" } },
    body: { action: "take_over", revision: 3 },
  }));

  expect(screen.getByText("两台设备都在提供 ch_both")).toBeTruthy();
  const keepBtn = screen.getByRole("button", { name: copy.claimOnlineKeepAction });
  fireEvent.click(keepBtn);
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/channel-claims/{id}/resolve", {
    params: { path: { id: "cl_online" } },
    body: { action: "keep", revision: 5 },
  }));

  const typeSection = screen.getByText(copy.claimIncompatibleTitle).closest("section")!;
  expect(within(typeSection).queryByRole("button", { name: /接管/ })).toBeNull();
  fireEvent.click(within(typeSection).getByRole("button", { name: copy.claimIgnoreChannel }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/channel-claims/{id}/resolve", {
    params: { path: { id: "cl_type" } },
    body: { action: "ignore", revision: 2 },
  }));
});

it("handles Disconnect and one-step RemoveDevice with multi-path offline notice, deep confirmation, dedicated key toggle, and 409 refresh", async () => {
  let previewRev = "rev_1";
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}") return ok(baseRemote);
    if (path === "/api/v1/remotes/{ref}/channels") return ok({ items: syncOffers });
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    if (path === "/api/v1/remotes/{ref}/removal-preview") {
      return ok({
        deviceID: "mo_hub",
        deviceName: "Team Hub",
        revision: previewRev,
        exclusiveChannels: [{ channelID: "ch_a7rk", name: "客服一号", type: "discord", originMorningID: "mo_cs01", originMorningName: "客服-01" }],
        multiPathChannels: [{
          channelID: "ch_multi",
          name: "项目飞书",
          type: "feishu",
          originMorningID: "mo_mac",
          originMorningName: "Mac Studio",
          otherPeers: [{ id: "mo_mac", name: "Mac Studio" }],
          otherPathsOffline: true,
        }],
        directoryCacheCount: 18940,
        archivedEntitiesCount: 126,
        impact: { automations: 1, webhooks: 0, pendingOutbox: 1 },
        apiKey: { id: "key_ded", name: "Team Hub Key", admin: false, readOnly: false, dedicated: true, otherDevices: [] },
      });
    }
    return ok({ items: [] });
  }) as never);

  const post = vi.spyOn(client, "POST").mockResolvedValue(ok({ ...baseRemote, outboundPaused: true, outboundConnected: false }) as never);
  let deleteAttempt = 0;
  const del = vi.spyOn(client, "DELETE").mockImplementation((async () => {
    deleteAttempt += 1;
    if (deleteAttempt === 1) {
      previewRev = "rev_2";
      throw new ApiError(409, "Removal preview is stale.");
    }
    return ok(undefined);
  }) as never);

  const { router } = mountDetail();
  fireEvent.click(await screen.findByRole("button", { name: copy.disconnect }));
  const discDialog = within(await screen.findByRole("dialog"));
  fireEvent.click(discDialog.getByRole("button", { name: copy.disconnectConfirm }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/remotes/{ref}/disconnect", {
    params: { path: { ref: "mo_hub" } },
    body: { direction: "both" },
  }));

  fireEvent.click(screen.getByRole("button", { name: copy.removeDevice }));
  const rmDialog = within(await screen.findByRole("dialog"));
  expect(await rmDialog.findByText(/项目飞书/)).toBeTruthy();
  expect(rmDialog.getByText(/另一条路径当前离线/)).toBeTruthy();
  expect(rmDialog.getByText(copy.removeKeepL3Notice)).toBeTruthy();

  const keyCheckbox = rmDialog.getByRole("checkbox", { name: /Team Hub Key/ });
  expect(keyCheckbox.getAttribute("aria-checked")).toBe("true");

  fireEvent.click(rmDialog.getByRole("radio", { name: new RegExp(copy.removeDeepTitle) }));
  const deepBtn = rmDialog.getByRole("button", { name: copy.removeConfirmDeep }) as HTMLButtonElement;
  expect(deepBtn.disabled).toBe(true);
  fireEvent.click(rmDialog.getByRole("checkbox", { name: copy.removeDeepAck }));
  expect(deepBtn.disabled).toBe(false);

  fireEvent.click(deepBtn);
  expect(await rmDialog.findByText(copy.removeStaleError)).toBeTruthy();
  expect(deepBtn.disabled).toBe(true);

  fireEvent.click(rmDialog.getByRole("checkbox", { name: copy.removeDeepAck }));
  fireEvent.click(deepBtn);
  await waitFor(() => expect(del).toHaveBeenLastCalledWith("/api/v1/remotes/{ref}", {
    params: {
      path: { ref: "mo_hub" },
      query: { mode: "deep", disableAPIKey: true, revision: "rev_2" },
    },
  }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/remotes"));
  expect(readLastRemovedReceipt()?.deviceName).toBe("Team Hub");
});

it("M3: switching dedicated key from all to selected sends zero PUTs, keeps list open, and saves chosen channel; GET failure renders LoadError", async () => {
  const inboundRemote: Schemas["http.RemoteResp"] = {
    id: "mo_in",
    name: "AlexMBP",
    alias: "",
    local: false,
    enabled: false,
    outboundConnected: false,
    inboundConnected: true,
    accessor: "key_in_1",
    keyMode: "dedicated",
    sharedChannelPermissions: [],
    receivedChannelIDs: [],
  };
  let failKey = false;
  let keyState: Schemas["http.APIKeyResp"] = {
    id: "key_in_1",
    name: "AlexMBP",
    admin: false,
    readOnly: false,
    allChannels: true,
    allChannelsReadOnly: true,
    channelPermissions: [],
    channelAccess: false,
    morningAccess: true,
    workspaceRead: false,
    status: 1,
  };
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}") return ok(inboundRemote);
    if (path === "/api/v1/remotes/{ref}/channels") return ok({ items: [] });
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    if (path === "/api/v1/channels") {
      return ok({ items: [{ id: "ch_1", name: "家庭Discord", type: "discord", remote: false }], pagination: {} });
    }
    if (path === "/api/v1/apikeys/{apiKeyID}") {
      if (failKey) throw new ApiError(500, "Key read failed");
      return ok(keyState);
    }
    return ok({ items: [] });
  }) as never);
  const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: unknown) => {
    const body = (opts as { body: { allChannels?: boolean; allChannelsReadOnly?: boolean; channelPermissions?: { channelID: string; readOnly: boolean }[] } }).body;
    keyState = {
      ...keyState,
      allChannels: Boolean(body.allChannels),
      allChannelsReadOnly: Boolean(body.allChannelsReadOnly),
      channelPermissions: body.channelPermissions ?? [],
    };
    return ok(inboundRemote);
  }) as never);

  mountDetail("mo_in", "/admin/remotes/mo_in");
  fireEvent.click(await screen.findByRole("tab", { name: new RegExp(copy.tabShared) }));
  const scopeGroup = await screen.findByRole("radiogroup", { name: "通道范围" });
  fireEvent.click(within(scopeGroup).getByRole("radio", { name: "选择通道" }));

  expect(put).not.toHaveBeenCalled();
  expect(await screen.findByText("家庭Discord")).toBeTruthy();

  const permGroup = screen.getByRole("radiogroup", { name: "权限：家庭Discord" });
  fireEvent.click(within(permGroup).getByRole("radio", { name: "只读" }));
  await waitFor(() => expect(put).toHaveBeenCalledTimes(1));
  expect(put).toHaveBeenCalledWith("/api/v1/remotes/{ref}/shares", {
    params: { path: { ref: "mo_in" } },
    body: { direction: "inbound", allChannels: false, allChannelsReadOnly: false, channelPermissions: [{ channelID: "ch_1", readOnly: true }] },
  });

  cleanup();
  failKey = true;
  mountDetail("mo_in", "/admin/remotes/mo_in");
  fireEvent.click(await screen.findByRole("tab", { name: new RegExp(copy.tabShared) }));
  expect(await screen.findByRole("button", { name: /重试/ })).toBeTruthy();
  expect(screen.queryByRole("radiogroup", { name: "通道范围" })).toBeNull();
});

it("M7/M8/M12/M13/M14: covers shared-key share request ignore, 30-pick-2 stateful bulk enable & disable failure, multi-path live/offline disconnect, ClaimOnline diff & transient retry, and RemoveDevice exclusive list/details/409 error", async () => {
  let thirtyOffers: Schemas["http.RemoteChannelOfferResp"][] = Array.from({ length: 30 }, (_, i) => ({
    channelID: `ch_${String(i + 1).padStart(4, "0")}`,
    originMorningID: "mo_hub",
    originMorningName: "Team Hub",
    type: i < 2 ? "feishu" : "discord",
    name: i < 2 ? `飞书群 ${i + 1}` : `Discord ${i + 1}`,
    permission: "read_write",
    online: true,
    liveOnline: true,
    ownerOffline: false,
    seen: i >= 2,
    enablementState: i === 2 || i === 3 ? "enabled" : "undecided",
    otherPeers:
      i === 2
        ? [{ id: "mo_alt", name: "Backup-PC" }]
        : i === 3
          ? [{ id: "mo_sleep", name: "Sleeping-PC" }]
          : [],
    hasOtherLiveRoute: i === 2,
  }));
  let sharedKeyRemote: Schemas["http.RemoteResp"] = {
    ...baseRemote,
    accessor: "key_shared",
    keyMode: "shared",
    keySharedDevices: [{ id: "mo_other", name: "客厅电脑" }],
    sharedChannelPermissions: [{ channelID: "ch_local1", readOnly: true }],
    sharedChannelStatuses: { ch_local1: "accepted", ch_inbound_only: "refused" },
    pendingShareRequest: {
      count: 1,
      requestedAt: "2026-12-24T12:00:00Z",
      channels: [{ channelID: "ch_req1", name: "共享请求通道", type: "discord", permission: "read_only" }],
    },
  };
  let claimList: Schemas["http.ChannelOwnershipClaimResp"][] = [
    {
      id: "cl_b1",
      channelID: "ch_dup1",
      kind: "replacement",
      status: "pending",
      currentMorningID: "mo_old",
      currentMorningName: "Old PC",
      currentType: "discord",
      currentOnline: false,
      incomingMorningID: "mo_hub",
      incomingMorningName: "Team Hub",
      incomingPeerDeviceID: "mo_hub",
      incomingType: "discord",
      incomingName: "销售一号",
      incomingOnline: true,
      revision: 1,
      impact: { automations: 1, webhooks: 0, pendingOutbox: 0, automationIDs: ["task_shared_1"] },
    },
    {
      id: "cl_b2",
      channelID: "ch_dup2",
      kind: "replacement",
      status: "pending",
      currentMorningID: "mo_old",
      currentMorningName: "Old PC",
      currentType: "discord",
      currentOnline: false,
      incomingMorningID: "mo_hub",
      incomingMorningName: "Team Hub",
      incomingPeerDeviceID: "mo_hub",
      incomingType: "discord",
      incomingName: "销售二号",
      incomingOnline: true,
      revision: 1,
      impact: { automations: 1, webhooks: 0, pendingOutbox: 0, automationIDs: ["task_shared_1"] },
    },
    {
      id: "cl_online_diff",
      channelID: "ch_diff",
      kind: "both_online",
      status: "pending",
      currentMorningID: "mo_old",
      currentMorningName: "Old PC",
      currentName: "旧名称Discord",
      currentDisplayName: "旧名称Discord",
      currentReadOnly: false,
      currentType: "discord",
      currentOnline: true,
      incomingMorningID: "mo_hub",
      incomingMorningName: "Team Hub",
      incomingPeerDeviceID: "mo_hub",
      incomingName: "新名称Discord",
      incomingDisplayName: "新名称Discord",
      incomingReadOnly: true,
      incomingType: "discord",
      incomingOnline: true,
      revision: 2,
    },
  ];

  let failPreview = false;
  let clB2Attempts = 0;
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}") return ok(sharedKeyRemote);
    if (path === "/api/v1/remotes/{ref}/channels") return ok({ items: thirtyOffers });
    if (path === "/api/v1/channel-claims") return ok({ items: claimList });
    if (path === "/api/v1/channels") {
      return ok({
        items: [
          { id: "ch_local1", name: "本机Discord", type: "discord", remote: false },
          { id: "ch_inbound_only", name: "被连入授权Discord", type: "discord", remote: false },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/apikeys/{apiKeyID}") {
      return ok({ id: "key_shared", name: "共用密钥", admin: false, readOnly: false, allChannels: false, allChannelsReadOnly: false, channelPermissions: [{ channelID: "ch_inbound_only", readOnly: true }], morningAccess: false, status: 1 });
    }
    if (path === "/api/v1/remotes/{ref}/removal-preview") {
      if (failPreview) throw new ApiError(500, "Preview reload failed");
      return ok({
        deviceID: "mo_hub",
        deviceName: "Team Hub",
        revision: "rev_a",
        exclusiveChannels: [
          { channelID: "ch_0001", name: "同名Discord", type: "discord", originMorningID: "mo_hub", originMorningName: "Team Hub" },
          { channelID: "ch_0002", name: "同名Discord", type: "discord", originMorningID: "mo_hub", originMorningName: "Team Hub" },
        ],
        multiPathChannels: [],
        directoryCacheCount: 10,
        archivedEntitiesCount: 2,
        impact: { automations: 1, webhooks: 0, pendingOutbox: 0 },
        affectedAutomations: [{ id: "task_digest_1", name: "每日简报规则", summary: "message" }],
        apiKey: { id: "key_shared", name: "共用密钥", admin: false, readOnly: false, dedicated: false, otherDevices: [{ id: "mo_other", name: "客厅电脑" }] },
      });
    }
    return ok({ items: [] });
  }) as never);

  let patchFail = false;
  const patch = vi.spyOn(client, "PATCH").mockImplementation((async (_path: string, opts: unknown) => {
    if (patchFail) throw new ApiError(500, "Patch failed");
    const body = (opts as { body?: { updates?: { channelID: string; state: "undecided" | "enabled" | "disabled" }[]; markAllSeen?: boolean } })?.body;
    const updateMap = new Map((body?.updates ?? []).map((u) => [u.channelID, u.state]));
    thirtyOffers = thirtyOffers.map((item) => ({
      ...item,
      enablementState: updateMap.get(item.channelID!) ?? item.enablementState,
      seen: body?.markAllSeen ? true : item.seen,
    }));
    return ok({ items: thirtyOffers });
  }) as never);

  const post = vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: unknown) => {
    if (path === "/api/v1/remotes/{ref}/allow-shares") {
      sharedKeyRemote = { ...sharedKeyRemote, pendingShareRequest: undefined };
      return ok(sharedKeyRemote);
    }
    if (path === "/api/v1/channel-claims/{id}/resolve") {
      const id = (opts as { params: { path: { id: string } } }).params.path.id;
      if (id === "cl_b2") {
        clB2Attempts += 1;
        if (clB2Attempts === 1) throw new ApiError(500, "Second claim failed");
      }
      claimList = claimList.filter((item) => item.id !== id);
      return ok({ id, status: "resolved" });
    }
    if (path === "/api/v1/remotes/{ref}/replace") {
      return ok({ ...sharedKeyRemote, id: "mo_hub_new", name: "Team Hub Replaced" });
    }
    if (path === "/api/v1/remotes") {
      throw new ApiError(409, "Identity changed", "", {
        candidate: {
          previousMorningID: "mo_hub",
          previousMorningName: "Team Hub",
          newMorningID: "mo_hub_new",
          newMorningName: "Team Hub Replaced",
          url: "https://hub.example.com",
          matchedChannels: [],
        },
      });
    }
    return ok({});
  }) as never);

  const { router } = mountDetail();

  const shareBanner = (await screen.findByText(/共用同一个 API Key/)).closest("section")!;
  expect(within(shareBanner).queryByRole("button", { name: copy.shareRequestAllow })).toBeNull();
  expect(await within(shareBanner).findByRole("link", { name: copy.shareRequestEditKey })).toBeTruthy();
  expect(within(shareBanner).getByRole("link", { name: copy.shareRequestSwitchDedicated })).toBeTruthy();
  fireEvent.click(within(shareBanner).getByRole("button", { name: copy.shareRequestIgnore }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/remotes/{ref}/allow-shares", {
    params: { path: { ref: "mo_hub" } },
    body: { allow: false },
  }));
  await waitFor(() => expect(screen.queryByText(/共用同一个 API Key/)).toBeNull());

  expect(screen.getByText(/旧名称Discord/)).toBeTruthy();
  expect(screen.getByText(/新名称Discord/)).toBeTruthy();
  expect(screen.getByText(copy.claimOnlineReadOnlyWarning)).toBeTruthy();

  expect(screen.getByText("受影响引用：1 个自动化")).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: "确认并接管 2 个通道" }));
  expect(await screen.findByText("已完成 1 个，1 个失败")).toBeTruthy();
  const retryBtn = screen.getByRole("button", { name: "重试剩余项（1）" });
  fireEvent.click(retryBtn);
  await waitFor(() => expect(screen.queryByText("已完成 1 个，1 个失败")).toBeNull());
  await waitFor(() => expect(screen.queryByText("销售二号")).toBeNull());

  fireEvent.change(screen.getByPlaceholderText(copy.searchChannelsPlaceholder), { target: { value: "飞书群" } });
  fireEvent.click(screen.getByRole("button", { name: "全部启用 (2)" }));
  await waitFor(() => expect(patch).toHaveBeenCalledWith("/api/v1/remotes/{ref}/channels", {
    params: { path: { ref: "mo_hub" } },
    body: {
      updates: [
        { channelID: "ch_0001", state: "enabled" },
        { channelID: "ch_0002", state: "enabled" },
      ],
      markAllSeen: true,
    },
  }));
  fireEvent.change(screen.getByPlaceholderText(copy.searchChannelsPlaceholder), { target: { value: "" } });
  expect(await screen.findByRole("radio", { name: "已启用 4" })).toBeTruthy();
  expect(screen.getByRole("radio", { name: "未启用 26" })).toBeTruthy();

  fireEvent.change(screen.getByPlaceholderText(copy.searchChannelsPlaceholder), { target: { value: "Discord 3" } });
  patchFail = true;
  fireEvent.click(screen.getByRole("switch", { name: "在本机启用 Discord 3" }));
  const mpConfirm = within(await screen.findByRole("alertdialog"));
  expect(mpConfirm.getByText(/Backup-PC/)).toBeTruthy();
  fireEvent.click(mpConfirm.getByRole("button", { name: copy.disableMultiPathConfirm }));
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(2));
  expect(screen.queryByText(/已停用「Discord 3」/)).toBeNull();
  fireEvent.click(mpConfirm.getByRole("button", { name: copy.cancel }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  patchFail = false;

  fireEvent.click(screen.getByRole("button", { name: copy.disconnect }));
  const discDlg = within(await screen.findByRole("dialog"));
  expect(discDlg.getByText(/「Discord 3」\s*仍有其他在线路径，不受影响/)).toBeTruthy();
  expect(discDlg.getByText(/「Discord 4」.*会离线/)).toBeTruthy();
  fireEvent.click(discDlg.getByRole("button", { name: copy.cancel }));

  fireEvent.click(screen.getByRole("tab", { name: new RegExp(copy.tabShared) }));
  const ackHeading = await screen.findByText(copy.inboundAckStatusTitle);
  const ackSection = ackHeading.parentElement!;
  expect(within(ackSection).getByText("被连入授权Discord")).toBeTruthy();
  expect(within(ackSection).getByRole("button", { name: copy.reassignIDAction })).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: copy.removeDevice }));
  const rmDlg = within(await screen.findByRole("dialog"));
  expect(await rmDlg.findByText("将被移除的独占通道（2）")).toBeTruthy();
  expect(rmDlg.getByText("ch_0001")).toBeTruthy();
  expect(rmDlg.getByText("ch_0002")).toBeTruthy();
  expect(rmDlg.getByRole("checkbox", { name: /共用密钥/ }).getAttribute("aria-checked")).toBe("false");
  fireEvent.click(rmDlg.getByRole("button", { name: copy.removeExpandDetails }));
  expect(await rmDlg.findByText("每日简报规则")).toBeTruthy();

  failPreview = true;
  vi.spyOn(client, "DELETE").mockRejectedValueOnce(new ApiError(409, "Stale revision"));
  fireEvent.click(rmDlg.getByRole("button", { name: copy.removeConfirmStandard }));
  await waitFor(() => {
    const confirmBtn = rmDlg.getByRole("button", { name: copy.removeConfirmStandard }) as HTMLButtonElement;
    expect(confirmBtn.disabled).toBe(true);
  });
  fireEvent.click(rmDlg.getByRole("button", { name: copy.cancel }));

  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Team Hub" }));
  await user.click(await screen.findByRole("menuitem", { name: copy.updateKey }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/remotes/mo_hub/connect"));
  expect(screen.queryByRole("dialog")).toBeNull();
  fireEvent.change(await screen.findByLabelText(new RegExp(copy.keyLabel)), { target: { value: "sk-new-key" } });
  fireEvent.click(screen.getByRole("button", { name: copy.connectAction }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/remotes", {
    body: { url: "https://hub.example.com", key: "sk-new-key", updateKey: true, remoteID: "mo_hub" },
  }));
  expect(await screen.findByText(copy.identityChangedTitle)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: copy.identityReplaceAction }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/remotes/{ref}/replace", expect.objectContaining({
    params: { path: { ref: "mo_hub" } },
    body: expect.objectContaining({ mode: "replace" }),
  })));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/remotes/mo_hub_new"));
});

it("M7/M11/M13: preserves overlapping inbound ACK when peerAcceptsShares=false, separates waiting_owner from backup-readable offline channel, and disables submit until delayed 409 refetch completes", async () => {
  let claims: Schemas["http.ChannelOwnershipClaimResp"][] = [
    {
      id: "cl_r1",
      channelID: "ch_r1",
      kind: "replacement",
      status: "pending",
      currentMorningID: "mo_old",
      currentMorningName: "Old PC",
      currentType: "discord",
      currentOnline: false,
      incomingMorningID: "mo_hub",
      incomingMorningName: "Team Hub",
      incomingPeerDeviceID: "mo_hub",
      incomingType: "discord",
      incomingName: "接管一",
      incomingOnline: true,
      revision: 1,
    },
    {
      id: "cl_r2",
      channelID: "ch_r2",
      kind: "replacement",
      status: "pending",
      currentMorningID: "mo_old",
      currentMorningName: "Old PC",
      currentType: "discord",
      currentOnline: false,
      incomingMorningID: "mo_hub",
      incomingMorningName: "Team Hub",
      incomingPeerDeviceID: "mo_hub",
      incomingType: "discord",
      incomingName: "接管二旧名",
      incomingOnline: true,
      revision: 1,
    },
  ];

  const overlapRemote: Schemas["http.RemoteResp"] = {
    ...baseRemote,
    accessor: "key_overlap",
    keyMode: "dedicated",
    peerAcceptsShares: false,
    sharedChannelPermissions: [{ channelID: "ch_overlap", readOnly: true }],
    sharedChannelStatuses: { ch_overlap: "accepted" },
  };

  let holdClaimsRefetch = false;
  let releaseClaimsRefetch: (() => void) | undefined;
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}") return ok(overlapRemote);
    if (path === "/api/v1/remotes/{ref}/channels") {
      return ok({
        items: [
          {
            channelID: "ch_bak1",
            originMorningID: "mo_hub",
            originMorningName: "Team Hub",
            type: "discord",
            name: "离线备份Discord",
            permission: "read_only",
            online: false,
            liveOnline: false,
            ownerOffline: false,
            hasOwnerBackup: true,
            enablementState: "enabled",
            seen: true,
            directoryState: { status: "waiting_owner" },
          },
        ],
      });
    }
    if (path === "/api/v1/channel-claims") {
      if (holdClaimsRefetch) {
        await new Promise<void>((resolve) => {
          releaseClaimsRefetch = resolve;
        });
      }
      return ok({ items: claims });
    }
    if (path === "/api/v1/channels") {
      return ok({
        items: [{ id: "ch_overlap", name: "重叠Discord", type: "discord", remote: false }],
        pagination: {},
      });
    }
    if (path === "/api/v1/apikeys/{apiKeyID}") {
      return ok({
        id: "key_overlap",
        name: "Hub Dedicated",
        status: 1,
        admin: false,
        readOnly: false,
        allChannels: false,
        allChannelsReadOnly: false,
        channelAccess: false,
        morningAccess: true,
        workspaceRead: false,
        channelPermissions: [{ channelID: "ch_overlap", readOnly: true }],
      });
    }
    return ok({ items: [] });
  }) as never);

  let clR2Attempts = 0;
  const resolvedRevisions: { id: string; revision: number }[] = [];
  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: unknown) => {
    if (path === "/api/v1/channel-claims/{id}/resolve") {
      const id = (opts as { params: { path: { id: string } }; body: { revision: number } }).params.path.id;
      const rev = (opts as { params: { path: { id: string } }; body: { revision: number } }).body.revision;
      resolvedRevisions.push({ id, revision: rev });
      if (id === "cl_r2" && rev === 1) {
        clR2Attempts += 1;
        if (clR2Attempts === 1) {
          throw new ApiError(500, "Temporary failure");
        }
        holdClaimsRefetch = true;
        claims = claims.map((c) => (c.id === "cl_r2" ? { ...c, revision: 2, incomingName: "接管二最新名" } : c));
        throw new ApiError(409, "Claim revision changed");
      }
      claims = claims.filter((c) => c.id !== id);
      return ok({ id, status: "resolved" });
    }
    return ok({});
  }) as never);

  mountDetail();
  expect(await screen.findByText(copy.syncChannelOfflineInitialBackup)).toBeTruthy();
  expect(screen.queryByText(copy.syncWaitingOwner)).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: "确认并接管 2 个通道" }));
  const retryRemainingBtn = await screen.findByRole("button", { name: "重试剩余项（1）" });
  fireEvent.click(retryRemainingBtn);

  await waitFor(() => expect(screen.getAllByText(copy.claimStaleRefreshing).length).toBeGreaterThan(0));
  expect(screen.queryByText(copy.claimStaleError)).toBeNull();
  expect(screen.queryByRole("button", { name: /重试剩余项/ })).toBeNull();
  const blockedConfirm = screen.getByRole("button", { name: "确认并接管 1 个通道" }) as HTMLButtonElement;
  expect(blockedConfirm.disabled).toBe(true);
  fireEvent.click(blockedConfirm);
  expect(resolvedRevisions).toEqual([
    { id: "cl_r1", revision: 1 },
    { id: "cl_r2", revision: 1 },
    { id: "cl_r2", revision: 1 },
  ]);

  holdClaimsRefetch = false;
  releaseClaimsRefetch?.();
  expect(await screen.findByText("接管二最新名")).toBeTruthy();
  expect(await screen.findByText(copy.claimStaleError)).toBeTruthy();
  expect(screen.queryByRole("button", { name: /重试剩余项/ })).toBeNull();

  const readyConfirm = screen.getByRole("button", { name: "确认并接管 1 个通道" }) as HTMLButtonElement;
  await waitFor(() => expect(readyConfirm.disabled).toBe(false));
  fireEvent.click(readyConfirm);
  await waitFor(() => expect(screen.queryByText("接管二最新名")).toBeNull());
  expect(resolvedRevisions).toEqual([
    { id: "cl_r1", revision: 1 },
    { id: "cl_r2", revision: 1 },
    { id: "cl_r2", revision: 1 },
    { id: "cl_r2", revision: 2 },
  ]);

  fireEvent.click(screen.getByRole("tab", { name: new RegExp(copy.tabShared) }));
  expect(await screen.findByText(copy.ackWaitingAllow)).toBeTruthy();
  const ackHeading = await screen.findByText(copy.inboundAckStatusTitle);
  const ackSection = ackHeading.parentElement!;
  expect(within(ackSection).getByText("重叠Discord")).toBeTruthy();
  expect(within(ackSection).getByText(copy.ackAccepted)).toBeTruthy();
});

it("navigates to new device and keeps unverifiable counts separate on keep_separate identity replacement", async () => {
  const peer: Schemas["http.RemoteResp"] = { ...baseRemote, outboundConnected: false, lastError: "remote identity mismatch" };
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes") return ok([peer]);
    if (path === "/api/v1/remotes/{ref}") return ok(peer);
    if (path === "/api/v1/remotes/{ref}/offers") return ok([]);
    if (path === "/api/v1/remotes/claims") return ok([]);
    if (path === "/api/v1/remotes/{ref}/removal-preview") return ok({ remoteID: "mo_hub", revision: "rev-1", exclusiveChannels: [], multiPathChannels: [] });
    if (path === "/api/v1/channels") return ok([]);
    if (path === "/api/v1/admin/api-keys") return ok({ items: [] });
    if (path === "/api/v1/morning") return ok({ id: "mo_local", name: "Local" });
    return ok([]);
  }) as unknown as typeof client.GET);

  const post = vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes") {
      throw new ApiError(409, "Identity changed", "", {
        candidate: {
          previousMorningID: "mo_hub",
          previousMorningName: "Team Hub",
          newMorningID: "mo_hub_sep",
          newMorningName: "Team Hub Backup",
          url: "https://hub.example.com",
          matchedChannels: [
            { channelID: "ch_m1", name: "Discord工作号", type: "discord", accountMatch: "matched" },
            { channelID: "ch_u1", name: "自定义通知 1", type: "custom", accountMatch: "unverifiable" },
            { channelID: "ch_u2", name: "自定义通知 2", type: "custom", accountMatch: "unverifiable" },
          ],
        },
      });
    }
    if (path === "/api/v1/remotes/{ref}/replace") {
      return ok({ ...baseRemote, id: "mo_hub_sep", name: "Team Hub Backup", alias: "Team Hub Backup" });
    }
    return ok({});
  }) as unknown as typeof client.POST);

  const { router } = mountDetail("mo_hub");
  await screen.findByRole("heading", { level: 2, name: "Team Hub" });
  fireEvent.click(screen.getByRole("link", { name: copy.updateKey }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/remotes/mo_hub/connect"));
  expect(screen.queryByRole("dialog")).toBeNull();
  fireEvent.change(await screen.findByLabelText(new RegExp(copy.keyLabel)), { target: { value: "sk-new-key" } });
  fireEvent.click(screen.getByRole("button", { name: copy.connectAction }));
  expect(await screen.findByText(copy.identityChangedTitle)).toBeTruthy();
  expect(screen.getByText(/1 个通道类型、账号一致；另有 2 个无法核对/)).toBeTruthy();
  fireEvent.click(screen.getByRole("radio", { name: new RegExp(copy.identitySeparateTitle) }));
  fireEvent.click(screen.getByRole("button", { name: copy.identitySeparateAction }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/remotes/{ref}/replace", expect.objectContaining({
    params: { path: { ref: "mo_hub" } },
    body: expect.objectContaining({ mode: "keep_separate" }),
  })));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/remotes/mo_hub_sep"));
});

it("removing a device from detail page emits zero old-device GETs during in-flight DELETE WS events and after completion", async () => {
  let deleteStarted = false;
  let deleted = false;
  let oldDeviceGetsAfterRemoveStart = 0;
  let resolveDelete: (() => void) | undefined;
  const listeners = new Set<(event: { id: string; type: string; source: string; time: string; data: unknown }) => void>();
  vi.spyOn(events, "subscribe").mockImplementation((fn) => {
    listeners.add(fn as never);
    return () => {
      listeners.delete(fn as never);
    };
  });

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}") {
      if (deleteStarted || deleted) {
        oldDeviceGetsAfterRemoveStart += 1;
        throw new ApiError(404, "Not found");
      }
      return ok(baseRemote);
    }
    if (path === "/api/v1/remotes/{ref}/channels") {
      if (deleteStarted || deleted) {
        oldDeviceGetsAfterRemoveStart += 1;
        throw new ApiError(404, "Not found");
      }
      return ok({ items: [] });
    }
    if (path === "/api/v1/remotes/{ref}/removal-preview") {
      return ok({
        remoteID: "mo_hub",
        remoteName: "Team Hub",
        revision: "rev-clean-1",
        exclusiveChannels: [],
        multiPathChannels: [],
        directoryCacheCount: 0,
        archivedEntitiesCount: 0,
        impact: { automations: 0, webhooks: 0, pendingOutbox: 0 },
      });
    }
    if (path === "/api/v1/remotes") return ok({ items: deleted ? [] : [baseRemote] });
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/apikeys") return ok({ items: [], pagination: {} });
    return ok({ items: [] });
  }) as unknown as typeof client.GET);

  vi.spyOn(client, "DELETE").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}") {
      deleteStarted = true;
      await new Promise<void>((resolve) => {
        resolveDelete = () => {
          deleted = true;
          resolve();
        };
      });
      return ok({ removed: true });
    }
    return ok({});
  }) as unknown as typeof client.DELETE);

  const { router } = mountDetail("mo_hub");
  await screen.findByRole("heading", { level: 2, name: "Team Hub" });

  fireEvent.click(screen.getByRole("button", { name: copy.removeDevice }));

  const dialog = within(await screen.findByRole("dialog"));
  const confirmBtn = await dialog.findByRole("button", { name: copy.removeConfirmStandard });
  await waitFor(() => expect((confirmBtn as HTMLButtonElement).disabled).toBe(false));
  fireEvent.click(confirmBtn);

  await waitFor(() => expect(deleteStarted).toBe(true));

  const inFlightEvents = [
    { id: "evt_1", type: "channel.status", source: "/channels/ch_a0001", time: "2026-12-25T00:00:00Z", data: { online: false } },
    { id: "evt_2", type: "channel.updated", source: "/channels/ch_a0001", time: "2026-12-25T00:00:00Z", data: { channelID: "ch_a0001" } },
    { id: "evt_3", type: "remote.updated", source: "", time: "2026-12-25T00:00:00Z", data: { remoteID: "mo_hub", reason: "disconnected" } },
    { id: "evt_4", type: "remote.updated", source: "", time: "2026-12-25T00:00:00Z", data: { remoteID: "mo_hub", reason: "removed" } },
  ];
  for (const evt of inFlightEvents) {
    listeners.forEach((fn) => fn(evt));
  }
  await Promise.resolve();
  expect(oldDeviceGetsAfterRemoveStart).toBe(0);

  resolveDelete?.();

  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/remotes"));
  expect(await screen.findByText("LIST_PAGE")).toBeTruthy();

  for (const evt of inFlightEvents) {
    listeners.forEach((fn) => fn(evt));
  }
  await Promise.resolve();
  expect(oldDeviceGetsAfterRemoveStart).toBe(0);
});

it("F1 & F4: excludes enabled offers from new count/badge and never renders raw key_ accessor ID in detail header", async () => {
  let keyMode: "pending" | "success" | "error" = "pending";
  const remoteWithAccessor: Schemas["http.RemoteResp"] = {
    ...baseRemote,
    accessor: "key_01internalhidden",
    keyMode: "dedicated",
  };
  const offers: Schemas["http.RemoteChannelOfferResp"][] = [
    {
      channelID: "ch_enabled_unseen",
      originMorningID: "mo_hub",
      originMorningName: "Team Hub",
      type: "discord",
      name: "自动启用Discord",
      permission: "read_only",
      online: true,
      ownerOffline: false,
      seen: false,
      enablementState: "enabled",
    },
    {
      channelID: "ch_undecided_unseen",
      originMorningID: "mo_hub",
      originMorningName: "Team Hub",
      type: "feishu",
      name: "待选择飞书",
      permission: "read_only",
      online: true,
      ownerOffline: false,
      seen: false,
      enablementState: "undecided",
    },
  ];

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}") return ok(remoteWithAccessor);
    if (path === "/api/v1/remotes/{ref}/channels") return ok({ items: offers });
    if (path === "/api/v1/apikeys/{apiKeyID}") {
      if (keyMode === "pending") {
        return new Promise(() => {});
      }
      if (keyMode === "error") {
        throw new ApiError(500, "Key lookup failed");
      }
      return ok({ id: "key_01internalhidden", name: "办公室 Mac 互联 Key", status: 1, morningAccess: true });
    }
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
    return ok({ items: [] });
  }) as unknown as typeof client.GET);

  mountDetail("mo_hub");
  await screen.findByRole("heading", { level: 2, name: "Team Hub" });
  expect(document.body.textContent).not.toContain("key_01internalhidden");
  expect(document.body.textContent).not.toContain("key_");

  expect(await screen.findByText("自动启用Discord")).toBeTruthy();
  const newFilterBtn = screen.getByRole("radio", { name: formatMessage(copy.filterNew, { count: 1 }) });
  expect(newFilterBtn).toBeTruthy();
  const enabledRow = screen.getByText("自动启用Discord").closest("div.flex.items-start.justify-between") as HTMLElement;
  expect(within(enabledRow).queryByText(copy.badgeNew)).toBeNull();
  const undecidedRow = screen.getByText("待选择飞书").closest("div.flex.items-start.justify-between") as HTMLElement;
  expect(within(undecidedRow).getByText(copy.badgeNew)).toBeTruthy();

  fireEvent.click(newFilterBtn);
  expect(screen.queryByText("自动启用Discord")).toBeNull();
  expect(screen.getByText("待选择飞书")).toBeTruthy();

  cleanup();
  query.clear();

  keyMode = "success";
  mountDetail("mo_hub");
  await screen.findByRole("heading", { level: 2, name: "Team Hub" });
  expect(await screen.findByText(/办公室 Mac 互联 Key/)).toBeTruthy();
  expect(document.body.textContent).not.toContain("key_");

  cleanup();
  query.clear();

  keyMode = "error";
  mountDetail("mo_hub");
  await screen.findByRole("heading", { level: 2, name: "Team Hub" });
  await Promise.resolve();
  expect(document.body.textContent).not.toContain("办公室 Mac 互联 Key");
  expect(document.body.textContent).not.toContain("key_");
});

it("Case 9 (multi-tab): two simultaneous old-device detail views emit zero 404 GETs on replace + identity_replaced WS event and both redirect to newID", async () => {
  const oldRemote: Schemas["http.RemoteResp"] = {
    ...baseRemote,
    id: "mo_old",
    name: "WorkstationA",
    alias: "",
    enabled: false,
    outboundConnected: false,
    inboundConnected: true,
    pendingClaimsCount: 2,
    lastErrorCode: "link.identity_changed",
    lastError: "error [link.identity_changed]: peer identity mismatch",
  };
  const newRemote: Schemas["http.RemoteResp"] = {
    ...baseRemote,
    id: "mo_new",
    name: "WorkstationA",
    alias: "",
    enabled: true,
    outboundConnected: true,
    inboundConnected: false,
    pendingClaimsCount: 0,
    lastErrorCode: "",
    lastError: "",
  };

  let replaceStarted = false;
  let resolveReplace: (() => void) | undefined;
  let oldDeviceGetsAfterStart = 0;

  const listeners = new Set<(event: { id: string; type: string; source: string; time: string; data: unknown }) => void>();
  vi.spyOn(events, "subscribe").mockImplementation((fn) => {
    listeners.add(fn as never);
    return () => {
      listeners.delete(fn as never);
    };
  });

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: { ref?: string } } }) => {
    const ref = opts?.params?.path?.ref;
    if ((path === "/api/v1/remotes/{ref}" || path === "/api/v1/remotes/{ref}/channels") && ref === "mo_old") {
      if (replaceStarted) {
        oldDeviceGetsAfterStart += 1;
        throw new ApiError(404, "Not found");
      }
      return path === "/api/v1/remotes/{ref}" ? ok(oldRemote) : ok({ items: [] });
    }
    if (path === "/api/v1/remotes/{ref}" && ref === "mo_new") return ok(newRemote);
    if (path === "/api/v1/remotes/{ref}/channels" && ref === "mo_new") return ok({ items: [] });
    if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/remotes") return ok({ items: replaceStarted ? [newRemote] : [oldRemote] });
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/apikeys") return ok({ items: [], pagination: {} });
    return ok({ items: [] });
  }) as never);

  const postSpy = vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}/replace-preview") {
      return ok({
        previousMorningID: "mo_old",
        previousMorningName: "WorkstationA",
        newMorningID: "mo_new",
        newMorningName: "WorkstationA",
        url: "https://hub.example.com",
        keyValid: true,
        probeStatus: "ok",
        previousHasInbound: true,
        matchedChannels: [],
        cleanableChannels: [
          {
            channelID: "ch_clean_1",
            name: "旧通道 1",
            type: "discord",
            ownedByPrevious: true,
            enablement: "enabled",
            cleanableReason: "unmatched",
            defaultChecked: true,
            contactsCount: 120,
            groupsCount: 10,
            membersCount: 400,
            archivedCount: 3,
            hasLocalAliasOrComment: true,
            automationsCount: 1,
            webhooksCount: 0,
            pendingOutboxCount: 0,
            likelyReplacedBy: { channelID: "ch_new_1", name: "新通道 1" },
          },
          {
            channelID: "ch_clean_2",
            name: "旧通道 2",
            type: "discord",
            ownedByPrevious: true,
            enablement: "disabled",
            cleanableReason: "unmatched",
            defaultChecked: true,
            contactsCount: 50,
            groupsCount: 2,
            membersCount: 80,
            archivedCount: 0,
            hasLocalAliasOrComment: false,
            automationsCount: 0,
            webhooksCount: 0,
            pendingOutboxCount: 0,
            likelyReplacedBy: { channelID: "ch_new_2", name: "新通道 2" },
          },
        ],
      });
    }
    if (path === "/api/v1/remotes/{ref}/replace") {
      replaceStarted = true;
      await new Promise<void>((resolve) => {
        resolveReplace = resolve;
      });
      return ok(newRemote);
    }
    return ok({});
  }) as never);

  const deleteCalls: Array<{ channelID: string; requireDetached?: boolean }> = [];
  vi.spyOn(client, "DELETE").mockImplementation((async (path: string, opts?: { params?: { path?: { channelID?: string }; query?: { requireDetached?: boolean } } }) => {
    if (path === "/api/v1/channels/{channelID}") {
      const channelID = opts?.params?.path?.channelID ?? "";
      deleteCalls.push({ channelID, requireDetached: opts?.params?.query?.requireDetached });
      if (channelID === "ch_clean_2") {
        throw new ApiError(409, "Channel recovered");
      }
      return ok({ deleted: true });
    }
    return ok({});
  }) as never);

  const makeTab = () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    qc.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
    const root = createRootRoute();
    const listRoute = createRoute({ getParentRoute: () => root, path: "/admin/remotes", component: () => <div>LIST_PAGE</div> });
    const detailRoute = createRoute({ getParentRoute: () => root, path: "/admin/remotes/$remoteID", component: RemoteDetailPage });
    const connectRoute = createRoute({
      getParentRoute: () => root,
      path: "/admin/remotes/$remoteID/connect",
      validateSearch: (s: Record<string, unknown>) => ({ mode: typeof s.mode === "string" ? s.mode : undefined }),
      component: RemoteConnectPage,
    });
    const router = createRouter({
      routeTree: root.addChildren([listRoute, detailRoute, connectRoute]),
      history: createMemoryHistory({ initialEntries: ["/admin/remotes/mo_old"] }),
    });
    const view = render(
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );
    return { qc, router, view };
  };

  const tab1 = makeTab();
  const tab2 = makeTab();

  try {
    await waitFor(() => expect(within(tab1.view.container).getByText(copy.identityChangedErrorSummary)).toBeTruthy());
    await waitFor(() => expect(within(tab2.view.container).getByText(copy.identityChangedErrorSummary)).toBeTruthy());
    await waitFor(() => expect(listeners.size).toBeGreaterThanOrEqual(2));
    expect(within(tab1.view.container).getByText(copy.statusAttention)).toBeTruthy();
    expect(within(tab1.view.container).queryByText(copy.statusPending)).toBeNull();
    expect(document.body.textContent).not.toContain("error [link.identity_changed]");

    fireEvent.click(within(tab1.view.container).getByRole("link", { name: copy.confirmAndReplaceDevice }));
    await waitFor(() => expect(postSpy).toHaveBeenCalledWith("/api/v1/remotes/{ref}/replace-preview", {
      params: { path: { ref: "mo_old" } },
      body: {},
    }));

    const tab1Scope = within(tab1.view.container);
    expect(await tab1Scope.findByText(copy.previousHasInboundNote)).toBeTruthy();
    expect(tab1Scope.getByText(/同账号新通道：新通道 1 \(ch_new_1\)/)).toBeTruthy();
    expect(tab1Scope.getByText(copy.cleanableDisabledBadge)).toBeTruthy();
    expect(tab1Scope.getByText(copy.cleanableAliasCommentWarning)).toBeTruthy();
    expect(tab1Scope.getByText(/1 个自动化/)).toBeTruthy();
    expect(tab1Scope.getByText(/3 个有备注\/标签对象归档保留/)).toBeTruthy();

    fireEvent.click(tab1Scope.getByRole("button", { name: copy.identityReplaceAction }));
    await waitFor(() => expect(replaceStarted).toBe(true));

    const wsEvents = [
      { id: "e1", type: "remote.updated", source: "", time: "2026-12-25T00:00:00Z", data: { remoteID: "mo_new", previousRemoteID: "mo_old", reason: "identity_replaced" } },
      { id: "e2", type: "channel.status", source: "/channels/ch_clean_1", time: "2026-12-25T00:00:00Z", data: { online: false } },
      { id: "e3", type: "remote.updated", source: "", time: "2026-12-25T00:00:00Z", data: { remoteID: "mo_new", reason: "connected" } },
    ];
    for (const evt of wsEvents) {
      listeners.forEach((fn) => fn(evt));
    }

    await waitFor(() => expect(tab2.router.state.location.pathname).toBe("/admin/remotes/mo_new"));
    expect(oldDeviceGetsAfterStart).toBe(0);

    resolveReplace?.();
    await waitFor(() => expect(tab1.router.state.location.pathname).toBe("/admin/remotes/mo_new"));
    expect(deleteCalls).toEqual([
      { channelID: "ch_clean_1", requireDetached: true },
      { channelID: "ch_clean_2", requireDetached: true },
    ]);
    expect(oldDeviceGetsAfterStart).toBe(0);
  } finally {
    tab1.qc.clear();
    tab2.qc.clear();
  }
});

it("handles all 4 preview states (identityUnchanged, auth_failed inline reprobe, unreachable retry, ok with previousStillConnected/mismatches/409 refresh)", async () => {
  const idChangedRemote: Schemas["http.RemoteResp"] = {
    ...baseRemote,
    id: "mo_old",
    name: "WorkstationA",
    enabled: false,
    outboundConnected: false,
    inboundConnected: false,
    lastErrorCode: "link.identity_changed",
    lastError: "error [link.identity_changed]: mismatch",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}") return ok(idChangedRemote);
    if (path === "/api/v1/remotes/{ref}/channels") return ok({ items: [] });
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
    return ok({ items: [] });
  }) as never);

  let previewStage: "unchanged" | "auth_failed" | "unreachable" | "ok_still_connected" | "ok_ready" = "unchanged";
  let failReplaceConflictOnce = true;

  const postSpy = vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: Record<string, unknown> }) => {
    if (path === "/api/v1/remotes/{ref}/connect") {
      return ok({ ...idChangedRemote, enabled: true, outboundConnected: true, lastErrorCode: "" });
    }
    if (path === "/api/v1/remotes/{ref}/replace-preview") {
      if (previewStage === "unchanged") {
        return ok({
          previousMorningID: "mo_old",
          previousMorningName: "WorkstationA",
          newMorningID: "mo_old",
          newMorningName: "WorkstationA",
          url: "https://hub.example.com",
          identityUnchanged: true,
          keyValid: true,
          probeStatus: "ok",
          matchedChannels: [],
          cleanableChannels: [],
        });
      }
      if (previewStage === "auth_failed") {
        if (opts?.body?.key === "sk-fresh-key") {
          previewStage = "unreachable";
          return ok({
            previousMorningID: "mo_old",
            previousMorningName: "WorkstationA",
            newMorningID: "mo_new",
            newMorningName: "WorkstationA-New",
            url: "https://hub.example.com",
            keyValid: true,
            probeStatus: "unreachable",
            matchedChannels: [],
            cleanableChannels: [
              {
                channelID: "ch_u1",
                name: "离线旧通道",
                type: "discord",
                ownedByPrevious: true,
                enablement: "enabled",
                cleanableReason: "unmatched",
                defaultChecked: true,
                contactsCount: 10,
                groupsCount: 1,
                membersCount: 5,
                archivedCount: 0,
              },
            ],
          });
        }
        return ok({
          previousMorningID: "mo_old",
          previousMorningName: "WorkstationA",
          newMorningID: "mo_new",
          newMorningName: "WorkstationA-New",
          url: "https://hub.example.com",
          keyValid: false,
          probeStatus: "auth_failed",
          matchedChannels: [],
          cleanableChannels: [
            {
              channelID: "ch_a1",
              name: "鉴权失败未勾选通道",
              type: "discord",
              ownedByPrevious: true,
              enablement: "enabled",
              cleanableReason: "unmatched",
              defaultChecked: false,
              contactsCount: 5,
              groupsCount: 0,
              membersCount: 0,
              archivedCount: 0,
            },
          ],
        });
      }
      if (previewStage === "unreachable") {
        previewStage = "ok_still_connected";
        return ok({
          previousMorningID: "mo_old",
          previousMorningName: "WorkstationA",
          newMorningID: "mo_new",
          newMorningName: "WorkstationA-New",
          url: "https://hub.example.com",
          keyValid: true,
          probeStatus: "ok",
          previousStillConnected: true,
          matchedChannels: [],
          cleanableChannels: [],
        });
      }
      return ok({
        previousMorningID: "mo_old",
        previousMorningName: "WorkstationA",
        newMorningID: "mo_new",
        newMorningName: "WorkstationA-New",
        url: "https://hub.example.com",
        keyValid: true,
        probeStatus: "ok",
        previousStillConnected: false,
        matchedChannels: [
          { channelID: "ch_m1", name: "同ID通道", type: "discord", online: true, accountMatch: "matched" },
        ],
        cleanableChannels: [
          {
            channelID: "ch_mismatch",
            name: "账号不符通道",
            type: "discord",
            ownedByPrevious: true,
            enablement: "undecided",
            cleanableReason: "account_mismatch",
            defaultChecked: false,
            contactsCount: 12,
            groupsCount: 2,
            membersCount: 20,
            archivedCount: 1,
            webhooksCount: 2,
            pendingOutboxCount: 1,
          },
          {
            channelID: "ch_type_mm",
            name: "类型不符通道",
            type: "feishu",
            ownedByPrevious: true,
            enablement: "disabled",
            cleanableReason: "type_mismatch",
            defaultChecked: false,
            contactsCount: 0,
            groupsCount: 0,
            membersCount: 0,
            archivedCount: 0,
          },
        ],
      });
    }
    if (path === "/api/v1/remotes/{ref}/replace") {
      if (failReplaceConflictOnce) {
        failReplaceConflictOnce = false;
        throw new ApiError(409, "Peer identity changed since preview");
      }
      return ok({ ...idChangedRemote, id: "mo_new", enabled: true, outboundConnected: true });
    }
    return ok({});
  }) as never);

  const { router } = mountDetail("mo_old", "/admin/remotes/mo_old");

  fireEvent.click(await screen.findByRole("link", { name: copy.confirmAndReplaceDevice }));
  expect(await screen.findByRole("heading", { level: 1, name: copy.identityUnchangedTitle })).toBeTruthy();
  expect(screen.queryByRole("dialog")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: copy.reconnect }));
  await waitFor(() => expect(postSpy).toHaveBeenCalledWith("/api/v1/remotes/{ref}/connect", {
    params: { path: { ref: "mo_old" } },
    body: { direction: "both" },
  }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/remotes/mo_old"));

  previewStage = "auth_failed";
  fireEvent.click(await screen.findByRole("link", { name: copy.confirmAndReplaceDevice }));
  expect(await screen.findByText(copy.probeAuthFailedTitle)).toBeTruthy();
  expect(screen.getByRole("checkbox", { name: "鉴权失败未勾选通道" }).getAttribute("aria-checked")).toBe("false");
  fireEvent.change(screen.getByLabelText(copy.newKeyLabel), { target: { value: "sk-fresh-key" } });
  fireEvent.click(screen.getByRole("button", { name: copy.probeReprobeAction }));
  await waitFor(() => expect(screen.getByText(copy.probeUnreachableTitle)).toBeTruthy());
  expect(screen.getByRole("checkbox", { name: "离线旧通道" }).getAttribute("aria-checked")).toBe("false");

  fireEvent.click(screen.getByRole("button", { name: copy.probeRetryAction }));
  await waitFor(() => expect(screen.getByText(/原设备「WorkstationA」仍在线/)).toBeTruthy());
  const replaceRadio = screen.getByRole("radio", { name: new RegExp(copy.identityReplaceTitle) }) as HTMLButtonElement;
  expect(replaceRadio.disabled).toBe(true);
  expect(screen.getByRole("radio", { name: new RegExp(copy.identitySeparateTitle) }).getAttribute("aria-checked")).toBe("true");

  fireEvent.click(screen.getByRole("button", { name: copy.cancel }));
  const discardConfirm = await screen.findByRole("alertdialog");
  fireEvent.click(within(discardConfirm).getByRole("button", { name: "放弃并离开" }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/remotes/mo_old"));

  previewStage = "ok_ready";
  fireEvent.click(await screen.findByRole("link", { name: copy.confirmAndReplaceDevice }));
  expect(await screen.findByText(/将在新设备详情页生成待确认归属请求/)).toBeTruthy();
  expect(screen.getByText(copy.cleanableUndecidedBadge)).toBeTruthy();
  expect(screen.getByText(copy.cleanableDisabledBadge)).toBeTruthy();
  expect(screen.getByText(copy.identityMatchMismatch)).toBeTruthy();
  expect(screen.getByText(copy.identityMatchTypeMismatch)).toBeTruthy();
  expect(screen.getByRole("checkbox", { name: "账号不符通道" }).getAttribute("aria-checked")).toBe("false");
  expect(screen.getByRole("checkbox", { name: "类型不符通道" }).getAttribute("aria-checked")).toBe("false");
  expect(screen.getByText(/2 个外部推送、1 条待发送消息/)).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: copy.identityReplaceAction }));
  expect(await screen.findByText(copy.replaceConflictError)).toBeTruthy();
  expect(screen.getByRole("button", { name: copy.probeRefreshAction })).toBeTruthy();
});

it("M7: renders distinct restricted-key visibility notice vs admin empty-list notice when 0 channels are returned", async () => {
  const idChangedRemote: Schemas["http.RemoteResp"] = {
    ...baseRemote,
    id: "mo_old_m7",
    name: "WorkstationA",
    enabled: false,
    outboundConnected: false,
    inboundConnected: false,
    lastErrorCode: "link.identity_changed",
  };
  let keyRestricted = true;
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}") return ok(idChangedRemote);
    if (path === "/api/v1/remotes/{ref}/channels") return ok({ items: [] });
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    return ok({ items: [] });
  }) as never);
  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}/replace-preview") {
      return ok({
        previousMorningID: "mo_old_m7",
        previousMorningName: "WorkstationA",
        newMorningID: "mo_new_m7",
        newMorningName: "WorkstationA-New",
        url: "https://hub.example.com",
        keyValid: true,
        keyRestricted,
        probeStatus: "ok",
        matchedChannels: [],
        cleanableChannels: [
          {
            channelID: "ch_old_m7",
            name: "旧通道",
            type: "discord",
            ownedByPrevious: true,
            enablement: "enabled",
            cleanableReason: "unmatched",
            defaultChecked: false,
            contactsCount: 10,
            groupsCount: 1,
            membersCount: 12,
            archivedCount: 0,
          },
        ],
      });
    }
    return ok({});
  }) as never);

  const { router } = mountDetail("mo_old_m7", "/admin/remotes/mo_old_m7");

  fireEvent.click(await screen.findByRole("link", { name: copy.confirmAndReplaceDevice }));
  expect(await screen.findByText(copy.probeKeyRestrictedTitle)).toBeTruthy();
  expect(screen.getByText(copy.probeKeyRestrictedDesc)).toBeTruthy();
  expect(screen.getByText(copy.identityReplaceRestrictedEmptyHint)).toBeTruthy();
  expect(screen.queryByText(copy.probeKeyValidNotice)).toBeNull();
  expect(screen.getByRole("checkbox", { name: "旧通道" }).getAttribute("aria-checked")).toBe("false");

  fireEvent.click(screen.getByRole("button", { name: copy.cancel }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/remotes/mo_old_m7"));
  keyRestricted = false;
  fireEvent.click(await screen.findByRole("link", { name: copy.confirmAndReplaceDevice }));
  expect(await screen.findByText(copy.probeKeyValidNotice)).toBeTruthy();
  expect(screen.getByText(copy.identityReplaceEmptyHint)).toBeTruthy();
  expect(screen.queryByText(copy.probeKeyRestrictedTitle)).toBeNull();
});

it("R2-M5: restricted key with likelyReplacedBy keeps checkbox unchecked and direct confirm issues zero DELETEs", async () => {
  const idChangedRemote: Schemas["http.RemoteResp"] = {
    ...baseRemote,
    id: "mo_old_r2m5",
    name: "WorkstationA",
    enabled: false,
    outboundConnected: false,
    inboundConnected: false,
    lastErrorCode: "link.identity_changed",
  };
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}") return ok(idChangedRemote);
    if (path === "/api/v1/remotes/{ref}/channels") return ok({ items: [] });
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    return ok({ items: [] });
  }) as never);
  const postSpy = vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}/replace-preview") {
      return ok({
        previousMorningID: "mo_old_r2m5",
        previousMorningName: "WorkstationA",
        newMorningID: "mo_new_r2m5",
        newMorningName: "WorkstationA-New",
        url: "https://hub.example.com",
        keyValid: true,
        keyRestricted: true,
        probeStatus: "ok",
        matchedChannels: [],
        cleanableChannels: [
          {
            channelID: "ch_old_r2m5",
            name: "旧受限通道",
            type: "discord",
            selfID: "dc_r2_shared",
            ownedByPrevious: true,
            enablement: "enabled",
            cleanableReason: "unmatched",
            defaultChecked: false,
            contactsCount: 25,
            groupsCount: 3,
            membersCount: 40,
            archivedCount: 1,
            likelyReplacedBy: {
              channelID: "ch_new_r2m5",
              name: "新可见通道",
            },
          },
        ],
      });
    }
    if (path === "/api/v1/remotes/{ref}/replace") {
      return ok({ ...idChangedRemote, id: "mo_new_r2m5", enabled: true, outboundConnected: true });
    }
    return ok({});
  }) as never);
  const deleteSpy = vi.spyOn(client, "DELETE").mockResolvedValue(ok({}) as never);

  mountDetail("mo_old_r2m5", "/admin/remotes/mo_old_r2m5");

  fireEvent.click(await screen.findByRole("link", { name: copy.confirmAndReplaceDevice }));
  expect(await screen.findByText(copy.probeKeyRestrictedTitle)).toBeTruthy();
  expect(screen.getByText(copy.probeKeyRestrictedDesc)).toBeTruthy();
  expect(screen.getByText(/新可见通道/)).toBeTruthy();
  expect(screen.getByRole("checkbox", { name: "旧受限通道" }).getAttribute("aria-checked")).toBe("false");

  fireEvent.click(screen.getByRole("button", { name: copy.identityReplaceAction }));
  await waitFor(() => expect(postSpy).toHaveBeenCalledWith("/api/v1/remotes/{ref}/replace", expect.anything()));
  expect(deleteSpy).not.toHaveBeenCalled();
});

it("M5: triggers dirty leave guard in identity replace preview after toggling cleanable channels or switching replace mode", async () => {
  const idChangedRemote: Schemas["http.RemoteResp"] = {
    ...baseRemote,
    id: "mo_old_m5",
    name: "WorkstationM5",
    enabled: false,
    outboundConnected: false,
    inboundConnected: false,
    lastErrorCode: "link.identity_changed",
  };
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}") return ok(idChangedRemote);
    if (path === "/api/v1/remotes/{ref}/channels") return ok({ items: [] });
    if (path === "/api/v1/channel-claims") return ok({ items: [] });
    return ok({ items: [] });
  }) as never);
  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/remotes/{ref}/replace-preview") {
      return ok({
        previousMorningID: "mo_old_m5",
        previousMorningName: "WorkstationM5",
        newMorningID: "mo_new_m5",
        newMorningName: "WorkstationM5-New",
        url: "https://hub.example.com",
        keyValid: true,
        keyRestricted: false,
        probeStatus: "ok",
        matchedChannels: [],
        cleanableChannels: [
          {
            channelID: "ch_old_m5",
            name: "旧清理通道",
            type: "discord",
            ownedByPrevious: true,
            enablement: "enabled",
            cleanableReason: "unmatched",
            defaultChecked: true,
            contactsCount: 5,
            groupsCount: 1,
            membersCount: 10,
            archivedCount: 0,
          },
        ],
      });
    }
    return ok({});
  }) as never);

  const { router } = mountDetail("mo_old_m5", "/admin/remotes/mo_old_m5/connect?mode=replace");

  const checkbox = await screen.findByRole("checkbox", { name: "旧清理通道" });
  expect(checkbox.getAttribute("aria-checked")).toBe("true");
  fireEvent.click(checkbox);
  expect(checkbox.getAttribute("aria-checked")).toBe("false");

  fireEvent.click(screen.getByRole("button", { name: copy.cancel }));
  const confirm1 = await screen.findByRole("alertdialog");
  expect(within(confirm1).getByText(copy.discardTitle)).toBeTruthy();
  fireEvent.click(within(confirm1).getByRole("button", { name: "取消" }));
  expect(router.state.location.pathname).toBe("/admin/remotes/mo_old_m5/connect");

  fireEvent.click(checkbox);
  const separateRadio = screen.getByRole("radio", { name: new RegExp(copy.identitySeparateTitle) });
  fireEvent.click(separateRadio);
  expect(separateRadio.getAttribute("aria-checked")).toBe("true");

  fireEvent.click(screen.getByRole("button", { name: copy.cancel }));
  const confirm2 = await screen.findByRole("alertdialog");
  fireEvent.click(within(confirm2).getByRole("button", { name: "放弃并离开" }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/remotes/mo_old_m5"));
});
