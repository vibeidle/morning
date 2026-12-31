// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { events } from "@/lib/events";
import type { LocalAgent } from "@/lib/local-agents";
import { channelsText } from "@/locales/channels";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import ChannelsPage from "./channels";

beforeEach(() => chooseLocale("zh-Hans"));

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = ((media: string) => ({ matches: true, media, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });
let query: QueryClient;
afterEach(() => { cleanup(); query?.clear(); vi.restoreAllMocks(); });

function makeAgents(overrides: Partial<Record<LocalAgent["agent"], Partial<LocalAgent>>> = {}): LocalAgent[] {
  const defaults: LocalAgent[] = [
    { agent: "claude", channelType: "claude-code", title: "Claude Code", supported: true, available: true, sourcePath: "/Users/dev/.claude", enabled: false, online: false, processState: "stopped" },
    { agent: "codex", channelType: "codex", title: "Codex", supported: true, available: true, sourcePath: "/Users/dev/.codex", enabled: false, online: false, processState: "stopped" },
    { agent: "pi", channelType: "pi", title: "Pi", supported: true, available: false, sourcePath: "/Users/dev/.pi/agent/sessions", enabled: false, online: false, processState: "stopped" },
    { agent: "agy", channelType: "antigravity", title: "Antigravity", supported: true, available: true, sourcePath: "/Users/dev/.gemini/antigravity-cli", enabled: false, online: false, processState: "stopped" },
  ];
  return defaults.map(item => ({ ...item, ...overrides[item.agent] }));
}

function mount() {
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  const router = createRouter({ routeTree: createRootRoute({ component: ChannelsPage }), history: createMemoryHistory() });
  return render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
}

it("lists all manageable local coding agents without writing, then enables and disables one agent independently", async () => {
  let agents = makeAgents();
  vi.spyOn(client, "GET").mockImplementation(((path: string) => {
    if (path === "/api/v1/local-agents") return Promise.resolve(ok({ items: agents }));
    return Promise.resolve(ok({ items: [], pagination: {} }));
  }) as never);
  const put = vi.spyOn(client, "PUT").mockImplementation(((_path: string, options: { params: { path: { agent: LocalAgent["agent"] } }; body: { enabled: boolean } }) => {
    const target = options.params.path.agent;
    const enabled = options.body.enabled;
    let updated!: LocalAgent;
    agents = agents.map((item) => {
      if (item.agent !== target) return item;
      updated = { ...item, enabled, online: enabled, processState: enabled ? "online" : "stopped", channelID: "ch_claude" };
      return updated;
    });
    return Promise.resolve(ok(updated));
  }) as never);

  const { container } = mount();
  await screen.findByText("Claude Code");
  expect(container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");
  expect(container.querySelector("[data-page-content]")?.className).not.toContain("max-w-readable");
  expect(screen.getByText("Codex")).toBeTruthy();
  expect(screen.getByText("Pi")).toBeTruthy();
  expect(screen.getByText("Antigravity")).toBeTruthy();
  expect(screen.queryByText("OpenCode")).toBeNull();
  expect(screen.getByText("/Users/dev/.claude")).toBeTruthy();
  expect(screen.getAllByText(channelsText.notDetected).length).toBe(1);
  expect(screen.getByText(channelsText.whenOnMorningReadsThe)).toBeTruthy();
  expect(put).not.toHaveBeenCalled();

  const claudeSwitch = screen.getByRole("switch", { name: formatMessage(channelsText.localAgentSwitch, { name: "Claude Code" }) });
  const codexSwitch = screen.getByRole("switch", { name: formatMessage(channelsText.localAgentSwitch, { name: "Codex" }) });
  expect(claudeSwitch.getAttribute("aria-checked")).toBe("false");
  expect(codexSwitch.getAttribute("aria-checked")).toBe("false");

  fireEvent.click(claudeSwitch);
  await screen.findByText(channelsText.online);
  expect(put).toHaveBeenNthCalledWith(1, "/api/v1/local-agents/{agent}", { params: { path: { agent: "claude" } }, body: { enabled: true } });
  expect(claudeSwitch.getAttribute("aria-checked")).toBe("true");
  expect(codexSwitch.getAttribute("aria-checked")).toBe("false");

  fireEvent.click(claudeSwitch);
  await waitFor(() => expect(claudeSwitch.getAttribute("aria-checked")).toBe("false"));
  expect(put).toHaveBeenNthCalledWith(2, "/api/v1/local-agents/{agent}", { params: { path: { agent: "claude" } }, body: { enabled: false } });
});

it("keeps failed agent enabled, displays processError inline, and retries that agent", async () => {
  const agents = makeAgents({
    codex: { enabled: true, online: false, channelID: "ch_codex", processState: "failed", processError: "Use a shorter MORNING_HOME." },
  });
  vi.spyOn(client, "GET").mockImplementation(((path: string) => {
    if (path === "/api/v1/local-agents") return Promise.resolve(ok({ items: agents }));
    return Promise.resolve(ok({ items: [], pagination: {} }));
  }) as never);
  const put = vi.spyOn(client, "PUT").mockResolvedValue(ok({
    ...agents[1],
    processState: "starting",
    processError: "",
  }) as never);

  mount();
  await screen.findByText("Use a shorter MORNING_HOME.");
  const codexSwitch = screen.getByRole("switch", { name: formatMessage(channelsText.localAgentSwitch, { name: "Codex" }) });
  expect(codexSwitch.getAttribute("aria-checked")).toBe("true");

  fireEvent.click(screen.getByRole("button", { name: channelsText.retryStart }));
  await screen.findByText(channelsText.starting);
  await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/local-agents/{agent}", { params: { path: { agent: "codex" } }, body: { enabled: true } }));
});

it("does not render enabled switches or allow uninformed toggles when /api/v1/local-agents fails", async () => {
  vi.spyOn(client, "GET").mockImplementation(((path: string) => (
    path === "/api/v1/channels"
      ? Promise.resolve(ok({ items: [], pagination: {} }))
      : Promise.reject(new Error("Status unavailable"))
  )) as never);
  const put = vi.spyOn(client, "PUT");
  mount();
  await screen.findByText("Status unavailable");
  expect(screen.queryAllByRole("switch")).toHaveLength(0);
  expect(put).not.toHaveBeenCalled();
});

it("renders grouped local & remote channels, grants channelAccess-only registration key, and resolves RestoreID conflict with assign_new_id", async () => {
  const agents = makeAgents();
  vi.spyOn(client, "GET").mockImplementation(((path: string) => {
    if (path === "/api/v1/local-agents") return Promise.resolve(ok({ items: agents }));
    if (path === "/api/v1/channels") {
      return Promise.resolve(ok({
        items: [
          { id: "ch_t6pn", morningID: "mo_local", type: "discord", name: "旧家庭Discord", selfID: "uid_c07e31", online: true, messageBackupEnabled: true },
          {
            id: "ch_a7rk",
            morningID: "mo_cs1",
            morningName: "客服-01",
            remote: true,
            type: "discord",
            name: "客服一号",
            online: true,
            effectivePermission: "read_only",
            source: {
              ownerMorningID: "mo_cs1",
              ownerMorningName: "客服-01",
              viaMorningID: "mo_hub",
              viaMorningName: "Team Hub",
              hops: 2,
              connectionState: "connected",
            },
            directoryState: { status: "syncing" },
          },
        ],
        pagination: {},
      }));
    }
    if (path === "/api/v1/morning") {
      return Promise.resolve(ok({ id: "mo_local", name: "Windows-PC", alias: "" }));
    }
    if (path === "/api/v1/remotes") {
      return Promise.resolve(ok({
        items: [
          {
            id: "mo_hub",
            name: "Team Hub",
            local: false,
            outboundConnected: true,
            offeredCount: 30,
            enabledCount: 2,
          },
        ],
      }));
    }
    if (path === "/api/v1/channel-claims") {
      return Promise.resolve(ok({
        items: [
          {
            id: "clm_local1",
            channelID: "ch_t6pn",
            kind: "account_mismatch",
            status: "pending",
            revision: 3,
            currentMorningID: "mo_local",
            currentMorningName: "Windows-PC",
            currentType: "discord",
            currentSelfID: "uid_c07e31",
            incomingMorningID: "mo_local",
            incomingMorningName: "Windows-PC",
            incomingPeerDeviceID: "mo_local",
            incomingName: "家庭Discord",
            incomingType: "discord",
            incomingSelfID: "uid_5d20aa",
          },
        ],
      }));
    }
    return Promise.resolve(ok({ items: [], pagination: {} }));
  }) as never);

  const postSpy = vi.spyOn(client, "POST").mockImplementation(((path: string) => {
    if (path === "/api/v1/apikeys") {
      return Promise.resolve(ok({ id: "key_reg", key: "mk_reg_only_123" }));
    }
    if (path === "/api/v1/channel-claims/{id}/resolve") {
      return Promise.resolve(ok({ id: "clm_local1", status: "resolved", resolution: "assign_new_id", assignedChannelID: "ch_t6pn4" }));
    }
    return Promise.resolve(ok({}));
  }) as never);

  mount();

  expect(await screen.findByText("Team Hub")).toBeTruthy();
  expect(screen.getByText(formatMessage(channelsText.moreNotEnabled, { count: 28 }))).toBeTruthy();
  expect(screen.getByText(/来自 客服-01/)).toBeTruthy();
  expect(screen.getByText("ch_a7rk")).toBeTruthy();

  expect(screen.getByText("uid_c07e31")).toBeTruthy();
  expect(screen.getByText("uid_5d20aa")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: channelsText.restoreIdUseNewID }));
  await waitFor(() =>
    expect(postSpy).toHaveBeenCalledWith("/api/v1/channel-claims/{id}/resolve", {
      params: { path: { id: "clm_local1" } },
      body: { action: "assign_new_id", revision: 3 },
    }),
  );
  expect(await screen.findByText(/已预分配新 ID ch_t6pn4，等待接入程序重连后上线/)).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: channelsText.connectExternalChannel }));
  fireEvent.click(screen.getByRole("button", { name: channelsText.generateRegistrationKey }));
  await waitFor(() =>
    expect(postSpy).toHaveBeenCalledWith("/api/v1/apikeys", expect.objectContaining({
      body: expect.objectContaining({
        channelAccess: true,
        allChannels: false,
        allChannelsReadOnly: false,
        channelPermissions: [],
      }),
    })),
  );
  expect(await screen.findByText("mk_reg_only_123")).toBeTruthy();
});

