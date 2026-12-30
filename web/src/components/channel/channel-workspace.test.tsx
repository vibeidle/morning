// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ChannelWorkspace } from "@/components/channel/channel-workspace";
import { SessionFindBar, SessionFindButton } from "@/components/channel/session-find-bar";
import { RegisterSubnavToggleContext, type SubnavToggle } from "@/components/layout/page";
import { ChannelsPanel } from "@/components/settings/channels-panel";
import { TooltipProvider } from "@/components/ui/menu";
import { client, jsonObject, type Channel, type Message, type Schemas } from "@/lib/api";
import { pageEdges } from "@/lib/chat-history";
import { chatSearch } from "@/lib/chat-link";
import { events } from "@/lib/events";
import { channelsText } from "@/locales/channels";
import { chatText } from "@/locales/chat";
import { chooseLocale } from "@/locales/locale-state";
import { shellText } from "@/locales/workspace";
import ChannelDetailPage from "@/pages/channel-detail";
import ChannelInfoPage from "@/pages/channel-info";
import ChannelToolsPage from "@/pages/channel-tools";
import ChatPage from "@/pages/chat";
import { mockRequest as rawMockRequest, replyTo, unexpectedRequest } from "@/test/api-fixture";

function mockRequest(method: "GET", respond: (path: string, query: Record<string, unknown>) => unknown) {
  return rawMockRequest(method, (path, query) => {
    if (path === "/api/v1/plugins") return ok({ items: [] });
    if (path === "/api/v1/analyze/watches") return ok({ items: [] });
    return respond(path, query);
  });
}

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = ((query: string) => ({
    matches: query.includes("min-width"),
    media: query,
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

const ok = (data: unknown, headers?: HeadersInit) => ({
  data: { code: "ok", data },
  response: new Response(null, { headers }),
});

let queryClient: QueryClient;

beforeEach(() => {
  chooseLocale("en");
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
});

afterEach(() => {
  cleanup();
  queryClient?.clear();
  vi.restoreAllMocks();
});

function mountWorkspace(initialPath: string, admin = true, readOnlyChannelIDs: string[] = []) {
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], {
    kind: "apikey",
    admin,
    channelPermissions: readOnlyChannelIDs.map((channelID) => ({ channelID, readOnly: true })),
  });
  const root = createRootRoute();
  const ws = createRoute({ getParentRoute: () => root, id: "channel-workspace", component: ChannelWorkspace });
  const overview = createRoute({
    getParentRoute: () => ws,
    path: "/channels/$channelID",
    staticData: { channelSubnav: "view" as const },
    component: ChannelDetailPage,
  });
  const info = createRoute({ getParentRoute: () => ws, path: "/channels/$channelID/info", component: ChannelInfoPage });
  const tools = createRoute({
    getParentRoute: () => ws,
    path: "/channels/$channelID/tools",
    staticData: { channelSubnav: "tools" as const },
    component: ChannelToolsPage,
  });
  const session = createRoute({
    getParentRoute: () => ws,
    path: "/chat/$channelID/$sessionID",
    staticData: { channelSubnav: "view" as const },
    validateSearch: chatSearch,
    component: ChatPage,
  });
  const history = createMemoryHistory({ initialEntries: [initialPath] });
  const router = createRouter({
    routeTree: root.addChildren([ws.addChildren([overview, info, tools, session])]),
    history,
  });
  render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RouterProvider router={router} />
      </TooltipProvider>
    </QueryClientProvider>,
  );
  return { history, queryClient };
}

it("AC1: keeps SessionSidebar mounted across Overview <-> Session, paginates with after_cursor, filters via schema cwd chip, and returns via breadcrumb", async () => {
  const ch: Channel = { id: "ch_claude", type: "claude-code", name: "Claude Code", online: true, morningID: "mo_1" };
  const tools: Schemas["http.ChannelToolSpecsResp"] = {
    online: true,
    items: [
      {
        name: "session.list",
        readOnly: true,
        inputSchema: jsonObject({
          type: "object",
          properties: {
            filter: {
              type: "object",
              properties: { cwd: { type: "string", minLength: 1 } },
            },
          },
        }),
      },
      { name: "message.search", readOnly: true },
    ],
  };
  const sessionCalls: Array<{ after?: unknown; filter?: unknown }> = [];
  mockRequest("GET", (path, query) => {
    if (path === "/api/v1/channels") return ok({ items: [ch], pagination: {} });
    if (path === "/api/v1/channels/ch_claude") return ok(ch);
    if (path === "/api/v1/channels/ch_claude/tools") return ok(tools);
    if (path === "/api/v1/channels/ch_claude/tasks") return ok({ items: [] });
    if (path === "/api/v1/local-agents") return ok({ items: [] });
    if (path === "/api/v1/channels/ch_claude/sessions") {
      sessionCalls.push({ after: query.after, filter: query.filter });
      if (query.filter) {
        return ok({
          items: [{ id: "ses_filtered", channelID: ch.id, name: "Morning repo session", content: "filtered", payload: { cwd: "/repo/morning" } }],
          pagination: { has_more_after: false },
        });
      }
      if (query.after === "cursor-2") {
        return ok({
          items: [{ id: "ses_raw_123", channelID: ch.id, name: "", content: "", payload: { cwd: "/repo/other" } }],
          pagination: { has_more_after: false },
        });
      }
      return ok({
        items: [{ id: "ses_1", channelID: ch.id, name: "First session", content: "hello", payload: { cwd: "/repo/morning" } }],
        pagination: { has_more_after: true, after_cursor: "cursor-2" },
      });
    }
    if (path === "/api/v1/channels/ch_claude/sessions/ses_filtered") {
      return ok({ id: "ses_filtered", channelID: ch.id, name: "Morning repo session", content: "filtered", payload: { cwd: "/repo/morning" } });
    }
    if (path === "/api/v1/channels/ch_claude/sessions/ses_filtered/messages") {
      return ok({ items: [], pagination: {} });
    }
    return unexpectedRequest("GET", path);
  });

  const { history } = mountWorkspace("/channels/ch_claude");
  const sidebar = await screen.findByRole("complementary", { name: chatText.conversations });
  await within(sidebar).findByText("First session");

  expect(screen.queryByRole("tab", { name: channelsText.directory })).toBeNull();
  expect(within(sidebar).queryByRole("navigation", { name: channelsText.channelViews })).toBeNull();

  fireEvent.click(within(sidebar).getByRole("button", { name: chatText.loadMoreSessions }));
  await within(sidebar).findByText(chatText.untitledConversation);
  expect(within(sidebar).queryByText("ses_raw_123")).toBeNull();
  expect(sessionCalls.at(-1)).toEqual({ after: "cursor-2", filter: undefined });

  fireEvent.click(within(sidebar).getByRole("button", { name: chatText.filters }));
  fireEvent.click(await screen.findByRole("button", { name: chatText.filterByDirectory }));
  fireEvent.click(await screen.findByRole("button", { name: /morning/ }));
  await within(sidebar).findByText("Morning repo session");
  expect(sessionCalls.at(-1)).toEqual({ after: undefined, filter: '{"cwd":"/repo/morning"}' });

  fireEvent.click(within(sidebar).getByRole("link", { name: /Morning repo session/ }));
  await waitFor(() => expect(history.location.pathname).toBe("/chat/ch_claude/ses_filtered"));
  expect(screen.getByRole("complementary", { name: chatText.conversations })).toBe(sidebar);
  expect(screen.queryByRole("textbox", { name: chatText.messageContent })).toBeNull();
  expect(await screen.findByText(chatText.readOnlyLocalSession)).toBeTruthy();
  expect(screen.getByText("/repo/morning")).toBeTruthy();

  const breadcrumb = screen.getByRole("navigation");
  fireEvent.click(within(breadcrumb).getByRole("link", { name: "Claude Code" }));
  await waitFor(() => expect(history.location.pathname).toBe("/channels/ch_claude"));
  expect(screen.getByRole("complementary", { name: chatText.conversations })).toBe(sidebar);
});

