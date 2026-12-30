// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ChannelWorkspace } from "@/components/channel/channel-workspace";
import { ApiError, client, type Channel } from "@/lib/api";
import { readChannels, useSidebarChannels } from "@/lib/channels";
import { events } from "@/lib/events";
import { channelsText } from "@/locales/channels";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import ChannelInfoPage from "./channel-info";

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = ((media: string) => ({
    matches: true,
    media,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as never;
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;

let query: QueryClient;

beforeEach(() => {
  chooseLocale("zh-Hans");
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
});

afterEach(() => {
  cleanup();
  query?.clear();
  vi.restoreAllMocks();
});

function mountInfo(channelID: string) {
  query = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute();
  const info = createRoute({
    getParentRoute: () => root,
    path: "/channels/$channelID/info",
    component: ChannelInfoPage,
  });
  const channelsList = createRoute({
    getParentRoute: () => root,
    path: "/channels",
    component: () => <div data-testid="channels-list" />,
  });
  const channel = createRoute({
    getParentRoute: () => root,
    path: "/channels/$channelID",
    component: () => <div data-testid="channel-home" />,
  });
  const remoteDetail = createRoute({
    getParentRoute: () => root,
    path: "/admin/remotes/$remoteID",
    component: () => <div data-testid="remote-detail" />,
  });
  const entities = createRoute({
    getParentRoute: () => root,
    path: "/entities",
    component: () => <div data-testid="entities-page" />,
  });
  const apiKeys = createRoute({
    getParentRoute: () => root,
    path: "/admin/apikeys",
    component: () => <div data-testid="apikeys-page" />,
  });
  const router = createRouter({
    routeTree: root.addChildren([channelsList, info, channel, remoteDetail, entities, apiKeys]),
    history: createMemoryHistory({ initialEntries: [`/channels/${channelID}/info`] }),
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

describe("ChannelInfoPage Wave 2B", () => {
  it("renders remote channel info with multi-hop source, directory sync counts, resync trigger, and disable/purge lifecycle", async () => {
    const remoteChannel: Channel = {
      id: "ch_a3k9",
      morningID: "mo_owner",
      morningName: "客服-01",
      remote: true,
      type: "discord",
      name: "工作Discord",
      online: true,
      effectivePermission: "read_write",
      hasOwnerBackup: true,
      historyReadable: true,
      source: {
        ownerMorningID: "mo_owner",
        ownerMorningName: "客服-01",
        viaMorningID: "mo_hub",
        viaMorningName: "Team Hub",
        hops: 2,
        connectionState: "connected",
        historyReadable: true,
      },
      directoryState: {
        status: "synced",
        contactsCount: 1872,
        groupsCount: 143,
        membersCount: 16925,
        lastSyncedAt: "2026-12-24T10:00:00Z",
      },
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}") return ok(remoteChannel);
      if (path === "/api/v1/channels/{channelID}/directory") return ok(remoteChannel.directoryState);
      if (path === "/api/v1/remotes/{ref}/channels") {
        return ok({
          items: [
            {
              channelID: "ch_a3k9",
              name: "工作Discord",
              type: "discord",
              enablementState: "enabled",
              otherPeers: ["AlexMBP"],
              directoryState: remoteChannel.directoryState,
            },
          ],
        });
      }
      return ok({ items: [] });
    }) as never);

    const postSpy = vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}/directory/sync") {
        return ok({ status: "syncing", receivedCount: 6420, contactsCount: 1872, groupsCount: 143, membersCount: 16925, lastSyncedAt: "2026-12-24T10:00:00Z" });
      }
      return ok({});
    }) as never);

    const patchSpy = vi.spyOn(client, "PATCH").mockResolvedValue(ok({ items: [] }) as never);
    const deleteSpy = vi.spyOn(client, "DELETE").mockResolvedValue(ok({}) as never);

    mountInfo("ch_a3k9");

    expect(await screen.findByText("ch_a3k9")).toBeTruthy();
    expect(screen.getByText(formatMessage(channelsText.ownerDevice, { owner: "客服-01" }))).toBeTruthy();
    expect(screen.getAllByText(/经由 Team Hub/).length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText("1,872")).toBeTruthy();
    expect(screen.getByText("143")).toBeTruthy();
    expect(screen.getByText("16,925")).toBeTruthy();
    expect(await screen.findByText(channelsText.disableMultiPathHint)).toBeTruthy();
    expect(screen.getByRole("link", { name: new RegExp(channelsText.viewPeopleAndGroups) }).getAttribute("href")).toContain("channelID=ch_a3k9");

    fireEvent.click(screen.getByRole("button", { name: channelsText.resyncDirectory }));
    await waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith("/api/v1/channels/{channelID}/directory/sync", {
        params: { path: { channelID: "ch_a3k9" } },
      }),
    );
    expect(await screen.findByText(/已收到 6,420 条/)).toBeTruthy();
    expect(screen.queryByText(/%/)).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: channelsText.disableChannelAction }));
    await waitFor(() =>
      expect(patchSpy).toHaveBeenCalledWith("/api/v1/remotes/{ref}/channels", {
        params: { path: { ref: "mo_hub" } },
        body: { updates: [{ channelID: "ch_a3k9", state: "disabled", purgeCache: false }] },
      }),
    );
    expect(await screen.findByText(channelsText.disabledBannerTitle)).toBeTruthy();
    expect(screen.getAllByText(/18,940/).length).toBeGreaterThanOrEqual(1);

    fireEvent.click(screen.getByRole("button", { name: channelsText.purgeCacheAction }));
    await waitFor(() =>
      expect(deleteSpy).toHaveBeenCalledWith("/api/v1/channels/{channelID}/directory/cache", {
        params: { path: { channelID: "ch_a3k9" } },
      }),
    );
    expect(await screen.findByText(/已清理 18,940 条缓存/)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: channelsText.reEnable }));
    await waitFor(() =>
      expect(patchSpy).toHaveBeenCalledWith("/api/v1/remotes/{ref}/channels", {
        params: { path: { ref: "mo_hub" } },
        body: { updates: [{ channelID: "ch_a3k9", state: "enabled" }] },
      }),
    );
  });

  it("distinguishes offline history readability across channel_offline+backup, owner_offline, and disconnected", async () => {
    const scenarios: Array<{ state: "channel_offline" | "owner_offline" | "disconnected"; backup: boolean; expected: string }> = [
      {
        state: "channel_offline",
        backup: true,
        expected: formatMessage(channelsText.messagesOfflineOwnerBackup, { device: "AlexMBP" }),
      },
      {
        state: "owner_offline",
        backup: true,
        expected: channelsText.messagesOwnerOfflineUnavailable,
      },
      {
        state: "disconnected",
        backup: true,
        expected: channelsText.messagesDisconnectedUnavailable,
      },
    ];

    for (const sc of scenarios) {
      cleanup();
      vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
        if (path === "/api/v1/channels/{channelID}") {
          return ok({
            id: "ch_off1",
            morningID: "mo_mbp",
            morningName: "AlexMBP",
            remote: true,
            type: "discord",
            name: "客服二号",
            online: false,
            hasOwnerBackup: sc.backup,
            historyReadable: sc.state === "channel_offline" && sc.backup,
            source: {
              ownerMorningID: "mo_mbp",
              ownerMorningName: "AlexMBP",
              viaMorningID: "mo_mbp",
              viaMorningName: "AlexMBP",
              hops: 1,
              connectionState: sc.state,
              historyReadable: sc.state === "channel_offline" && sc.backup,
            },
          });
        }
        return ok({ items: [] });
      }) as never);

      mountInfo("ch_off1");
      expect(await screen.findByText(sc.expected)).toBeTruthy();
      query.clear();
    }
  });

  it("M5: resolves 404 disabled channel and transitions back to live ChannelInfo after re-enabling", async () => {
    let reEnabled = false;
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}") {
        if (!reEnabled) {
          throw new ApiError(404, "Not found");
        }
        return ok({
          id: "ch_dis9",
          morningID: "mo_studio",
          morningName: "Mac Studio",
          remote: true,
          type: "discord",
          name: "工作Discord",
          online: true,
          effectivePermission: "read_only",
          source: {
            ownerMorningID: "mo_studio",
            ownerMorningName: "Mac Studio",
            viaMorningID: "mo_studio",
            viaMorningName: "Mac Studio",
            hops: 1,
            connectionState: "connected",
            historyReadable: true,
          },
          directoryState: { status: "idle", contactsCount: 0, groupsCount: 0, membersCount: 0 },
        });
      }
      if (path === "/api/v1/channels/{channelID}/directory") {
        return ok({ status: "idle", contactsCount: 0, groupsCount: 0, membersCount: 0 });
      }
      if (path === "/api/v1/remotes") {
        return ok({ items: [{ id: "mo_studio", name: "Mac Studio", local: false }] });
      }
      if (path === "/api/v1/remotes/{ref}/channels") {
        return ok({
          items: [
            {
              channelID: "ch_dis9",
              name: "工作Discord",
              type: "discord",
              enablementState: reEnabled ? "enabled" : "disabled",
              directoryState: { status: "synced", contactsCount: 100, groupsCount: 10, membersCount: 90 },
            },
          ],
        });
      }
      return ok({ items: [] });
    }) as never);
    const patchSpy = vi.spyOn(client, "PATCH").mockImplementation((async () => {
      reEnabled = true;
      return ok({ items: [] });
    }) as never);

    mountInfo("ch_dis9");
    expect(await screen.findByText(channelsText.disabledBannerTitle)).toBeTruthy();
    expect(screen.getByText("ch_dis9")).toBeTruthy();
    expect(screen.getByText(channelsText.notEnabledBadge)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: channelsText.reEnable }));
    await waitFor(() => expect(patchSpy).toHaveBeenCalled());
    expect(await screen.findByText(channelsText.directoryNotSyncedStatus)).toBeTruthy();
    expect(screen.queryByText(channelsText.disabledBannerTitle)).toBeNull();
    expect(screen.queryByRole("button", { name: channelsText.purgeCacheAction })).toBeNull();
  });

  it("M11: shows waiting-channel directory text without masking backup-readable history when channel is offline on an online owner", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}") {
        return ok({
          id: "ch_bak2",
          morningID: "mo_hub",
          morningName: "Team Hub",
          remote: true,
          type: "discord",
          name: "离线备份通道",
          online: false,
          source: {
            originMorningID: "mo_hub",
            originMorningName: "Team Hub",
            viaPeerID: "mo_hub",
            viaPeerName: "Team Hub",
            hops: 1,
            permission: "read_only",
            hasOwnerBackup: true,
            connectionState: "channel_offline",
            historyReadable: true,
          },
          directoryState: { status: "waiting_owner", contactsCount: 0, groupsCount: 0, membersCount: 0 },
        });
      }
      if (path === "/api/v1/channels/{channelID}/directory") {
        return ok({ state: { status: "waiting_owner", contactsCount: 0, groupsCount: 0, membersCount: 0 } });
      }
      return ok({ items: [] });
    }) as never);

    mountInfo("ch_bak2");
    expect(await screen.findByText(channelsText.directoryWaitingChannel)).toBeTruthy();
    expect(screen.queryByText(channelsText.directoryWaitingOwner)).toBeNull();
    expect(screen.getByText(/可查看 Team Hub 备份的历史消息/)).toBeTruthy();
  });

  it("renders local channel info with short ID restore hint, who-can-use access entries, and reassign-id action", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}") {
        return ok({
          id: "ch_t6pn4",
          morningID: "mo_local",
          morningName: "Windows-PC",
          remote: false,
          type: "discord",
          name: "家庭Discord",
          selfID: "uid_5d20aa",
          online: true,
          messageBackupEnabled: true,
        });
      }
      if (path === "/api/v1/channels/{channelID}/access") {
        return ok({
          items: [
            { kind: "remote_device", id: "mo_mbp", name: "AlexMBP", keyName: "AlexMBP", permission: "read_write" },
            { kind: "remote_device", id: "mo_hub", name: "Team Hub", via: "outbound_share", permission: "read_only" },
            { kind: "api_key", id: "key_rpt", name: "报表脚本", permission: "read_only" },
          ],
        });
      }
      return ok({ items: [], online: true });
    }) as never);

    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(
      ok({
        id: "ch_t6pn4z",
        morningID: "mo_local",
        morningName: "Windows-PC",
        remote: false,
        type: "discord",
        name: "家庭Discord",
        online: false,
      }) as never,
    );

    mountInfo("ch_t6pn4");
    expect((await screen.findAllByText("ch_t6pn4")).length).toBeGreaterThanOrEqual(1);
    expect(await screen.findByText("AlexMBP")).toBeTruthy();
    expect(screen.getByText(channelsText.viaOutboundShare)).toBeTruthy();
    expect(screen.queryByText("outbound_share")).toBeNull();
    expect(screen.getByText("报表脚本")).toBeTruthy();

    fireEvent.click(screen.getByText(channelsText.techInfoSummaryTitle));
    expect(await screen.findByText(channelsText.restoreIdHint)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: channelsText.reassignIDAction }));
    const confirmBtns = await screen.findAllByRole("button", { name: channelsText.reassignIDAction });
    fireEvent.click(confirmBtns[confirmBtns.length - 1]!);
    await waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith("/api/v1/channels/{channelID}/reassign-id", {
        params: { path: { channelID: "ch_t6pn4" } },
      }),
    );
  });

  it("F3: labels non-admin all-channels read-only keys as all channels without admin label, and admin keys as admin", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}") {
        return ok({
          id: "ch_f3",
          morningID: "mo_local",
          morningName: "Mac-Source",
          remote: false,
          type: "discord",
          name: "研发Discord",
          online: true,
        });
      }
      if (path === "/api/v1/channels/{channelID}/access") {
        return ok({
          items: [
            { kind: "api_key", id: "key_all_ro", name: "只读同步 Key", admin: false, allChannels: true, permission: "read_only" },
            { kind: "api_key", id: "key_admin", name: "主控管理员 Key", admin: true, allChannels: true, permission: "read_write" },
          ],
        });
      }
      return ok({ items: [], online: true });
    }) as never);

    mountInfo("ch_f3");
    const accessList = await waitFor(() => {
      const el = document.querySelector("[data-channel-access-list]");
      expect(el).toBeTruthy();
      return el as HTMLElement;
    });
    const readOnlyRow = within(accessList).getByText("只读同步 Key").closest("div.flex.flex-wrap") as HTMLElement;
    expect(within(readOnlyRow).getByText(channelsText.allChannelsAccess)).toBeTruthy();
    expect(within(readOnlyRow).queryByText(channelsText.adminAccess)).toBeNull();

    const adminRow = within(accessList).getByText("主控管理员 Key").closest("div.flex.flex-wrap") as HTMLElement;
    expect(within(adminRow).getByText(channelsText.adminAccess)).toBeTruthy();
    expect(within(adminRow).queryByText(channelsText.allChannelsAccess)).toBeNull();
  });

  it("Case 9 (channel delete zero-404): deletes detached channel with ChannelWorkspace + ChannelInfo + useChannelsLive active, emitting zero 404 GETs and skipping disabledLookupQuery", async () => {
    const detachedChannel: Channel = {
      id: "ch_det1",
      morningID: "mo_old",
      morningName: "WorkstationA",
      remote: true,
      type: "discord",
      name: "旧通道",
      alias: "客户主群",
      online: false,
      source: {
        ownerMorningID: "mo_old",
        ownerMorningName: "WorkstationA",
        viaMorningID: "",
        hops: 1,
        connectionState: "disconnected",
        detachedReason: "source_removed",
      },
      directoryState: {
        status: "synced",
        contactsCount: 350,
        groupsCount: 12,
        membersCount: 900,
      },
    };

    let deleteStarted = false;
    let resolveDelete: (() => void) | undefined;
    let getsToDeletedChannelAfterStart = 0;
    let remotesLookupCalls = 0;
    const listeners = new Set<(event: { id: string; type: string; source: string; time: string; data: unknown }) => void>();
    vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      listeners.add(fn as never);
      return () => {
        listeners.delete(fn as never);
      };
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: { channelID?: string; ref?: string } } }) => {
      if (path === "/api/v1/channels/{channelID}" || path === "/api/v1/channels/{channelID}/directory" || path === "/api/v1/channels/{channelID}/tools") {
        if (opts?.params?.path?.channelID === "ch_det1" && deleteStarted) {
          getsToDeletedChannelAfterStart += 1;
          throw new ApiError(404, "Not found");
        }
        if (path === "/api/v1/channels/{channelID}") return ok(detachedChannel);
        if (path === "/api/v1/channels/{channelID}/directory") return ok(detachedChannel.directoryState);
        return ok({ items: [] });
      }
      if (path === "/api/v1/remotes" || path === "/api/v1/remotes/{ref}/channels") {
        remotesLookupCalls += 1;
        throw new ApiError(404, "Old remote gone");
      }
      if (path === "/api/v1/channels/{channelID}/delete-preview") {
        return ok({
          online: false,
          remote: true,
          localAgent: false,
          localAgentEnabled: false,
          detachedReason: "source_removed",
          hasActiveRemoteOffer: false,
          hasBackup: false,
          contactsCount: 350,
          groupsCount: 12,
          identitiesCount: 362,
          impact: { automations: 0, webhooks: 0, pendingOutbox: 0 },
        });
      }
      if (path === "/api/v1/channels") return ok({ items: deleteStarted ? [] : [detachedChannel], pagination: {} });
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "DELETE").mockImplementation((async (path: string, opts?: { params?: { path?: { channelID?: string }; query?: { requireDetached?: boolean } } }) => {
      if (path === "/api/v1/channels/{channelID}") {
        expect(opts?.params?.path?.channelID).toBe("ch_det1");
        expect(opts?.params?.query?.requireDetached).toBe(true);
        deleteStarted = true;
        await new Promise<void>((resolve) => {
          resolveDelete = resolve;
        });
        return ok({ deleted: true });
      }
      return ok({});
    }) as never);

    query = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
    query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
    const root = createRootRoute();
    const ws = createRoute({
      getParentRoute: () => root,
      id: "ws",
      component: ChannelWorkspace,
    });
    const info = createRoute({
      getParentRoute: () => ws,
      path: "/channels/$channelID/info",
      component: ChannelInfoPage,
    });
    const channelsRoute = createRoute({
      getParentRoute: () => root,
      path: "/channels",
      component: () => <div data-testid="channels-list-page">CHANNELS_LIST</div>,
    });
    const router = createRouter({
      routeTree: root.addChildren([ws.addChildren([info]), channelsRoute]),
      history: createMemoryHistory({ initialEntries: ["/channels/ch_det1/info"] }),
    });

    render(
      <QueryClientProvider client={query}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText(channelsText.detachedSourceRemovedDesc)).toBeTruthy();
    expect(screen.queryByRole("link", { name: new RegExp(channelsText.viewDevice) })).toBeNull();
    expect(screen.queryByText(channelsText.disableSectionTitle)).toBeNull();
    expect(remotesLookupCalls).toBe(0);

    fireEvent.click(screen.getByRole("button", { name: channelsText.deleteChannelAction }));
    const confirm = within(await screen.findByRole("dialog"));
    expect(await confirm.findByText(channelsText.removeDetachedHasLocalAliasNote)).toBeTruthy();
    expect(confirm.getAllByText(/362/).length).toBeGreaterThanOrEqual(1);
    fireEvent.click(confirm.getByRole("button", { name: channelsText.deleteConfirmButton }));

    await waitFor(() => expect(deleteStarted).toBe(true));

    const liveEvents = [
      { id: "c1", type: "channel.updated", source: "/channels/ch_det1", time: "2026-12-25T00:00:00Z", data: { channelID: "ch_det1" } },
      { id: "c2", type: "channel.status", source: "/channels/ch_det1", time: "2026-12-25T00:00:00Z", data: { online: false } },
      { id: "c3", type: "remote.updated", source: "", time: "2026-12-25T00:00:00Z", data: { reason: "channel_removed" } },
    ];
    for (const evt of liveEvents) {
      listeners.forEach((fn) => fn(evt));
    }
    await Promise.resolve();
    expect(getsToDeletedChannelAfterStart).toBe(0);

    resolveDelete?.();
    await waitFor(() => expect(router.state.location.pathname).toBe("/channels"));
    expect(await screen.findByTestId("channels-list-page")).toBeTruthy();

    for (const evt of liveEvents) {
      listeners.forEach((fn) => fn(evt));
    }
    await Promise.resolve();
    expect(getsToDeletedChannelAfterStart).toBe(0);
    expect(remotesLookupCalls).toBe(0);
  });

  it("handles withdrawn detached channel on ChannelInfo including 409 recovered gracefully", async () => {
    const withdrawnChannel: Channel = {
      id: "ch_wd1",
      morningID: "mo_hub",
      morningName: "Team Hub",
      remote: true,
      type: "feishu",
      name: "已撤回飞书",
      online: false,
      source: {
        ownerMorningID: "mo_hub",
        ownerMorningName: "Team Hub",
        viaMorningID: "",
        hops: 1,
        connectionState: "disconnected",
        detachedReason: "withdrawn",
      },
      directoryState: { status: "synced", contactsCount: 10, groupsCount: 1, membersCount: 20 },
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}") return ok(withdrawnChannel);
      if (path === "/api/v1/channels/{channelID}/directory") return ok(withdrawnChannel.directoryState);
      if (path === "/api/v1/channels/{channelID}/delete-preview") {
        return ok({
          online: false,
          remote: true,
          localAgent: false,
          localAgentEnabled: false,
          detachedReason: "withdrawn",
          hasActiveRemoteOffer: false,
          hasBackup: false,
          contactsCount: 10,
          groupsCount: 1,
          identitiesCount: 11,
          impact: { automations: 0, webhooks: 0, pendingOutbox: 0 },
        });
      }
      return ok({ items: [] });
    }) as never);

    const delSpy = vi.spyOn(client, "DELETE").mockRejectedValueOnce(new ApiError(409, "Channel is no longer detached"));

    const { router } = mountInfo("ch_wd1");
    expect(await screen.findByText(channelsText.detachedWithdrawnDesc)).toBeTruthy();
    expect(screen.queryByRole("link", { name: new RegExp(channelsText.viewDevice) })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: channelsText.deleteChannelAction }));
    const confirm = within(await screen.findByRole("dialog"));
    const submitBtn = await confirm.findByRole("button", { name: channelsText.deleteConfirmButton });
    await waitFor(() => expect((submitBtn as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(submitBtn);

    await waitFor(() => expect(delSpy).toHaveBeenCalledWith("/api/v1/channels/{channelID}", {
      params: { path: { channelID: "ch_wd1" }, query: { requireDetached: true } },
    }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(router.state.location.pathname).toBe("/channels/ch_wd1/info");
  });

  it("M4 (cross-tab channel.removed): separate observer QueryClient stops polling immediately with 0 404s and 0 remotes lookups over >6s", async () => {
    const observedChannel: Channel = {
      id: "ch_obs1",
      morningID: "mo_old",
      morningName: "WorkstationA",
      remote: true,
      type: "discord",
      name: "跨标签旧通道",
      online: false,
      source: {
        ownerMorningID: "mo_old",
        ownerMorningName: "WorkstationA",
        viaMorningID: "",
        hops: 1,
        connectionState: "disconnected",
        detachedReason: "source_removed",
      },
      directoryState: { status: "synced", contactsCount: 40, groupsCount: 2, membersCount: 100 },
    };

    let deletedOnServer = false;
    let getsToDeletedAfterEvent = 0;
    let remotesLookupCalls = 0;
    const listeners = new Set<(event: { id: string; type: string; source: string; time: string; data: unknown }) => void>();
    vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      listeners.add(fn as never);
      return () => {
        listeners.delete(fn as never);
      };
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: { channelID?: string } } }) => {
      if (path === "/api/v1/channels/{channelID}" || path === "/api/v1/channels/{channelID}/directory" || path === "/api/v1/channels/{channelID}/tools") {
        if (opts?.params?.path?.channelID === "ch_obs1" && deletedOnServer) {
          getsToDeletedAfterEvent += 1;
          throw new ApiError(404, "Not found");
        }
        if (path === "/api/v1/channels/{channelID}") return ok(observedChannel);
        if (path === "/api/v1/channels/{channelID}/directory") return ok(observedChannel.directoryState);
        return ok({ items: [] });
      }
      if (path === "/api/v1/remotes" || path === "/api/v1/remotes/{ref}/channels") {
        remotesLookupCalls += 1;
        return ok({ items: [] });
      }
      if (path === "/api/v1/channels") return ok({ items: deletedOnServer ? [] : [observedChannel], pagination: {} });
      return ok({ items: [] });
    }) as never);

    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const observerQuery = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
      query = observerQuery;
      observerQuery.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });

      const root = createRootRoute();
      const ws = createRoute({ getParentRoute: () => root, id: "ws-obs", component: ChannelWorkspace });
      const info = createRoute({ getParentRoute: () => ws, path: "/channels/$channelID/info", component: ChannelInfoPage });
      const channelsRoute = createRoute({
        getParentRoute: () => root,
        path: "/channels",
        component: () => <div data-testid="channels-list-obs">CHANNELS_LIST</div>,
      });
      const router = createRouter({
        routeTree: root.addChildren([ws.addChildren([info]), channelsRoute]),
        history: createMemoryHistory({ initialEntries: ["/channels/ch_obs1/info"] }),
      });

      render(
        <QueryClientProvider client={observerQuery}>
          <RouterProvider router={router} />
        </QueryClientProvider>,
      );

      expect(await screen.findByText(channelsText.detachedSourceRemovedDesc)).toBeTruthy();

      deletedOnServer = true;
      const removedEvt = {
        id: "evt_rem_1",
        type: "channel.removed",
        source: "/channels/ch_obs1",
        time: "2026-12-25T10:00:00Z",
        data: { channelID: "ch_obs1" },
      };
      listeners.forEach((fn) => fn(removedEvt));

      await waitFor(() => expect(router.state.location.pathname).toBe("/channels"));
      expect(await screen.findByTestId("channels-list-obs")).toBeTruthy();

      await vi.advanceTimersByTimeAsync(6500);
      expect(getsToDeletedAfterEvent).toBe(0);
      expect(remotesLookupCalls).toBe(0);
    } finally {
      vi.useRealTimers();
    }
  });

  it("M5 (re-admission after delete): releases deleted guard when fresh channels list returns same channelID, then loads detail (200) cleanly", async () => {
    const withdrawnCh: Channel = {
      id: "ch_readmit1",
      morningID: "mo_peer",
      morningName: "Peer-1",
      remote: true,
      type: "discord",
      name: "旧撤回通道",
      online: false,
      source: {
        ownerMorningID: "mo_peer",
        ownerMorningName: "Peer-1",
        viaMorningID: "",
        hops: 1,
        connectionState: "disconnected",
        detachedReason: "withdrawn",
      },
      directoryState: { status: "synced", contactsCount: 5, groupsCount: 1, membersCount: 10 },
    };
    const readmittedCh: Channel = {
      ...withdrawnCh,
      name: "已重新接纳通道",
      online: true,
      source: {
        ownerMorningID: "mo_peer",
        ownerMorningName: "Peer-1",
        viaMorningID: "mo_peer",
        viaMorningName: "Peer-1",
        hops: 1,
        connectionState: "connected",
      },
    };

    let stage: "withdrawn" | "deleted" | "readmitted" = "withdrawn";
    let detailGetsDuringDeleted = 0;
    let detailGetsAfterReadmit = 0;

    vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: { channelID?: string } } }) => {
      if (path === "/api/v1/channels/{channelID}" && opts?.params?.path?.channelID === "ch_readmit1") {
        if (stage === "deleted") {
          detailGetsDuringDeleted += 1;
          throw new ApiError(404, "Not found");
        }
        if (stage === "readmitted") {
          detailGetsAfterReadmit += 1;
          return ok(readmittedCh);
        }
        return ok(withdrawnCh);
      }
      if (path === "/api/v1/channels/{channelID}/directory") {
        return ok(withdrawnCh.directoryState);
      }
      if (path === "/api/v1/channels/{channelID}/delete-preview") {
        return ok({
          online: false,
          remote: true,
          localAgent: false,
          localAgentEnabled: false,
          detachedReason: "withdrawn",
          hasActiveRemoteOffer: false,
          hasBackup: false,
          contactsCount: 5,
          groupsCount: 1,
          identitiesCount: 6,
          impact: { automations: 0, webhooks: 0, pendingOutbox: 0 },
        });
      }
      if (path === "/api/v1/channels") {
        if (stage === "deleted") return ok({ items: [], pagination: {} });
        if (stage === "readmitted") return ok({ items: [readmittedCh], pagination: {} });
        return ok({ items: [withdrawnCh], pagination: {} });
      }
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "DELETE").mockImplementation((async () => {
      stage = "deleted";
      return ok({ deleted: true });
    }) as never);

    query = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
    query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });

    const root = createRootRoute();
    const ws = createRoute({ getParentRoute: () => root, id: "ws-ra", component: ChannelWorkspace });
    const info = createRoute({ getParentRoute: () => ws, path: "/channels/$channelID/info", component: ChannelInfoPage });
    const channelsRoute = createRoute({
      getParentRoute: () => root,
      path: "/channels",
      component: () => <div data-testid="channels-list-ra">CHANNELS_LIST</div>,
    });
    const router = createRouter({
      routeTree: root.addChildren([ws.addChildren([info]), channelsRoute]),
      history: createMemoryHistory({ initialEntries: ["/channels/ch_readmit1/info"] }),
    });

    render(
      <QueryClientProvider client={query}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText(channelsText.detachedWithdrawnDesc)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: channelsText.deleteChannelAction }));
    const confirm = within(await screen.findByRole("dialog"));
    const submitBtn = await confirm.findByRole("button", { name: channelsText.deleteConfirmButton });
    await waitFor(() => expect((submitBtn as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(submitBtn);
    await waitFor(() => expect(router.state.location.pathname).toBe("/channels"));
    expect(detailGetsDuringDeleted).toBe(0);

    stage = "readmitted";
    const freshList = await readChannels(query);
    expect(freshList.map((c) => c.id)).toEqual(["ch_readmit1"]);

    await router.navigate({ to: "/channels/$channelID/info", params: { channelID: "ch_readmit1" } });
    expect(await screen.findByText("ch_readmit1")).toBeTruthy();
    expect(screen.getByText(channelsText.disableSectionTitle)).toBeTruthy();
    expect(detailGetsAfterReadmit).toBeGreaterThan(0);
    expect(detailGetsDuringDeleted).toBe(0);
  });

  it("M3 (ChannelInfoPage): renders disabled badge on detached disabled channel and hides edit-names form", async () => {
    const detachedDisabled: Channel = {
      id: "ch_dis_det",
      morningID: "mo_old",
      morningName: "WorkstationA",
      remote: true,
      type: "discord",
      name: "停用脱离通道",
      online: false,
      enablement: "disabled",
      source: {
        ownerMorningID: "mo_old",
        ownerMorningName: "WorkstationA",
        viaMorningID: "",
        hops: 1,
        connectionState: "disconnected",
        detachedReason: "source_removed",
      },
      directoryState: { status: "synced", contactsCount: 15, groupsCount: 2, membersCount: 30 },
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}") return ok(detachedDisabled);
      if (path === "/api/v1/channels/{channelID}/directory") return ok(detachedDisabled.directoryState);
      return ok({ items: [] });
    }) as never);

    mountInfo("ch_dis_det");
    expect(await screen.findByText(channelsText.detachedSourceRemovedDesc)).toBeTruthy();
    expect(screen.getByText(channelsText.disabled)).toBeTruthy();
    expect(screen.getByRole("button", { name: channelsText.deleteChannelAction })).toBeTruthy();
    expect(screen.queryByText(channelsText.basicInfoSection)).toBeNull();
  });

  it("R2-M2 (multi-channel removal): receiving channel.removed(X) then channel.removed(Y) while viewing Y emits 0 GETs to Y detail/directory and 0 remotes lookups", async () => {
    const channelY: Channel = {
      id: "ch_obs_y",
      morningID: "mo_old",
      morningName: "WorkstationA",
      remote: true,
      type: "discord",
      name: "通道 Y",
      online: false,
      source: {
        ownerMorningID: "mo_old",
        ownerMorningName: "WorkstationA",
        viaMorningID: "",
        hops: 1,
        connectionState: "disconnected",
        detachedReason: "source_removed",
      },
      directoryState: { status: "synced", contactsCount: 12, groupsCount: 2, membersCount: 30 },
    };

    let deletedOnServer = false;
    let detailGetsYAfterDelete = 0;
    let directoryGetsYAfterDelete = 0;
    let toolsGetsYAfterDelete = 0;
    let remotesLookupCalls = 0;
    const listeners = new Set<(event: { id: string; type: string; source: string; time: string; data: unknown }) => void>();
    vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      listeners.add(fn as never);
      return () => {
        listeners.delete(fn as never);
      };
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: { channelID?: string } } }) => {
      const targetID = opts?.params?.path?.channelID;
      if (targetID === "ch_obs_y" && deletedOnServer) {
        if (path === "/api/v1/channels/{channelID}") detailGetsYAfterDelete += 1;
        if (path === "/api/v1/channels/{channelID}/directory") directoryGetsYAfterDelete += 1;
        if (path === "/api/v1/channels/{channelID}/tools") toolsGetsYAfterDelete += 1;
        throw new ApiError(404, "Not found");
      }
      if (path === "/api/v1/channels/{channelID}") return ok(channelY);
      if (path === "/api/v1/channels/{channelID}/directory") return ok(channelY.directoryState);
      if (path === "/api/v1/remotes" || path === "/api/v1/remotes/{ref}/channels") {
        remotesLookupCalls += 1;
        return ok({ items: [] });
      }
      if (path === "/api/v1/channels") return ok({ items: deletedOnServer ? [] : [channelY], pagination: {} });
      return ok({ items: [] });
    }) as never);

    function SidebarObserver() {
      useSidebarChannels();
      return null;
    }

    query = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
    query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });

    const root = createRootRoute();
    const ws = createRoute({ getParentRoute: () => root, id: "ws-m2", component: ChannelWorkspace });
    const info = createRoute({ getParentRoute: () => ws, path: "/channels/$channelID/info", component: ChannelInfoPage });
    const channelsRoute = createRoute({
      getParentRoute: () => root,
      path: "/channels",
      component: () => <div data-testid="channels-list-m2">CHANNELS_LIST</div>,
    });
    const router = createRouter({
      routeTree: root.addChildren([ws.addChildren([info]), channelsRoute]),
      history: createMemoryHistory({ initialEntries: ["/channels/ch_obs_y/info"] }),
    });

    render(
      <QueryClientProvider client={query}>
        <SidebarObserver />
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText(channelsText.detachedSourceRemovedDesc)).toBeTruthy();

    deletedOnServer = true;
    const evtX = {
      id: "evt_rm_x",
      type: "channel.removed",
      source: "/channels/ch_obs_x",
      time: "2026-12-25T10:00:00Z",
      data: { channelID: "ch_obs_x" },
    };
    const evtY = {
      id: "evt_rm_y",
      type: "channel.removed",
      source: "/channels/ch_obs_y",
      time: "2026-12-25T10:00:00Z",
      data: { channelID: "ch_obs_y" },
    };
    listeners.forEach((fn) => fn(evtX));
    listeners.forEach((fn) => fn(evtY));

    await waitFor(() => expect(router.state.location.pathname).toBe("/channels"));
    expect(await screen.findByTestId("channels-list-m2")).toBeTruthy();
    await Promise.resolve();

    expect(detailGetsYAfterDelete).toBe(0);
    expect(directoryGetsYAfterDelete).toBe(0);
    expect(toolsGetsYAfterDelete).toBe(0);
    expect(remotesLookupCalls).toBe(0);
  });

  it("R2-M3 (stale pre-delete list): stale in-flight channels fetch resolving after channel.removed never clears delete guard; fresh post-delete fetch does", async () => {
    const staleCh: Channel = {
      id: "ch_stale1",
      morningID: "mo_peer",
      morningName: "Peer-Stale",
      remote: true,
      type: "discord",
      name: "旧列表竞态通道",
      online: false,
      source: {
        ownerMorningID: "mo_peer",
        ownerMorningName: "Peer-Stale",
        viaMorningID: "",
        hops: 1,
        connectionState: "disconnected",
        detachedReason: "withdrawn",
      },
      directoryState: { status: "synced", contactsCount: 8, groupsCount: 1, membersCount: 16 },
    };
    const readmittedCh: Channel = {
      ...staleCh,
      name: "恢复上线通道",
      online: true,
      source: {
        ownerMorningID: "mo_peer",
        ownerMorningName: "Peer-Stale",
        viaMorningID: "mo_peer",
        viaMorningName: "Peer-Stale",
        hops: 1,
        connectionState: "connected",
      },
    };

    let stage: "initial" | "deleted" | "readmitted" = "initial";
    let detailGetsDuringDeleted = 0;
    let directoryGetsDuringDeleted = 0;
    let detailGetsAfterReadmit = 0;
    let releaseStaleList: (() => void) | undefined;
    let holdNextChannelsList = false;

    const listeners = new Set<(event: { id: string; type: string; source: string; time: string; data: unknown }) => void>();
    vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      listeners.add(fn as never);
      return () => {
        listeners.delete(fn as never);
      };
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: { channelID?: string } } }) => {
      const targetID = opts?.params?.path?.channelID;
      if (targetID === "ch_stale1" && stage === "deleted") {
        if (path === "/api/v1/channels/{channelID}") detailGetsDuringDeleted += 1;
        if (path === "/api/v1/channels/{channelID}/directory") directoryGetsDuringDeleted += 1;
        throw new ApiError(404, "Not found");
      }
      if (path === "/api/v1/channels/{channelID}" && targetID === "ch_stale1") {
        if (stage === "readmitted") {
          detailGetsAfterReadmit += 1;
          return ok(readmittedCh);
        }
        return ok(staleCh);
      }
      if (path === "/api/v1/channels/{channelID}/directory") return ok(staleCh.directoryState);
      if (path === "/api/v1/channels") {
        if (holdNextChannelsList) {
          holdNextChannelsList = false;
          await new Promise<void>((resolve) => {
            releaseStaleList = resolve;
          });
          return ok({ items: [staleCh], pagination: {} });
        }
        if (stage === "deleted") return ok({ items: [], pagination: {} });
        if (stage === "readmitted") return ok({ items: [readmittedCh], pagination: {} });
        return ok({ items: [staleCh], pagination: {} });
      }
      return ok({ items: [] });
    }) as never);

    query = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
    query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });

    const root = createRootRoute();
    const ws = createRoute({ getParentRoute: () => root, id: "ws-m3", component: ChannelWorkspace });
    const info = createRoute({ getParentRoute: () => ws, path: "/channels/$channelID/info", component: ChannelInfoPage });
    const channelsRoute = createRoute({
      getParentRoute: () => root,
      path: "/channels",
      component: () => <div data-testid="channels-list-m3">CHANNELS_LIST</div>,
    });
    const router = createRouter({
      routeTree: root.addChildren([ws.addChildren([info]), channelsRoute]),
      history: createMemoryHistory({ initialEntries: ["/channels/ch_stale1/info"] }),
    });

    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      render(
        <QueryClientProvider client={query}>
          <RouterProvider router={router} />
        </QueryClientProvider>,
      );

      expect(await screen.findByText(channelsText.detachedWithdrawnDesc)).toBeTruthy();

      holdNextChannelsList = true;
      const staleListPromise = query.fetchQuery({
        queryKey: ["channels"],
        queryFn: () => readChannels(query),
      });
      await waitFor(() => expect(releaseStaleList).toBeDefined());

      stage = "deleted";
      listeners.forEach((fn) =>
        fn({
          id: "evt_stale_rm",
          type: "channel.removed",
          source: "/channels/ch_stale1",
          time: "2026-12-25T10:00:00Z",
          data: { channelID: "ch_stale1" },
        }),
      );
      await waitFor(() => expect(router.state.location.pathname).toBe("/channels"));

      await vi.advanceTimersByTimeAsync(50);
      releaseStaleList?.();
      await staleListPromise;

      await router.navigate({ to: "/channels/$channelID/info", params: { channelID: "ch_stale1" } });
      await waitFor(() => expect(router.state.location.pathname).toBe("/channels"));
      expect(detailGetsDuringDeleted).toBe(0);
      expect(directoryGetsDuringDeleted).toBe(0);

      stage = "readmitted";
      const freshList = await readChannels(query);
      expect(freshList.map((c) => c.id)).toEqual(["ch_stale1"]);

      await router.navigate({ to: "/channels/$channelID/info", params: { channelID: "ch_stale1" } });
      expect(await screen.findByText("ch_stale1")).toBeTruthy();
      expect(screen.getByText(channelsText.disableSectionTitle)).toBeTruthy();
      expect(detailGetsAfterReadmit).toBeGreaterThan(0);
      expect(detailGetsDuringDeleted).toBe(0);
      expect(directoryGetsDuringDeleted).toBe(0);
    } finally {
      vi.useRealTimers();
    }
  });

  it("R3-M1 (online device removal WS sequence): observer viewing online channel Y with via peer emits 0 GETs to Y detail/directory/tools and 0 remotes lookups across channel.removed(X) -> channel.removed(Y) -> remote.updated(removed)", async () => {
    const onlineY: Channel = {
      id: "ch_online_y",
      morningID: "mo_peer_b",
      morningName: "Peer-B",
      remote: true,
      type: "discord",
      name: "在线通道 Y",
      online: true,
      effectivePermission: "read_write",
      source: {
        ownerMorningID: "mo_peer_b",
        ownerMorningName: "Peer-B",
        viaMorningID: "mo_peer_b",
        viaMorningName: "Peer-B",
        hops: 1,
        connectionState: "connected",
        historyReadable: true,
      },
      directoryState: { status: "synced", contactsCount: 30, groupsCount: 4, membersCount: 90 },
    };

    let deletedOnServer = false;
    let detailGetsYAfterDelete = 0;
    let directoryGetsYAfterDelete = 0;
    let toolsGetsYAfterDelete = 0;
    let remotesLookupCallsAfterDelete = 0;
    const listeners = new Set<(event: { id: string; type: string; source: string; time: string; data: unknown }) => void>();
    vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      listeners.add(fn as never);
      return () => {
        listeners.delete(fn as never);
      };
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: { channelID?: string } } }) => {
      const targetID = opts?.params?.path?.channelID;
      if (targetID === "ch_online_y" && deletedOnServer) {
        if (path === "/api/v1/channels/{channelID}") detailGetsYAfterDelete += 1;
        if (path === "/api/v1/channels/{channelID}/directory") directoryGetsYAfterDelete += 1;
        if (path === "/api/v1/channels/{channelID}/tools") toolsGetsYAfterDelete += 1;
        throw new ApiError(404, "Not found");
      }
      if (path === "/api/v1/channels/{channelID}") return ok(onlineY);
      if (path === "/api/v1/channels/{channelID}/directory") return ok(onlineY.directoryState);
      if (path === "/api/v1/channels/{channelID}/tools") return ok({ online: true, items: [{ name: "session.list", readOnly: true }] });
      if (path === "/api/v1/remotes" || path === "/api/v1/remotes/{ref}/channels") {
        if (deletedOnServer) {
          remotesLookupCallsAfterDelete += 1;
          throw new ApiError(404, "Peer removed");
        }
        return ok({ items: [] });
      }
      if (path === "/api/v1/channels") return ok({ items: deletedOnServer ? [] : [onlineY], pagination: {} });
      return ok({ items: [] });
    }) as never);

    function SidebarObserver() {
      useSidebarChannels();
      return null;
    }

    query = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
    query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });

    const root = createRootRoute();
    const ws = createRoute({ getParentRoute: () => root, id: "ws-r3m1", component: ChannelWorkspace });
    const info = createRoute({ getParentRoute: () => ws, path: "/channels/$channelID/info", component: ChannelInfoPage });
    const channelsRoute = createRoute({
      getParentRoute: () => root,
      path: "/channels",
      component: () => <div data-testid="channels-list-r3m1">CHANNELS_LIST</div>,
    });
    const router = createRouter({
      routeTree: root.addChildren([ws.addChildren([info]), channelsRoute]),
      history: createMemoryHistory({ initialEntries: ["/channels/ch_online_y/info"] }),
    });

    render(
      <QueryClientProvider client={query}>
        <SidebarObserver />
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("ch_online_y")).toBeTruthy();
    expect(await screen.findByText("30")).toBeTruthy();

    deletedOnServer = true;
    const sequence = [
      {
        id: "r3_evt_1",
        type: "channel.removed",
        source: "/channels/ch_online_x",
        time: "2026-12-25T10:00:00Z",
        data: { channelID: "ch_online_x" },
      },
      {
        id: "r3_evt_2",
        type: "channel.removed",
        source: "/channels/ch_online_y",
        time: "2026-12-25T10:00:00Z",
        data: { channelID: "ch_online_y" },
      },
      {
        id: "r3_evt_3",
        type: "remote.updated",
        source: "/remotes/mo_peer_b",
        time: "2026-12-25T10:00:00Z",
        data: { remoteID: "mo_peer_b", reason: "removed" },
      },
    ];
    for (const evt of sequence) {
      listeners.forEach((fn) => fn(evt));
    }

    await waitFor(() => expect(router.state.location.pathname).toBe("/channels"));
    expect(await screen.findByTestId("channels-list-r3m1")).toBeTruthy();
    await Promise.resolve();

    expect(detailGetsYAfterDelete).toBe(0);
    expect(directoryGetsYAfterDelete).toBe(0);
    expect(toolsGetsYAfterDelete).toBe(0);
    expect(remotesLookupCallsAfterDelete).toBe(0);
  });

  it("UX-v4 Pack1: offline local channel shows Danger Zone, loads delete-preview, toggles entity & backup checkboxes with dynamic CTA, and deletes with query options", async () => {
    const offlineLocal: Channel = {
      id: "ch_loc_off",
      morningID: "mo_local",
      morningName: "Workstation",
      remote: false,
      type: "wechat",
      name: "微信 · 客户交付一线",
      online: false,
      messageBackupEnabled: true,
      messageBackup: { status: "disabled", sessions: 12, completedSessions: 12, messageCount: 540 },
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}") return ok(offlineLocal);
      if (path === "/api/v1/channels/{channelID}/access") return ok({ items: [] });
      if (path === "/api/v1/channels/{channelID}/delete-preview") {
        return ok({
          online: false,
          remote: false,
          localAgent: false,
          localAgentEnabled: false,
          hasActiveRemoteOffer: false,
          hasBackup: true,
          backupBytes: 1503238553,
          contactsCount: 1286,
          groupsCount: 57,
          identitiesCount: 142,
          impact: { automations: 2, webhooks: 1, pendingOutbox: 0 },
          affectedAutomations: [
            { id: "aut_1", name: "客户工单升级" },
            { id: "aut_2", name: "每日研发群简报" },
          ],
          affectedWebhooks: [{ id: "wh_1", name: "erp-sync" }],
        });
      }
      return ok({ items: [] });
    }) as never);

    const delSpy = vi.spyOn(client, "DELETE").mockResolvedValue(ok({}) as never);

    const { router } = mountInfo("ch_loc_off");
    const enterLinks = await screen.findAllByRole("link", { name: channelsText.enterChannel });
    expect(enterLinks).toHaveLength(1);
    expect(enterLinks[0]!.getAttribute("href")).toBe("/channels/ch_loc_off");

    fireEvent.click(screen.getByRole("button", { name: channelsText.deleteChannelAction }));
    const dialog = await screen.findByRole("dialog");
    expect(await within(dialog).findByText(/2 条自动化规则将不再触发/)).toBeTruthy();
    expect(within(dialog).getByText(/客户工单升级/)).toBeTruthy();
    expect(within(dialog).getByText(/1 个 Webhook 不再收到这个通道的事件/)).toBeTruthy();

    const entitiesCheckbox = within(dialog).getByRole("checkbox", { name: new RegExp(channelsText.deleteOptEntitiesTitle) });
    const backupCheckbox = within(dialog).getByRole("checkbox", { name: new RegExp(channelsText.deleteOptBackupTitle) });
    expect(entitiesCheckbox.getAttribute("aria-checked")).toBe("false");
    expect(backupCheckbox.getAttribute("aria-checked")).toBe("false");
    expect(within(dialog).getByRole("button", { name: channelsText.deleteConfirmButton })).toBeTruthy();

    fireEvent.click(entitiesCheckbox);
    expect(within(dialog).getByRole("button", { name: formatMessage(channelsText.deleteConfirmWithEntities, { count: "142" }) })).toBeTruthy();

    fireEvent.click(backupCheckbox);
    const submitBoth = within(dialog).getByRole("button", { name: formatMessage(channelsText.deleteConfirmWithBoth, { count: "142" }) });
    fireEvent.click(submitBoth);

    await waitFor(() =>
      expect(delSpy).toHaveBeenCalledWith("/api/v1/channels/{channelID}", {
        params: {
          path: { channelID: "ch_loc_off" },
          query: { deleteEntities: true, deleteBackup: true },
        },
      }),
    );
    await waitFor(() => expect(router.state.location.pathname).toBe("/channels"));
  });

  it("UX-v4 Pack1: hides Danger Zone delete for online local channel, and shows local-agent auto-disable warning & remote active-offer warning in delete preview", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}") {
        return ok({ id: "ch_loc_on", morningID: "mo_local", remote: false, type: "wechat", name: "在线微信", online: true });
      }
      return ok({ items: [] });
    }) as never);
    mountInfo("ch_loc_on");
    expect(await screen.findByText("ch_loc_on")).toBeTruthy();
    expect(screen.queryByRole("button", { name: channelsText.deleteChannelAction })).toBeNull();

    cleanup();
    query.clear();
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}") {
        return ok({ id: "ch_codex", morningID: "mo_local", remote: false, type: "codex", name: "Codex", online: false });
      }
      if (path === "/api/v1/local-agents") {
        return ok({
          items: [{ agent: "codex", channelType: "codex", title: "Codex", supported: true, available: true, sourcePath: "~/.codex", enabled: true, online: false, processState: "failed", channelID: "ch_codex" }],
        });
      }
      if (path === "/api/v1/channels/{channelID}/delete-preview") {
        return ok({
          online: false,
          remote: false,
          localAgent: true,
          localAgentEnabled: true,
          hasActiveRemoteOffer: false,
          hasBackup: false,
          contactsCount: 0,
          groupsCount: 0,
          identitiesCount: 6,
          impact: { automations: 0, webhooks: 0, pendingOutbox: 0 },
        });
      }
      return ok({ items: [] });
    }) as never);
    mountInfo("ch_codex");
    fireEvent.click(await screen.findByRole("button", { name: channelsText.deleteChannelAction }));
    const agentDialog = await screen.findByRole("dialog");
    expect(await within(agentDialog).findByText(formatMessage(channelsText.deleteLocalAgentEnabledWarn, { name: "Codex" }))).toBeTruthy();
    expect(within(agentDialog).queryByRole("checkbox", { name: new RegExp(channelsText.deleteOptBackupTitle) })).toBeNull();

    cleanup();
    query.clear();
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}") {
        return ok({
          id: "ch_rem_off",
          morningID: "mo_mac",
          morningName: "办公室 Mac mini",
          remote: true,
          type: "feishu",
          name: "飞书 · 产品研发",
          online: false,
          source: {
            ownerMorningID: "mo_mac",
            ownerMorningName: "办公室 Mac mini",
            viaMorningID: "mo_mac",
            viaMorningName: "办公室 Mac mini",
            hops: 1,
            connectionState: "disconnected",
          },
        });
      }
      if (path === "/api/v1/channels/{channelID}/delete-preview") {
        return ok({
          online: false,
          remote: true,
          localAgent: false,
          localAgentEnabled: false,
          hasActiveRemoteOffer: true,
          hasBackup: false,
          contactsCount: 100,
          groupsCount: 10,
          identitiesCount: 318,
          impact: { automations: 1, webhooks: 0, pendingOutbox: 0 },
          affectedAutomations: [{ id: "aut_r", name: "需求评审提醒" }],
        });
      }
      return ok({ items: [] });
    }) as never);
    const delSpy = vi.spyOn(client, "DELETE").mockResolvedValue(ok({}) as never);
    mountInfo("ch_rem_off");
    expect(await screen.findByRole("button", { name: channelsText.disableChannelAction })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: channelsText.deleteChannelAction }));
    const remoteDialog = await screen.findByRole("dialog");
    expect(await within(remoteDialog).findByText(formatMessage(channelsText.deleteRemoteActiveOfferWarn, { device: "办公室 Mac mini" }))).toBeTruthy();
    const confirmBtn = within(remoteDialog).getByRole("button", { name: channelsText.deleteConfirmButton });
    fireEvent.click(confirmBtn);
    await waitFor(() =>
      expect(delSpy).toHaveBeenCalledWith("/api/v1/channels/{channelID}", {
        params: { path: { channelID: "ch_rem_off" } },
      }),
    );
  });

  it("M3: resets checkboxes and errors after 409 close/reopen and disables submit while delete-preview is loading or failed", async () => {
    const offlineLocal: Channel = {
      id: "ch_m3",
      morningID: "mo_local",
      morningName: "Workstation",
      remote: false,
      type: "wechat",
      name: "离线微信 M3",
      online: false,
      messageBackupEnabled: true,
    };

    let previewCalls = 0;
    let resolveSecondPreview: (() => void) | undefined;
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}") return ok(offlineLocal);
      if (path === "/api/v1/channels/{channelID}/delete-preview") {
        previewCalls += 1;
        if (previewCalls === 2) {
          await new Promise<void>((resolve) => {
            resolveSecondPreview = resolve;
          });
          throw new ApiError(500, "Preview temporarily failed");
        }
        return ok({
          online: false,
          remote: false,
          localAgent: false,
          localAgentEnabled: false,
          hasActiveRemoteOffer: false,
          hasBackup: true,
          backupBytes: 2048,
          contactsCount: 10,
          groupsCount: 2,
          identitiesCount: 12,
          impact: { automations: 0, webhooks: 0, pendingOutbox: 0 },
        });
      }
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "DELETE").mockRejectedValueOnce(new ApiError(409, "Channel came online"));

    mountInfo("ch_m3");
    fireEvent.click(await screen.findByRole("button", { name: channelsText.deleteChannelAction }));
    const dialog1 = await screen.findByRole("dialog");
    const entitiesBox1 = await within(dialog1).findByRole("checkbox", { name: new RegExp(channelsText.deleteOptEntitiesTitle) });
    const backupBox1 = within(dialog1).getByRole("checkbox", { name: new RegExp(channelsText.deleteOptBackupTitle) });
    fireEvent.click(entitiesBox1);
    fireEvent.click(backupBox1);
    expect(entitiesBox1.getAttribute("aria-checked")).toBe("true");
    expect(backupBox1.getAttribute("aria-checked")).toBe("true");

    fireEvent.click(within(dialog1).getByRole("button", { name: formatMessage(channelsText.deleteConfirmWithBoth, { count: "12" }) }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    fireEvent.click(screen.getByRole("button", { name: channelsText.deleteChannelAction }));
    const dialog2 = await screen.findByRole("dialog");
    const submitWhilePending = within(dialog2).getByRole("button", { name: channelsText.deleteConfirmButton }) as HTMLButtonElement;
    expect(submitWhilePending.disabled).toBe(true);

    resolveSecondPreview?.();
    await within(dialog2).findByText("Preview temporarily failed");
    const submitOnError = within(dialog2).getByRole("button", { name: channelsText.deleteConfirmButton }) as HTMLButtonElement;
    expect(submitOnError.disabled).toBe(true);

    fireEvent.click(within(dialog2).getByRole("button", { name: /重试|Retry/ }));
    const entitiesBox2 = await within(dialog2).findByRole("checkbox", { name: new RegExp(channelsText.deleteOptEntitiesTitle) });
    const backupBox2 = within(dialog2).getByRole("checkbox", { name: new RegExp(channelsText.deleteOptBackupTitle) });
    expect(entitiesBox2.getAttribute("aria-checked")).toBe("false");
    expect(backupBox2.getAttribute("aria-checked")).toBe("false");
    const submitReady = within(dialog2).getByRole("button", { name: channelsText.deleteConfirmButton }) as HTMLButtonElement;
    expect(submitReady.disabled).toBe(false);
  });

  it("M4: renders leave confirmation on dirty remote channel and never hangs navigation after disabling a dirty remote channel", async () => {
    const remoteCh: Channel = {
      id: "ch_m4",
      morningID: "mo_peer",
      morningName: "Mac Mini",
      remote: true,
      type: "feishu",
      name: "飞书研发",
      alias: "",
      comment: "",
      online: true,
      effectivePermission: "read_write",
      source: {
        ownerMorningID: "mo_peer",
        ownerMorningName: "Mac Mini",
        viaMorningID: "mo_peer",
        viaMorningName: "Mac Mini",
        hops: 1,
        connectionState: "connected",
        historyReadable: true,
      },
      directoryState: { status: "synced", contactsCount: 10, groupsCount: 2, membersCount: 30 },
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}") return ok(remoteCh);
      if (path === "/api/v1/channels/{channelID}/directory") return ok(remoteCh.directoryState);
      return ok({ items: [] });
    }) as never);
    vi.spyOn(client, "PATCH").mockResolvedValue(ok({ items: [] }) as never);

    const { router } = mountInfo("ch_m4");
    const aliasInput = await screen.findByLabelText(channelsText.alias);
    fireEvent.change(aliasInput, { target: { value: "unsaved-remote-alias" } });

    void router.navigate({ to: "/channels" });
    const leaveDialog = await screen.findByRole("alertdialog");
    expect(within(leaveDialog).getByText(channelsText.discardChangesTitle)).toBeTruthy();
    fireEvent.click(within(leaveDialog).getByRole("button", { name: channelsText.continueEditing }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(router.state.location.pathname).toBe("/channels/ch_m4/info");

    fireEvent.click(screen.getByRole("button", { name: channelsText.disableChannelAction }));
    await screen.findByText(channelsText.disabledBannerTitle);

    await router.navigate({ to: "/channels" });
    await waitFor(() => expect(router.state.location.pathname).toBe("/channels"));
  });

  it("M4b: discarding unsaved remote channel edits via DirtyLeaveDialog completes navigation", async () => {
    const remoteCh: Channel = {
      id: "ch_m4b",
      morningID: "mo_peer",
      morningName: "Mac Mini",
      remote: true,
      type: "feishu",
      name: "飞书研发",
      alias: "",
      comment: "",
      online: true,
      effectivePermission: "read_write",
      source: {
        ownerMorningID: "mo_peer",
        ownerMorningName: "Mac Mini",
        viaMorningID: "mo_peer",
        viaMorningName: "Mac Mini",
        hops: 1,
        connectionState: "connected",
        historyReadable: true,
      },
      directoryState: { status: "synced", contactsCount: 10, groupsCount: 2, membersCount: 30 },
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}") return ok(remoteCh);
      if (path === "/api/v1/channels/{channelID}/directory") return ok(remoteCh.directoryState);
      return ok({ items: [] });
    }) as never);

    const { router } = mountInfo("ch_m4b");
    const aliasInput = await screen.findByLabelText(channelsText.alias);
    fireEvent.change(aliasInput, { target: { value: "unsaved-remote-alias-2" } });

    void router.navigate({ to: "/channels" });
    const leaveDialog = await screen.findByRole("alertdialog");
    expect(within(leaveDialog).getByText(channelsText.discardChangesTitle)).toBeTruthy();
    fireEvent.click(within(leaveDialog).getByRole("button", { name: channelsText.discardChanges }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/channels"));
  });

  it("M5: preserves newer user edits typed while a names save request is in flight", async () => {
    const localCh: Channel = {
      id: "ch_m5",
      morningID: "mo_local",
      morningName: "MacBook",
      remote: false,
      type: "wechat",
      name: "客服微信",
      alias: "",
      comment: "",
      online: true,
    };

    let resolveSave: ((val: unknown) => void) | undefined;
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}") return ok(localCh);
      return ok({ items: [] });
    }) as never);
    vi.spyOn(client, "PUT").mockImplementation((async () => {
      return await new Promise((resolve) => {
        resolveSave = resolve;
      });
    }) as never);

    mountInfo("ch_m5");
    const aliasInput = (await screen.findByLabelText(channelsText.alias)) as HTMLInputElement;
    fireEvent.change(aliasInput, { target: { value: "draft-1" } });
    fireEvent.click(screen.getByRole("button", { name: channelsText.saveButton }));

    await waitFor(() => expect(resolveSave).toBeDefined());
    fireEvent.change(aliasInput, { target: { value: "draft-2" } });
    expect(aliasInput.value).toBe("draft-2");

    resolveSave?.(ok({ ...localCh, alias: "draft-1" }));
    await waitFor(() => expect(screen.getByText(channelsText.unsavedChangesHint)).toBeTruthy());
    expect(aliasInput.value).toBe("draft-2");
    expect((screen.getByRole("button", { name: channelsText.saveButton }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("M3 reopen isolation: issues a fresh preview GET on each open and ignores an abandoned prior preview response", async () => {
    const offlineLocal: Channel = {
      id: "ch_m3_iso",
      morningID: "mo_local",
      morningName: "Workstation",
      remote: false,
      type: "wechat",
      name: "离线微信独立预览",
      online: false,
    };

    const previewResolvers: Array<(val: unknown) => void> = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}") return ok(offlineLocal);
      if (path === "/api/v1/channels/{channelID}/delete-preview") {
        return await new Promise((resolve) => {
          previewResolvers.push(resolve);
        });
      }
      return ok({ items: [] });
    }) as never);

    mountInfo("ch_m3_iso");
    fireEvent.click(await screen.findByRole("button", { name: channelsText.deleteChannelAction }));
    const dialog1 = await screen.findByRole("dialog");
    await waitFor(() => expect(previewResolvers.length).toBe(1));

    fireEvent.click(within(dialog1).getByRole("button", { name: /取消|Cancel/ }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    fireEvent.click(screen.getByRole("button", { name: channelsText.deleteChannelAction }));
    const dialog2 = await screen.findByRole("dialog");
    await waitFor(() => expect(previewResolvers.length).toBe(2));

    previewResolvers[0]?.(
      ok({
        online: false,
        remote: false,
        localAgent: false,
        localAgentEnabled: false,
        hasActiveRemoteOffer: false,
        hasBackup: false,
        contactsCount: 5,
        groupsCount: 1,
        identitiesCount: 6,
        impact: { automations: 0, webhooks: 0, pendingOutbox: 0 },
      }),
    );

    const submitStillPending = within(dialog2).getByRole("button", { name: channelsText.deleteConfirmButton }) as HTMLButtonElement;
    expect(submitStillPending.disabled).toBe(true);

    previewResolvers[1]?.(
      ok({
        online: false,
        remote: false,
        localAgent: false,
        localAgentEnabled: false,
        hasActiveRemoteOffer: false,
        hasBackup: false,
        contactsCount: 8,
        groupsCount: 2,
        identitiesCount: 10,
        impact: { automations: 0, webhooks: 0, pendingOutbox: 0 },
      }),
    );

    await waitFor(() => {
      const btn = within(dialog2).getByRole("button", { name: channelsText.deleteConfirmButton }) as HTMLButtonElement;
      expect(btn.disabled).toBe(false);
    });
  });
});