it("handles source_removed bulk cleanup (with 409 skip and zero 404 links), excludes withdrawn channels from bulk cleanup, and never misclassifies active remotes for non-admins", async () => {
  vi.spyOn(client, "GET").mockImplementation(((path: string) => {
    if (path === "/api/v1/local-agents") return Promise.resolve(ok({ items: makeAgents() }));
    if (path === "/api/v1/channels") {
      return Promise.resolve(ok({
        items: [
          {
            id: "ch_active_1",
            morningID: "mo_new",
            morningName: "WorkstationA",
            remote: true,
            type: "discord",
            name: "新工作 Discord",
            online: true,
            source: {
              ownerMorningID: "mo_new",
              ownerMorningName: "WorkstationA",
              viaMorningID: "mo_new",
              viaMorningName: "WorkstationA",
              hops: 1,
              connectionState: "connected",
            },
          },
          {
            id: "ch_removed_1",
            morningID: "mo_old",
            morningName: "WorkstationA",
            remote: true,
            type: "discord",
            name: "旧工作 Discord",
            alias: "客服主号",
            online: false,
            source: {
              ownerMorningID: "mo_old",
              ownerMorningName: "WorkstationA",
              viaMorningID: "",
              hops: 1,
              connectionState: "disconnected",
              detachedReason: "source_removed",
            },
            directoryState: { contactsCount: 1200, groupsCount: 30 },
          },
          {
            id: "ch_removed_2",
            morningID: "mo_old",
            morningName: "WorkstationA",
            remote: true,
            type: "slack",
            name: "旧 Slack",
            online: false,
            source: {
              ownerMorningID: "mo_old",
              ownerMorningName: "WorkstationA",
              viaMorningID: "",
              hops: 1,
              connectionState: "disconnected",
              detachedReason: "source_removed",
            },
            directoryState: { contactsCount: 50, groupsCount: 4 },
          },
          {
            id: "ch_withdrawn_1",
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
          },
        ],
        pagination: {},
      }));
    }
    if (path === "/api/v1/morning") return Promise.resolve(ok({ id: "mo_local", name: "Windows-PC", alias: "" }));
    if (path === "/api/v1/remotes") {
      return Promise.resolve(ok({
        items: [{ id: "mo_new", name: "WorkstationA", local: false, outboundConnected: true, offeredCount: 1, enabledCount: 1 }],
      }));
    }
    return Promise.resolve(ok({ items: [], pagination: {} }));
  }) as never);

  const deletedIDs: string[] = [];
  vi.spyOn(client, "DELETE").mockImplementation((async (path: string, opts?: { params?: { path?: { channelID?: string }; query?: { requireDetached?: boolean } } }) => {
    if (path === "/api/v1/channels/{channelID}") {
      const id = opts?.params?.path?.channelID ?? "";
      expect(opts?.params?.query?.requireDetached).toBe(true);
      deletedIDs.push(id);
      if (id === "ch_removed_2") {
        const { ApiError } = await import("@/lib/api");
        throw new ApiError(409, "Recovered");
      }
      return ok({ deleted: true });
    }
    return ok({});
  }) as never);

  mount();

  const removedSection = await waitFor(() => {
    const el = document.querySelector('[data-channels-detached="source_removed"]');
    expect(el).toBeTruthy();
    return el as HTMLElement;
  });
  expect(removedSection.textContent).toContain(channelsText.detachedSourceRemovedBadge);
  expect(removedSection.textContent).toContain("mo_old");
  expect(removedSection.querySelector('a[href="/admin/remotes/mo_old"]')).toBeNull();

  const withdrawnSection = document.querySelector('[data-channels-detached="withdrawn"]') as HTMLElement;
  expect(withdrawnSection).toBeTruthy();
  expect(withdrawnSection.textContent).toContain(channelsText.detachedWithdrawnBadge);
  expect(withdrawnSection.querySelector('a[href="/admin/remotes/mo_hub"]')).toBeNull();
  expect(withdrawnSection.textContent).not.toContain("批量清理");

  fireEvent.click(screen.getByRole("button", { name: formatMessage(channelsText.bulkCleanupOfflineAction, { count: 2 }) }));
  const confirmDialog = await screen.findByRole("dialog");
  expect(confirmDialog.textContent).toContain("客服主号");
  expect(confirmDialog.textContent).toContain("旧 Slack");
  expect(confirmDialog.textContent).not.toContain("已撤回飞书");
  expect(confirmDialog.textContent).toContain(channelsText.bulkCleanupAliasWarning);
  fireEvent.click(screen.getByRole("button", { name: formatMessage(channelsText.bulkCleanupConfirm, { count: 2 }) }));

  await waitFor(() => expect(deletedIDs).toEqual(["ch_removed_1", "ch_removed_2"]));
  expect(deletedIDs).not.toContain("ch_withdrawn_1");

  cleanup();
  query.clear();
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: false });
  const router = createRouter({ routeTree: createRootRoute({ component: ChannelsPage }), history: createMemoryHistory() });
  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);

  await screen.findByText("新工作 Discord");
  const activeGroup = document.querySelector('[data-channels-group="mo_new"]') as HTMLElement;
  expect(activeGroup).toBeTruthy();
  expect(activeGroup.getAttribute("data-channels-detached")).toBeNull();
  expect(activeGroup.textContent).not.toContain(channelsText.detachedSourceRemovedBadge);
});