it("AC2: renders estimate activity dots, jumps to date D, relays seamlessly to end=D, and handles undeclared estimate cleanly", async () => {
  expect(pageEdges({ items: [], pagination: { has_more_before: false, has_more_after: true, after_cursor: "next" } }, { start: "2026-11-20" })).toEqual({
    older: { end: "2026-11-20" },
    newer: { start: "2026-11-20", end: undefined, after: "next" },
  });

  const ch: Channel = { id: "ch_im", type: "discord", name: "Team IM", online: true, morningID: "mo_1" };
  let estimateDeclared = true;
  const messageQueries: Array<Record<string, unknown>> = [];
  mockRequest("GET", (path, query) => {
    if (path === "/api/v1/channels") return ok({ items: [ch], pagination: {} });
    if (path === "/api/v1/channels/ch_im") return ok(ch);
    if (path === "/api/v1/channels/ch_im/tools") return ok({ online: true, items: [{ name: "message.send", readOnly: false }] });
    if (path === "/api/v1/channels/ch_im/sessions") return ok({ items: [{ id: "s1", channelID: ch.id, name: "Ops Room", content: "" }], pagination: {} });
    if (path === "/api/v1/channels/ch_im/sessions/s1") return ok({ id: "s1", channelID: ch.id, name: "Ops Room", content: "" });
    if (path === "/api/v1/channels/ch_im/sessions/s1/messages/estimate") {
      if (!estimateDeclared) return ok({ declared: false, items: [] });
      return ok({
        declared: true,
        g: "day",
        items: [{ start: "2026-11-15T00:00:00Z", end: "2026-11-16T00:00:00Z", messages: 4, textBytes: 40, types: { text: 4 } }],
      });
    }
    if (path === "/api/v1/channels/ch_im/sessions/s1/messages") {
      messageQueries.push(query);
      if (query.start === "2026-11-15") {
        return ok({
          items: [{ id: "m-nov15", channelID: ch.id, sessionID: "s1", type: "text", content: "Nov 15 message", time: "2026-11-15T08:00:00Z", isSelf: false }],
          pagination: { has_more_before: false, has_more_after: false },
        });
      }
      return ok({
        items: [{ id: "m-latest", channelID: ch.id, sessionID: "s1", type: "text", content: "Latest message", time: "2026-11-28T10:00:00Z", isSelf: false }],
        pagination: {},
      });
    }
    return unexpectedRequest("GET", path);
  });

  const { history } = mountWorkspace("/chat/ch_im/s1");
  await screen.findByText("Latest message");

  fireEvent.click(screen.getByRole("button", { name: chatText.findInConversation }));
  fireEvent.click(screen.getByRole("button", { name: chatText.date }));
  fireEvent.click(screen.getByRole("button", { name: chatText.previousMonth }));
  const dayButton = await waitFor(() => {
    const el = document.querySelector<HTMLButtonElement>('button[data-date="2026-11-15"]');
    expect(el?.dataset.hasMessages).toBe("true");
    return el!;
  });
  fireEvent.click(dayButton);

  await screen.findByText("Nov 15 message");
  expect(messageQueries.some((q) => q.start === "2026-11-15")).toBe(true);

  fireEvent.click(screen.getByRole("button", { name: chatText.backToLatestMessage }));
  await screen.findByText("Latest message");
  expect(history.location.search).toBe("");

  estimateDeclared = false;
  queryClient.removeQueries({ queryKey: ["message-estimate"] });
  fireEvent.click(screen.getByRole("button", { name: chatText.findInConversation }));
  fireEvent.click(screen.getByRole("button", { name: chatText.date }));
  expect(screen.queryByRole("alert")).toBeNull();
});

it("AC3: routes local Agent search to message.search, backed-up IM search to ?source=backup, and submits anchorMessageID on hover Reply", async () => {
  const imChannel: Channel = {
    id: "ch_im",
    type: "discord",
    name: "Backup IM",
    online: true,
    morningID: "mo_1",
    messageBackupEnabled: true,
    messageBackup: { status: "ready", messageCount: 12 },
  };
  const msg: Message = {
    id: "msg_target",
    channelID: imChannel.id,
    sessionID: "s1",
    senderID: "u_alice",
    senderName: "Alice",
    type: "text",
    content: "Please review budget",
    time: "2026-11-20T09:00:00Z",
    isSelf: false,
  };
  const messageGets: Array<Record<string, unknown>> = [];
  mockRequest("GET", (path, query) => {
    if (path === "/api/v1/channels") return ok({ items: [imChannel], pagination: {} });
    if (path === "/api/v1/channels/ch_im") return ok(imChannel);
    if (path === "/api/v1/channels/ch_im/tools") return ok({ online: true, items: [{ name: "message.send", readOnly: false }] });
    if (path === "/api/v1/channels/ch_im/contacts/u_alice") return ok({ id: "u_alice", name: "Alice" });
    if (path === "/api/v1/channels/ch_im/sessions") return ok({ items: [{ id: "s1", channelID: imChannel.id, name: "Finance", content: "" }], pagination: {} });
    if (path === "/api/v1/channels/ch_im/sessions/s1") return ok({ id: "s1", channelID: imChannel.id, name: "Finance", content: "" });
    if (path === "/api/v1/channels/ch_im/sessions/s1/messages") {
      messageGets.push(query);
      if (query.keyword) {
        expect(query.source).toBe("backup");
        return ok({ items: [msg], pagination: {} }, { "X-Morning-Source": "backup" });
      }
      return ok({ items: [msg], pagination: {} });
    }
    return unexpectedRequest("GET", path);
  });
  const postSend = replyTo("POST", "/api/v1/channels/ch_im/messages", { messages: [] });

  mountWorkspace("/chat/ch_im/s1");
  await screen.findByText("Please review budget");

  fireEvent.click(screen.getByRole("button", { name: chatText.findInConversation }));
  const searchInput = await screen.findByRole("searchbox", { name: chatText.searchMessages });
  fireEvent.change(searchInput, { target: { value: "budget" } });
  fireEvent.submit(searchInput.closest("form")!);
  await waitFor(() => expect(messageGets.some((q) => q.source === "backup" && q.keyword === "budget")).toBe(true));

  const targetRow = document.querySelector('[data-mid="msg_target"]') as HTMLElement;
  fireEvent.mouseEnter(within(targetRow).getByText("Please review budget"));
  fireEvent.click(within(targetRow).getByRole("button", { name: chatText.reply }));
  expect(await screen.findByText(/Replying to Alice/)).toBeTruthy();

  const composer = screen.getByRole<HTMLTextAreaElement>("textbox", { name: chatText.messageContent });
  fireEvent.change(composer, { target: { value: "Approved!" } });
  fireEvent.click(screen.getByRole("button", { name: chatText.send }));
  await waitFor(() => expect(postSend).toHaveBeenCalledWith("/api/v1/channels/{channelID}/messages", {
    params: { path: { channelID: "ch_im" } },
    body: { sessionID: "s1", anchorMessageID: "msg_target", contents: [{ type: "text", content: "Approved!" }] },
  }));
  await waitFor(() => expect(screen.queryByText(/Replying to Alice/)).toBeNull());
});

it("invokes message.search for a local Agent and hides search when the Channel has neither a search tool nor a backup", async () => {
  const agentChannel: Channel = { id: "ch_codex", type: "codex", name: "Codex", online: true, morningID: "mo_1" };
  const hit: Message = { id: "m_hit", channelID: agentChannel.id, sessionID: "s_agent", type: "text", content: "found needle", time: "2026-11-22T10:00:00Z", isSelf: false };
  mockRequest("GET", (path) => {
    if (path === "/api/v1/channels") return ok({ items: [agentChannel], pagination: {} });
    if (path === "/api/v1/channels/ch_codex") return ok(agentChannel);
    if (path === "/api/v1/channels/ch_codex/tools") return ok({ online: true, items: [
      {
        name: "search",
        readOnly: true,
        inputSchema: jsonObject({ type: "object", properties: { pattern: { type: "string" } }, required: ["pattern"] }),
      },
      {
        name: "message.search",
        readOnly: true,
        inputSchema: jsonObject({
          type: "object",
          properties: { sessionID: { type: "string" }, keyword: { type: "string" }, limit: { type: "integer" } },
          required: ["keyword"],
          additionalProperties: false,
        }),
      },
    ] });
    if (path === "/api/v1/channels/ch_codex/sessions") return ok({ items: [{ id: "s_agent", channelID: agentChannel.id, name: "Refactor", content: "" }], pagination: {} });
    if (path === "/api/v1/channels/ch_codex/sessions/s_agent") return ok({ id: "s_agent", channelID: agentChannel.id, name: "Refactor", content: "" });
    if (path === "/api/v1/channels/ch_codex/sessions/s_agent/messages") return ok({ items: [hit], pagination: {} });
    if (path === "/api/v1/channels/ch_codex/sessions/s_agent/messages/m_hit") return ok(hit);
    return unexpectedRequest("GET", path);
  });
  const callTool = replyTo("POST", "/api/v1/channels/ch_codex/call", { result: { items: [hit] } });

  const { history } = mountWorkspace("/chat/ch_codex/s_agent");
  await screen.findByText("found needle");

  fireEvent.click(await screen.findByRole("button", { name: chatText.findInConversation }));
  const searchInput = await screen.findByRole("searchbox", { name: chatText.searchMessages });
  fireEvent.change(searchInput, { target: { value: "needle" } });
  fireEvent.submit(searchInput.closest("form")!);

  await waitFor(() => expect(callTool).toHaveBeenCalledWith("/api/v1/channels/{channelID}/call", {
    params: { path: { channelID: "ch_codex" } },
    body: { name: "message.search", arguments: { sessionID: "s_agent", keyword: "needle", limit: 30 }, stream: false },
  }));

  const hitBtn = await screen.findByRole("button", { name: /found needle/ });
  fireEvent.click(hitBtn);
  await waitFor(() => expect(history.location.search).toContain("message=m_hit"));
  expect(history.location.search).toContain("at=2026-11-22T10%3A00%3A00Z");

  cleanup();
  queryClient.clear();

  const plainChannel: Channel = { id: "ch_plain", type: "discord", name: "Plain IM", online: true, morningID: "mo_1", messageBackupEnabled: false };
  mockRequest("GET", (path) => {
    if (path === "/api/v1/channels") return ok({ items: [plainChannel], pagination: {} });
    if (path === "/api/v1/channels/ch_plain") return ok(plainChannel);
    if (path === "/api/v1/channels/ch_plain/tools") return ok({ online: true, items: [{ name: "message.send", readOnly: false }] });
    if (path === "/api/v1/channels/ch_plain/sessions") return ok({ items: [{ id: "s_plain", channelID: plainChannel.id, name: "General", content: "" }], pagination: {} });
    if (path === "/api/v1/channels/ch_plain/sessions/s_plain") return ok({ id: "s_plain", channelID: plainChannel.id, name: "General", content: "" });
    if (path === "/api/v1/channels/ch_plain/sessions/s_plain/messages") return ok({ items: [], pagination: {} });
    return unexpectedRequest("GET", path);
  });

  const plainCall = replyTo("POST", "/api/v1/channels/ch_plain/call", { result: { items: [] } });
  plainCall.mockClear();
  mountWorkspace("/chat/ch_plain/s_plain");
  await screen.findByText(chatText.noMessagesYet);
  fireEvent.click(screen.getByRole("button", { name: chatText.findInConversation }));
  const disabledSearch = screen.getByRole<HTMLInputElement>("searchbox", { name: chatText.searchMessages });
  expect(disabledSearch.disabled).toBe(true);
  expect(disabledSearch.placeholder).toBe(chatText.fullTextSearchUnavailable);
  fireEvent.submit(disabledSearch.closest("form")!);
  expect(plainCall).not.toHaveBeenCalled();
});