it("M3: admin requests includeDetached=true, badges disabled/undecided detached channels, includes source_removed ones in bulk cleanup, and non-admin omits includeDetached", async () => {
  const seenIncludeDetached: Array<boolean | undefined> = [];
  vi.spyOn(client, "GET").mockImplementation(((path: string, opts?: { params?: { query?: { includeDetached?: boolean } } }) => {
    if (path === "/api/v1/local-agents") return Promise.resolve(ok({ items: makeAgents() }));
    if (path === "/api/v1/channels") {
      seenIncludeDetached.push(opts?.params?.query?.includeDetached);
      return Promise.resolve(ok({
        items: opts?.params?.query?.includeDetached
          ? [
              {
                id: "ch_det_dis",
                morningID: "mo_old",
                morningName: "WorkstationA",
                remote: true,
                type: "discord",
                name: "停用旧通道",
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
                directoryState: { contactsCount: 120, groupsCount: 5 },
              },
              {
                id: "ch_det_und",
                morningID: "mo_old",
                morningName: "WorkstationA",
                remote: true,
                type: "feishu",
                name: "未启用旧飞书",
                online: false,
                enablement: "undecided",
                source: {
                  ownerMorningID: "mo_old",
                  ownerMorningName: "WorkstationA",
                  viaMorningID: "",
                  hops: 1,
                  connectionState: "disconnected",
                  detachedReason: "source_removed",
                },
                directoryState: { contactsCount: 0, groupsCount: 0 },
              },
            ]
          : [],
        pagination: {},
      }));
    }
    if (path === "/api/v1/morning") return Promise.resolve(ok({ id: "mo_local", name: "Windows-PC", alias: "" }));
    return Promise.resolve(ok({ items: [], pagination: {} }));
  }) as never);

  const deletedIDs: string[] = [];
  vi.spyOn(client, "DELETE").mockImplementation((async (path: string, opts?: { params?: { path?: { channelID?: string }; query?: { requireDetached?: boolean } } }) => {
    if (path === "/api/v1/channels/{channelID}") {
      expect(opts?.params?.query?.requireDetached).toBe(true);
      deletedIDs.push(opts?.params?.path?.channelID ?? "");
    }
    return ok({ deleted: true });
  }) as never);

  mount();

  expect(await screen.findByText("停用旧通道")).toBeTruthy();
  expect(screen.getByText("未启用旧飞书")).toBeTruthy();
  const removedSection = document.querySelector('[data-channels-detached="source_removed"]') as HTMLElement;
  expect(removedSection).toBeTruthy();
  expect(removedSection.textContent).toContain(channelsText.disabled);
  expect(removedSection.textContent).toContain(channelsText.notEnabledBadge);
  expect(seenIncludeDetached).toContain(true);

  fireEvent.click(screen.getByRole("button", { name: formatMessage(channelsText.bulkCleanupOfflineAction, { count: 2 }) }));
  const confirmDialog = await screen.findByRole("dialog");
  expect(confirmDialog.textContent).toContain("停用旧通道");
  expect(confirmDialog.textContent).toContain("未启用旧飞书");
  fireEvent.click(screen.getByRole("button", { name: formatMessage(channelsText.bulkCleanupConfirm, { count: 2 }) }));
  await waitFor(() => expect(deletedIDs).toEqual(["ch_det_dis", "ch_det_und"]));

  cleanup();
  query.clear();
  seenIncludeDetached.length = 0;
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: false });
  const router = createRouter({ routeTree: createRootRoute({ component: ChannelsPage }), history: createMemoryHistory() });
  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  await waitFor(() => expect(seenIncludeDetached.length).toBeGreaterThan(0));
  expect(seenIncludeDetached.every((v) => v === undefined)).toBe(true);
});