it.each([true, false])("keeps find button visible and scopes keyword search when sessionID is required: %s", (required) => {
  const channel: Channel = { id: "ch_1", morningID: "mo_1", type: "example", online: true };
  const tools = [{ name: "search", readOnly: true, inputSchema: jsonObject({
    type: "object",
    properties: { query: { type: "string" }, sessionID: { type: "string" } },
    required: required ? ["query", "sessionID"] : ["query"],
    additionalProperties: false,
  }) }];
  const onToggle = vi.fn();
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { rerender } = render(
    <QueryClientProvider client={qc}>
      <SessionFindButton open={false} onToggle={onToggle} />
      <SessionFindBar channel={channel} tools={tools} open onSelectHit={() => {}} onClose={() => {}} />
    </QueryClientProvider>,
  );
  const findBtn = screen.getByRole("button", { name: chatText.findInConversation });
  expect(findBtn).toBeTruthy();
  expect(screen.getByRole<HTMLInputElement>("searchbox", { name: chatText.searchMessages }).disabled).toBe(required);

  rerender(
    <QueryClientProvider client={qc}>
      <SessionFindButton open={false} onToggle={onToggle} />
      <SessionFindBar channel={channel} sessionID="s1" tools={tools} open onSelectHit={() => {}} onClose={() => {}} />
    </QueryClientProvider>,
  );
  expect(screen.getByRole<HTMLInputElement>("searchbox", { name: chatText.searchMessages }).disabled).toBe(false);
  fireEvent.click(screen.getByRole("button", { name: chatText.findInConversation }));
  expect(onToggle).toHaveBeenCalledOnce();
});

it("C3: Settings -> Channels generates an external Channel registration key inline", async () => {
  vi.spyOn(client, "GET").mockImplementation(((path: string) => {
    if (path === "/api/v1/local-agents") return Promise.resolve(ok({ items: [] }));
    return Promise.resolve(ok({ items: [], pagination: {} }));
  }) as never);
  const postKey = vi.spyOn(client, "POST").mockResolvedValue(ok({ id: "ak_1", key: "sk-generated-channel-key" }) as never);

  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute({ component: () => <ChannelsPanel /> });
  const router = createRouter({ routeTree: root, history: createMemoryHistory() });
  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );

  fireEvent.click(await screen.findByRole("button", { name: channelsText.connectExternalChannel }));
  fireEvent.click(screen.getByRole("button", { name: channelsText.generateRegistrationKey }));
  expect(await screen.findByText("sk-generated-channel-key")).toBeTruthy();
  expect(postKey).toHaveBeenCalledWith("/api/v1/apikeys", expect.objectContaining({
    body: expect.objectContaining({ channelAccess: true, allChannels: false, admin: false }),
  }));
});

it("registers closeDrawer on SubnavToggle so narrow mobile primary navigation closes the Channel sessions drawer", async () => {
  const ch: Channel = { id: "ch_narrow", type: "discord", name: "Narrow IM", online: true, morningID: "mo_1" };
  mockRequest("GET", (path) => {
    if (path === "/api/v1/channels") return ok({ items: [ch], pagination: {} });
    if (path === "/api/v1/channels/ch_narrow") return ok(ch);
    if (path === "/api/v1/channels/ch_narrow/tools") return ok({ online: true, items: [{ name: "session.list", readOnly: true }] });
    if (path === "/api/v1/channels/ch_narrow/tasks") return ok({ items: [] });
    if (path === "/api/v1/channels/ch_narrow/sessions") return ok({ items: [{ id: "s1", channelID: ch.id, name: "Ops Room", content: "" }], pagination: {} });
    return unexpectedRequest("GET", path);
  });

  vi.spyOn(window, "matchMedia").mockImplementation((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  }) as unknown as MediaQueryList);

  let registered: SubnavToggle | undefined;
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const ws = createRoute({ getParentRoute: () => root, id: "channel-workspace", component: ChannelWorkspace });
  const overview = createRoute({
    getParentRoute: () => ws,
    path: "/channels/$channelID",
    staticData: { channelSubnav: "view" as const },
    component: ChannelDetailPage,
  });
  const router = createRouter({
    routeTree: root.addChildren([ws.addChildren([overview])]),
    history: createMemoryHistory({ initialEntries: ["/channels/ch_narrow"] }),
  });

  render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RegisterSubnavToggleContext.Provider value={(control) => { registered = control; }}>
          <RouterProvider router={router} />
        </RegisterSubnavToggleContext.Provider>
      </TooltipProvider>
    </QueryClientProvider>,
  );

  await waitFor(() => expect(registered?.closeDrawer).toBeTypeOf("function"));
  expect(registered?.open).toBe(false);
  expect(screen.queryByRole("dialog", { name: chatText.conversations })).toBeNull();

  registered!.toggle();
  await screen.findByRole("dialog", { name: chatText.conversations });
  await waitFor(() => expect(registered?.open).toBe(true));

  fireEvent.keyDown(window, { key: "Escape", isComposing: true });
  expect(screen.getByRole("dialog", { name: chatText.conversations })).toBeTruthy();

  registered!.closeDrawer!();
  await waitFor(() => expect(screen.queryByRole("dialog", { name: chatText.conversations })).toBeNull());
  await waitFor(() => expect(registered?.open).toBe(false));
});

it("AC-1: omits SessionSidebar, skips /sessions requests, and registers no subnav toggle for a tool-only Channel", async () => {
  const toolOnly: Channel = { id: "ch_rpa", type: "rpa-node", name: "RPA Node", online: true, morningID: "mo_1", messageBackupEnabled: false };
  const requestedPaths: string[] = [];
  mockRequest("GET", (path) => {
    requestedPaths.push(path);
    if (path === "/api/v1/channels") return ok({ items: [toolOnly], pagination: {} });
    if (path === "/api/v1/channels/ch_rpa") return ok(toolOnly);
    if (path === "/api/v1/channels/ch_rpa/tools") {
      return ok({
        online: true,
        items: [
          { name: "channel.info", readOnly: true },
          { name: "rpa.click", readOnly: false },
        ],
      });
    }
    if (path === "/api/v1/channels/ch_rpa/tasks") return ok({ items: [] });
    if (path === "/api/v1/channels/ch_rpa/sessions") {
      return { error: { code: "channel.tool_not_found", message: "session.list not supported" }, response: new Response(null, { status: 404 }) };
    }
    return unexpectedRequest("GET", path);
  });

  let registered: SubnavToggle | undefined = { label: () => "sentinel", open: false, toggle: () => {} };
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const ws = createRoute({ getParentRoute: () => root, id: "channel-workspace", component: ChannelWorkspace });
  const overview = createRoute({
    getParentRoute: () => ws,
    path: "/channels/$channelID",
    staticData: { channelSubnav: "view" as const },
    component: ChannelDetailPage,
  });
  const router = createRouter({
    routeTree: root.addChildren([ws.addChildren([overview])]),
    history: createMemoryHistory({ initialEntries: ["/channels/ch_rpa"] }),
  });

  render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RegisterSubnavToggleContext.Provider value={(control) => { registered = control; }}>
          <RouterProvider router={router} />
        </RegisterSubnavToggleContext.Provider>
      </TooltipProvider>
    </QueryClientProvider>,
  );

  await screen.findByText(channelsText.toolOnlyOverviewHint);
  await waitFor(() => expect(requestedPaths).toContain("/api/v1/channels/ch_rpa/tools"));
  expect(screen.queryByRole("complementary", { name: chatText.conversations })).toBeNull();
  expect(requestedPaths).not.toContain("/api/v1/channels/ch_rpa/sessions");
  expect(registered).toBeUndefined();
  expect(screen.queryByRole("alert")).toBeNull();
});

it("AC-2 offline backup: keeps SessionSidebar mounted when an offline Channel has messageBackupEnabled", async () => {
  const offlineBackedUp: Channel = {
    id: "ch_bak",
    type: "discord",
    name: "Archived IM",
    online: false,
    morningID: "mo_1",
    messageBackupEnabled: true,
    messageBackup: { status: "ready", sessions: 2, messageCount: 25 },
  };
  mockRequest("GET", (path) => {
    if (path === "/api/v1/channels") return ok({ items: [offlineBackedUp], pagination: {} });
    if (path === "/api/v1/channels/ch_bak") return ok(offlineBackedUp);
    if (path === "/api/v1/channels/ch_bak/sessions") {
      return ok({ items: [{ id: "ses_bak", channelID: offlineBackedUp.id, name: "Backed-up Room", content: "hi" }], pagination: {} });
    }
    return unexpectedRequest("GET", path);
  });

  mountWorkspace("/channels/ch_bak");
  const sidebar = await screen.findByRole("complementary", { name: chatText.conversations });
  await within(sidebar).findByText("Backed-up Room");
  expect(screen.getByText(channelsText.whileTheAccountIsOffline)).toBeTruthy();
});

it("M1: skips SessionSidebar and /sessions for an online tool-only Channel even when messageBackupEnabled is true, while keeping BackupCard on /info", async () => {
  const onlineBackedUpTool: Channel = {
    id: "ch_rpa_bak",
    type: "rpa-node",
    name: "RPA With Stale Backup",
    online: true,
    morningID: "mo_1",
    messageBackupEnabled: true,
    messageBackup: { status: "ready", sessions: 2, messageCount: 12 },
  };
  const requestedPaths: string[] = [];
  mockRequest("GET", (path) => {
    requestedPaths.push(path);
    if (path === "/api/v1/channels") return ok({ items: [onlineBackedUpTool], pagination: {} });
    if (path === "/api/v1/channels/ch_rpa_bak") return ok(onlineBackedUpTool);
    if (path === "/api/v1/channels/ch_rpa_bak/tools") {
      return ok({ online: true, items: [{ name: "channel.info", readOnly: true }, { name: "rpa.click", readOnly: false }] });
    }
    if (path === "/api/v1/channels/ch_rpa_bak/tasks") return ok({ items: [] });
    if (path === "/api/v1/channels/ch_rpa_bak/access") return ok({ items: [] });
    if (path === "/api/v1/channels/ch_rpa_bak/sessions") {
      return { error: { code: "channel.tool_not_found", message: "session.list not supported" }, response: new Response(null, { status: 404 }) };
    }
    return unexpectedRequest("GET", path);
  });

  mountWorkspace("/channels/ch_rpa_bak/info");
  await screen.findByText(channelsText.noTasks);
  await waitFor(() => expect(requestedPaths).toContain("/api/v1/channels/ch_rpa_bak/tools"));
  expect(screen.queryByRole("complementary", { name: chatText.conversations })).toBeNull();
  expect(requestedPaths).not.toContain("/api/v1/channels/ch_rpa_bak/sessions");
  expect(screen.getByText(channelsText.messageBackup)).toBeTruthy();
  expect(screen.queryByRole("alert")).toBeNull();
});