it("UX-v4 Pack1: renders LocalAgentsControl without outer Section box, uses '本机 Agent' copy, and unifies row click -> /info + ArrowUpRight -> /channels/$id across all rows", async () => {
  const agents = makeAgents({
    claude: { enabled: true, online: true, processState: "online", channelID: "ch_claude" },
    codex: { enabled: false, online: false, processState: "stopped", channelID: "" },
  });
  vi.spyOn(client, "GET").mockImplementation(((path: string) => {
    if (path === "/api/v1/local-agents") return Promise.resolve(ok({ items: agents }));
    if (path === "/api/v1/channels") {
      return Promise.resolve(ok({
        items: [
          { id: "ch_wx", morningID: "mo_local", type: "wechat", name: "微信客服", online: true, messageBackupEnabled: true },
        ],
        pagination: {},
      }));
    }
    if (path === "/api/v1/morning") return Promise.resolve(ok({ id: "mo_local", name: "MacBook", alias: "" }));
    return Promise.resolve(ok({ items: [], pagination: {} }));
  }) as never);

  const { container } = mount();
  await screen.findByText("微信客服");

  expect(screen.getByText("本机 Agent")).toBeTruthy();
  expect(container.textContent).not.toContain("本机编程 Agent");

  const localAgentsGroup = container.querySelector('[data-channels-group="local-agents"]');
  expect(localAgentsGroup).toBeTruthy();
  expect(localAgentsGroup?.querySelectorAll(".rounded-card")).toHaveLength(1);

  const wxInfoLink = screen.getByRole("link", { name: "微信客服" });
  expect(wxInfoLink.getAttribute("href")).toBe("/channels/ch_wx/info");
  const wxOpenLink = screen.getByRole("link", { name: formatMessage(channelsText.openChannelAction, { name: "微信客服" }) });
  expect(wxOpenLink.getAttribute("href")).toBe("/channels/ch_wx");
  expect(screen.queryByRole("link", { name: `${channelsText.channelInfo}: 微信客服` })).toBeNull();

  const claudeInfoLink = screen.getByRole("link", { name: "Claude Code" });
  expect(claudeInfoLink.getAttribute("href")).toBe("/channels/ch_claude/info");
  const claudeOpenLink = screen.getByRole("link", { name: formatMessage(channelsText.openChannelAction, { name: "Claude Code" }) });
  expect(claudeOpenLink.getAttribute("href")).toBe("/channels/ch_claude");
  expect(screen.queryByRole("link", { name: channelsText.openChannel })).toBeNull();

  expect(screen.queryByRole("link", { name: "Codex" })).toBeNull();
  expect(screen.getByText("Codex")).toBeTruthy();
  expect(screen.queryByRole("link", { name: formatMessage(channelsText.openChannelAction, { name: "Codex" }) })).toBeNull();
});