it("preserves session filters across platform subpages (/channels/x -> /channels/x/tools -> /channels/x)", async () => {
  const ch: Channel = { id: "ch_codex", type: "codex", name: "Codex", online: true, morningID: "mo_1" };
  const tools: Schemas["http.ChannelToolSpecsResp"] = {
    online: true,
    items: [
      {
        name: "session.list",
        readOnly: true,
        inputSchema: jsonObject({
          type: "object",
          properties: {
            filter: {
              type: "object",
              properties: { cwd: { type: "string", minLength: 1 } },
            },
          },
        }),
      },
      { name: "message.list", readOnly: true },
    ],
  };
  mockRequest("GET", (path, query) => {
    if (path === "/api/v1/channels") return ok({ items: [ch], pagination: {} });
    if (path === "/api/v1/channels/ch_codex") return ok(ch);
    if (path === "/api/v1/channels/ch_codex/tools") return ok(tools);
    if (path === "/api/v1/channels/ch_codex/tasks") return ok({ items: [] });
    if (path === "/api/v1/local-agents") return ok({ items: [] });
    if (path === "/api/v1/channels/ch_codex/sessions") {
      const hasFilter = typeof query.filter === "string" && query.filter.includes("/repo");
      return ok({ items: [{ id: hasFilter ? "s_filtered" : "s_all", channelID: ch.id, name: hasFilter ? "Filtered Repo" : "All Sessions", content: "" }], pagination: {} });
    }
    return unexpectedRequest("GET", path);
  });

  const { history } = mountWorkspace("/channels/ch_codex");
  const sidebar = await screen.findByRole("complementary", { name: chatText.conversations });
  await within(sidebar).findByText("All Sessions");

  fireEvent.click(within(sidebar).getByRole("button", { name: chatText.filters }));
  fireEvent.click(await screen.findByRole("button", { name: chatText.filterByDirectory }));
  fireEvent.change(screen.getByPlaceholderText(chatText.enterDirectoryPath), { target: { value: "/repo" } });
  fireEvent.click(screen.getByRole("button", { name: chatText.apply }));
  await within(sidebar).findByText("Filtered Repo");

  history.push("/channels/ch_codex/tools");
  await screen.findByRole("complementary", { name: channelsText.tools });

  history.push("/channels/ch_codex");
  const restoredSidebar = await screen.findByRole("complementary", { name: chatText.conversations });
  await within(restoredSidebar).findByText("Filtered Repo");
});

it("AC-2: hands full canvas below 44px topbar to custom ui.manifest.ui Channel with zero host 2nd-level sidebar, ignores ?tab=directory, and keeps /tools sidebar", async () => {
  const ch: Channel = {
    id: "ch_dc",
    type: "discord",
    name: "Discord",
    online: true,
    morningID: "mo_1",
    uiManifest: {
      ui: {
        document: "media://ch_dc/index.html",
        sha256: "1".repeat(64),
        bridge: 1,
        title: "Discord Workspace",
      },
    },
  };
  const requestedPaths: string[] = [];
  mockRequest("GET", (path) => {
    requestedPaths.push(path);
    if (path === "/api/v1/channels") return ok({ items: [ch], pagination: {} });
    if (path === "/api/v1/channels/ch_dc") return ok(ch);
    if (path === "/api/v1/channels/ch_dc/tools") {
      return ok({
        online: true,
        items: [
          { name: "session.list", readOnly: true },
          { name: "message.list", readOnly: true },
          { name: "sync.pull", readOnly: true },
          { name: "contact.get", readOnly: true },
          { name: "group.get", readOnly: true },
          { name: "discord.finder.specs", readOnly: true },
        ],
      });
    }
    return unexpectedRequest("GET", path);
  });

  let registered: SubnavToggle | undefined = { label: () => "sentinel", open: false, toggle: () => {} };
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const ws = createRoute({ getParentRoute: () => root, id: "channel-workspace", component: ChannelWorkspace });
  const overview = createRoute({
    getParentRoute: () => ws,
    path: "/channels/$channelID",
    staticData: { channelSubnav: "view" as const },
    component: ChannelDetailPage,
  });
  const toolsRoute = createRoute({
    getParentRoute: () => ws,
    path: "/channels/$channelID/tools",
    staticData: { channelSubnav: "tools" as const },
    component: ChannelToolsPage,
  });
  const history = createMemoryHistory({ initialEntries: ["/channels/ch_dc"] });
  const router = createRouter({
    routeTree: root.addChildren([ws.addChildren([overview, toolsRoute])]),
    history,
  });

  render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RegisterSubnavToggleContext.Provider value={(control) => { registered = control; }}>
          <RouterProvider router={router} />
        </RegisterSubnavToggleContext.Provider>
      </TooltipProvider>
    </QueryClientProvider>,
  );

  expect(await screen.findByTitle("Discord Workspace channel view")).toBeTruthy();
  expect(screen.getByRole("heading", { level: 1, name: "Discord" })).toBeTruthy();
  expect(screen.getByRole("button", { name: shellText("ShellPageActions") })).toBeTruthy();
  await waitFor(() => expect(requestedPaths).toContain("/api/v1/channels/ch_dc/tools"));
  expect(screen.queryByRole("complementary")).toBeNull();
  expect(screen.queryByRole("navigation", { name: channelsText.channelViews })).toBeNull();
  expect(registered).toBeUndefined();
  expect(requestedPaths).not.toContain("/api/v1/channels/ch_dc/sessions");

  history.push("/channels/ch_dc?tab=directory");
  await waitFor(() => expect(history.location.href).toBe("/channels/ch_dc?tab=directory"));
  expect(await screen.findByTitle("Discord Workspace channel view")).toBeTruthy();
  expect(screen.queryByRole("complementary")).toBeNull();
  expect(screen.queryByRole("alert")).toBeNull();
  expect(registered).toBeUndefined();

  history.push("/channels/ch_dc/tools");
  const toolsSidebar = await screen.findByRole("complementary", { name: channelsText.tools });
  expect(await within(toolsSidebar).findByText("discord.finder.specs")).toBeTruthy();
  await waitFor(() => expect(registered?.label()).toBe(channelsText.toggleTools));
});

it("disables writable tools and hides account names form for a read-only scoped API key", async () => {
  const ch: Channel = { id: "ch_ro", type: "rpa", name: "Scoped RPA", online: true, morningID: "mo_1" };
  mockRequest("GET", (path) => {
    if (path === "/api/v1/channels") return ok({ items: [ch], pagination: {} });
    if (path === "/api/v1/channels/ch_ro") return ok(ch);
    if (path === "/api/v1/channels/ch_ro/tasks") return ok({ items: [] });
    if (path === "/api/v1/channels/ch_ro/tools") {
      return ok({ online: true, items: [{ name: "rpa.click", readOnly: false, inputSchema: jsonObject({ type: "object", properties: {} }) }] });
    }
    return unexpectedRequest("GET", path);
  });

  const { history } = mountWorkspace("/channels/ch_ro/info", false, ["ch_ro"]);
  await screen.findByText(channelsText.noTasks);
  expect(screen.queryByText(channelsText.basicInfoSection)).toBeNull();

  history.push("/channels/ch_ro/tools?tool=rpa.click");
  await screen.findByText(channelsText.writeToolRequiresWritePermission);
  const runBtn = screen.getByRole<HTMLButtonElement>("button", { name: channelsText.run });
  expect(runBtn.disabled).toBe(true);
});

it("PR-4 AC-12/13/14: remembers last session across Chats <-> Contacts, applies contact filter on View sessions, and supports admin People archiving", async () => {
  const im: Channel = { id: "ch_im", type: "discord", name: "Discord", online: true, morningID: "mo_1" };
  const tools: Schemas["http.ChannelToolSpecsResp"] = {
    online: true,
    items: [
      {
        name: "session.list",
        readOnly: true,
        inputSchema: jsonObject({
          type: "object",
          properties: {
            filter: {
              type: "object",
              properties: { contactID: { type: "string" }, groupID: { type: "string" } },
            },
          },
        }),
      },
      { name: "message.list", readOnly: true },
      { name: "contact.get", readOnly: true },
      { name: "group.get", readOnly: true },
    ],
  };
  mockRequest("GET", (path, query) => {
    if (path === "/api/v1/channels") return ok({ items: [im], pagination: {} });
    if (path === "/api/v1/channels/ch_im") return ok(im);
    if (path === "/api/v1/channels/ch_im/tools") return ok(tools);
    if (path === "/api/v1/channels/ch_im/tasks") return ok({ items: [] });
    if (path === "/api/v1/channels/ch_im/sessions") {
      const filtered = typeof query.filter === "string" && query.filter.includes("c_zhang");
      return ok({
        items: [{ id: filtered ? "s_zhang" : "s1", channelID: im.id, name: filtered ? "Zhang Chat" : "General Room", content: "" }],
        pagination: {},
      });
    }
    if (path === "/api/v1/channels/ch_im/sessions/s1") return ok({ id: "s1", channelID: im.id, name: "General Room", content: "" });
    if (path === "/api/v1/channels/ch_im/sessions/s1/messages") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/channels/ch_im/groups") return ok({ items: [{ id: "g1", name: "Product Group" }], total: 1, pagination: {} });
    if (path === "/api/v1/channels/ch_im/contacts") return ok({ items: [{ id: "c_zhang", name: "Zhang San", remark: "PM" }], total: 1, pagination: {} });
    if (path === "/api/v1/channels/ch_im/contacts/c_zhang") return ok({ id: "c_zhang", name: "Zhang San", remark: "PM", signature: "Ship it" });
    return unexpectedRequest("GET", path);
  });

  const { history } = mountWorkspace("/chat/ch_im/s1", true);
  const switcher = await screen.findByRole("navigation", { name: channelsText.channelViews });
  expect(within(switcher).getByRole("link", { name: channelsText.chatsMode }).getAttribute("aria-current")).toBe("page");

  fireEvent.click(within(switcher).getByRole("link", { name: channelsText.contactsMode }));
  await waitFor(() => expect(history.location.href).toBe("/channels/ch_im?tab=directory"));
  const dirSidebar = await screen.findByRole("complementary", { name: channelsText.directory });
  fireEvent.click(await within(dirSidebar).findByRole("link", { name: /Zhang San/ }));
  await waitFor(() => expect(history.location.href).toBe("/channels/ch_im?tab=directory&contact=c_zhang"));
  expect(await screen.findByText("Ship it")).toBeTruthy();
  expect(screen.queryByRole("button", { name: /归入档案|Add to People/i })).toBeNull();

  fireEvent.click(within(dirSidebar).getByRole("link", { name: channelsText.chatsMode }));
  await waitFor(() => expect(history.location.pathname).toBe("/chat/ch_im/s1"));

  fireEvent.click(screen.getByRole("link", { name: channelsText.contactsMode }));
  await waitFor(() => expect(history.location.href).toBe("/channels/ch_im?tab=directory&contact=c_zhang"));
  fireEvent.click(await screen.findByRole("button", { name: channelsText.viewSessions }));
  await waitFor(() => expect(history.location.href).toBe("/channels/ch_im"));
  const sessionSidebar = await screen.findByRole("complementary", { name: chatText.conversations });
  expect(await within(sessionSidebar).findByText("Zhang Chat")).toBeTruthy();
  expect(within(sessionSidebar).getByText(`${chatText.filterByContact}: Zhang San`)).toBeTruthy();
});

it("PR-4 AC-15 & AC-20: mounts DirectoryList without switcher for directory-only Channel and hides archive for non-admin", async () => {
  const dirOnly: Channel = { id: "ch_dir", type: "crm", name: "CRM Directory", online: true, morningID: "mo_1" };
  mockRequest("GET", (path) => {
    if (path === "/api/v1/channels") return ok({ items: [dirOnly], pagination: {} });
    if (path === "/api/v1/channels/ch_dir") return ok(dirOnly);
    if (path === "/api/v1/channels/ch_dir/tools") return ok({ online: true, items: [{ name: "contact.get", readOnly: true }] });
    if (path === "/api/v1/channels/ch_dir/tasks") return ok({ items: [] });
    if (path === "/api/v1/channels/ch_dir/contacts") return ok({ items: [{ id: "c1", name: "Dana" }], total: 1, pagination: {} });
    if (path === "/api/v1/channels/ch_dir/contacts/c1") return ok({ id: "c1", name: "Dana", signature: "Account Lead" });
    if (path === "/api/v1/views/plugins") return ok({ items: [] });
    return unexpectedRequest("GET", path);
  });

  mountWorkspace("/channels/ch_dir", false, ["ch_dir"]);
  const sidebar = await screen.findByRole("complementary", { name: channelsText.directory });
  expect(screen.queryByRole("navigation", { name: channelsText.channelViews })).toBeNull();
  fireEvent.click(await within(sidebar).findByRole("link", { name: /Dana/ }));
  expect(await screen.findByText("Account Lead")).toBeTruthy();
  expect(screen.queryByRole("button", { name: /归入档案|Add to People/i })).toBeNull();
});

it("PR-4 AC-18: keeps narrow drawer open when switching modes and closes drawer on group selection", async () => {
  const im: Channel = { id: "ch_im_narrow", type: "discord", name: "Discord", online: true, morningID: "mo_1" };
  mockRequest("GET", (path) => {
    if (path === "/api/v1/channels") return ok({ items: [im], pagination: {} });
    if (path === "/api/v1/channels/ch_im_narrow") return ok(im);
    if (path === "/api/v1/channels/ch_im_narrow/tools") {
      return ok({ online: true, items: [{ name: "session.list", readOnly: true }, { name: "group.get", readOnly: true }] });
    }
    if (path === "/api/v1/channels/ch_im_narrow/tasks") return ok({ items: [] });
    if (path === "/api/v1/channels/ch_im_narrow/sessions") return ok({ items: [{ id: "s1", channelID: im.id, name: "Lobby", content: "" }], pagination: {} });
    if (path === "/api/v1/channels/ch_im_narrow/groups") return ok({ items: [{ id: "g_eng", name: "Eng Group" }], total: 1, pagination: {} });
    if (path === "/api/v1/channels/ch_im_narrow/groups/g_eng") return ok({ id: "g_eng", name: "Eng Group", announcement: "Ship PR-4" });
    if (path === "/api/v1/channels/ch_im_narrow/groups/g_eng/members") return ok({ items: [], total: 0, pagination: {} });
    return unexpectedRequest("GET", path);
  });
  vi.spyOn(window, "matchMedia").mockImplementation((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  }) as unknown as MediaQueryList);

  let registered: SubnavToggle | undefined;
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const ws = createRoute({ getParentRoute: () => root, id: "channel-workspace", component: ChannelWorkspace });
  const overview = createRoute({
    getParentRoute: () => ws,
    path: "/channels/$channelID",
    staticData: { channelSubnav: "view" as const },
    component: ChannelDetailPage,
  });
  const router = createRouter({
    routeTree: root.addChildren([ws.addChildren([overview])]),
    history: createMemoryHistory({ initialEntries: ["/channels/ch_im_narrow"] }),
  });

  render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RegisterSubnavToggleContext.Provider value={(control) => { registered = control; }}>
          <RouterProvider router={router} />
        </RegisterSubnavToggleContext.Provider>
      </TooltipProvider>
    </QueryClientProvider>,
  );

  await waitFor(() => expect(registered?.label()).toBe(channelsText.toggleList));
  registered!.toggle();
  const drawer = await screen.findByRole("dialog", { name: chatText.conversations });

  fireEvent.click(within(drawer).getByRole("link", { name: channelsText.contactsMode }));
  const dirDrawer = await screen.findByRole("dialog", { name: channelsText.directory });
  expect(dirDrawer).toBeTruthy();

  fireEvent.click(await within(dirDrawer).findByRole("link", { name: /Eng Group/ }));
  await waitFor(() => expect(screen.queryByRole("dialog", { name: channelsText.directory })).toBeNull());
  expect(await screen.findByText("Ship PR-4")).toBeTruthy();
});

it("shows docked tools sidebar for an offline Channel with persisted snapshot tools, lets users open tool details, and disables Run", async () => {
  const offlineChannel: Channel = { id: "ch_off_snap", type: "calendar", name: "Work Calendar", online: false, morningID: "mo_1" };
  mockRequest("GET", (path) => {
    if (path === "/api/v1/channels") return ok({ items: [offlineChannel], pagination: {} });
    if (path === "/api/v1/channels/ch_off_snap") return ok(offlineChannel);
    if (path === "/api/v1/channels/ch_off_snap/tools") {
      return ok({
        online: false,
        items: [
          {
            name: "calendar.create_event",
            description: "Create calendar event",
            readOnly: true,
            inputSchema: jsonObject({ type: "object", properties: { title: { type: "string" } } }),
          },
          { name: "message.send", description: "Send message", readOnly: false },
        ],
      });
    }
    return unexpectedRequest("GET", path);
  });

  const { history } = mountWorkspace("/channels/ch_off_snap/tools");
  const toolsSidebar = await screen.findByRole("complementary", { name: channelsText.tools });
  expect(within(toolsSidebar).getByText(channelsText.channelOffline)).toBeTruthy();
  const toolLink = await within(toolsSidebar).findByRole("link", { name: /calendar\.create_event/ });
  expect(within(toolsSidebar).getByRole("link", { name: /message\.send/ })).toBeTruthy();

  fireEvent.click(toolLink);
  await waitFor(() => expect(history.location.href).toBe("/channels/ch_off_snap/tools?tool=calendar.create_event"));
  expect(await screen.findByRole("heading", { level: 2, name: "calendar.create_event" })).toBeTruthy();
  expect(screen.getByText(channelsText.offlineSnapshotHint)).toBeTruthy();
  const runBtn = screen.getByRole<HTMLButtonElement>("button", { name: channelsText.run });
  expect(runBtn.disabled).toBe(true);
});

it("omits docked tools sidebar and shows offline empty state when an offline Channel has no snapshot", async () => {
  const offlineEmpty: Channel = { id: "ch_off_empty", type: "slack", name: "Offline Slack", online: false, morningID: "mo_1" };
  mockRequest("GET", (path) => {
    if (path === "/api/v1/channels") return ok({ items: [offlineEmpty], pagination: {} });
    if (path === "/api/v1/channels/ch_off_empty") return ok(offlineEmpty);
    if (path === "/api/v1/channels/ch_off_empty/tools") {
      return ok({ online: false, items: [] });
    }
    return unexpectedRequest("GET", path);
  });

  mountWorkspace("/channels/ch_off_empty/tools");
  expect(await screen.findByText(channelsText.toolsShowWhileTheAccountIsOnline)).toBeTruthy();
  expect(screen.queryByRole("complementary", { name: channelsText.tools })).toBeNull();
});
