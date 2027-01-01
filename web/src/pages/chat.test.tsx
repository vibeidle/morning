// @vitest-environment jsdom
import { assistantText } from "@/locales/assistant";
import { channelsText } from "@/locales/channels";
import { chatText } from "@/locales/chat";
import { eventsText } from "@/locales/events";
import { formatMessage } from "@/locales/format-message";
import { shared } from "@/locales/shared";
import { chooseLocale } from "@/locales/locale-state";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { toast } from "sonner";
import { TooltipProvider } from "@/components/ui/menu";
import { client, jsonObject, type Message, type Schemas } from "@/lib/api";
import { messagesKey, type MessagePages } from "@/lib/chat-history";
import { chatSearch } from "@/lib/chat-link";
import { channelKeys } from "@/lib/channels";
import { events, type CloudEvent } from "@/lib/events";
import { mockRequest, replyTo, unexpectedRequest } from "@/test/api-fixture";
import ChatPage, { Conversation } from "./chat";

beforeEach(() => chooseLocale("zh-Hans"));

// jsdom lays nothing out and lacks the observers the transcript uses.
vi.hoisted(() => {
  window.scrollTo = (() => {}) as typeof window.scrollTo;
  window.matchMedia = ((query: string) => ({
    matches: query.includes("reduce"),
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

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });
const channelPath = "/api/v1/channels/ch_1";
const sessionsPath = `${channelPath}/sessions`;
const sessionPath = `${sessionsPath}/room`;
const messagesPath = `${sessionPath}/messages`;

const channel = { id: "ch_1", type: "example", name: "工作号", online: true };
/** channelOnline is what the next channel read returns; a status event triggers that read. */
let channelOnline: boolean;
let channelRemote: boolean;
let channelTools: Schemas["http.ChannelToolSpecsResp"];
let toolsResponse: (() => Promise<ReturnType<typeof ok>>) | undefined;
const session = { id: "room", channelID: "ch_1", name: "客户群", content: "会话预览", lastMessageTime: "2026-10-01T09:00:00Z" };

const message = (id: string, content: string, time: string): Message => ({ id, content, channelID: "ch_1", sessionID: "room", type: "text", time, isSelf: false });
const earlier = message("m1", "earlier message", "2026-10-01T09:00:00Z");
const later = message("m2", "later message", "2026-10-01T09:01:00Z");

/**
 * The message read snapshots the stored rows when it starts and the test decides when it returns,
 * so a message stored after that read started is exactly the race under test.
 */
type Read = { snapshot: Message[]; respond: () => void };
const key = ["messages", "ch_1", "room", "latest"] as const;

let stored: Message[];
let reads: Read[];
const listeners = new Set<(event: CloudEvent) => void>();
const opens = new Set<() => void>();

function chatGet(path: string) {
  if (path === "/api/v1/plugins") return ok({ items: [] });
  if (path === "/api/v1/analyze/watches") return ok({ items: [] });
  if (path === "/api/v1/channels") return ok({ items: [{ ...channel, online: channelOnline, remote: channelRemote }], pagination: {} });
  if (path === `${channelPath}/tools`) return toolsResponse ? toolsResponse() : ok(channelTools);
  if (path === sessionsPath) return ok({ items: [session], pagination: {} });
  if (path === sessionPath) return ok(session);
  if (path === messagesPath) {
    const snapshot = [...stored];
    return new Promise((resolve) => {
      reads.push({ snapshot, respond: () => resolve(ok({ items: snapshot, pagination: {} })) });
    });
  }
  return unexpectedRequest("GET", path);
}

beforeEach(() => {
  stored = [];
  reads = [];
  channelOnline = true;
  channelRemote = false;
  channelTools = { items: [{ name: "session.list", readOnly: true }, { name: "message.send", readOnly: false }], online: true };
  toolsResponse = undefined;
  listeners.clear();
  opens.clear();
  vi.spyOn(events, "subscribe").mockImplementation((fn) => {
    listeners.add(fn);
    return () => {
      listeners.delete(fn);
    };
  });
  vi.spyOn(events, "onResync").mockImplementation((fn) => {
    opens.add(fn);
    return () => {
      opens.delete(fn);
    };
  });
  mockRequest("GET", chatGet);
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it("keeps the first visible message at its reading offset when older messages arrive", async () => {
  let intersect: ((entry: Element) => void) | undefined;
  let top: Element | undefined;
  vi.stubGlobal("IntersectionObserver", class {
    constructor(private callback: (entries: Partial<IntersectionObserverEntry>[]) => void, private options?: IntersectionObserverInit) {}
    observe(element: Element) {
      if (this.options?.root !== screen.queryByLabelText(chatText.chatMessages) || !this.options.root || top) return;
      top = element;
      intersect = target => this.callback([{ target, isIntersecting: true }]);
    }
    disconnect() {}
  });
  let respond!: (result: ReturnType<typeof ok>) => void;
  const older = new Promise<ReturnType<typeof ok>>(resolve => { respond = resolve; });
  mockRequest("GET", (path, range) => {
    if (path !== messagesPath) return chatGet(path);
    return range.before ? older : ok({ items: [later], pagination: { has_more_before: true, before_cursor: "earlier" } });
  });
  const query = setup();
  await screen.findByText("later message");
  const viewport = screen.getByLabelText(chatText.chatMessages);
  const current = viewport.querySelector<HTMLElement>('[data-mid="m2"]')!;
  Object.defineProperties(viewport, { scrollHeight: { value: 600 }, clientHeight: { value: 160 } });
  vi.spyOn(current, "getBoundingClientRect").mockImplementation(() => DOMRect.fromRect({ y: (viewport.querySelector('[data-mid="m1"]') ? 140 : 20) - viewport.scrollTop, height: 80 }));
  viewport.scrollTop = 35;
  fireEvent.scroll(viewport);
  expect(current.getBoundingClientRect().top).toBe(-15);
  act(() => intersect!(top!));
  await act(async () => respond(ok({ items: [earlier], pagination: {} })));
  expect(await screen.findByText("earlier message")).toBeTruthy();
  expect(current.getBoundingClientRect().top).toBe(-15);
  expect(viewport.scrollTop).toBe(155);
  query.clear();
});

const stringField = { type: "string" };

it.each([
  { name: "query only", schema: { properties: { query: stringField }, additionalProperties: false }, args: { query: "launch notes" } },
  { name: "query with a target", schema: { properties: { query: stringField, target: stringField } }, args: { query: "launch notes", target: "room" } },
  { name: "open schema", schema: { properties: { pattern: stringField } }, args: { query: "launch notes" } },
  { name: "two required terms", schema: { properties: { query: stringField, keyword: stringField }, required: ["query", "keyword"], additionalProperties: false }, args: { query: "launch notes", keyword: "launch notes" } },
])("submits a generic search with $name", async ({ schema, args }) => {
  const post = replyTo("POST", `${channelPath}/call`, { result: { items: [] } });
  channelTools = {
    online: true,
    items: [{ name: "search", readOnly: true, inputSchema: jsonObject({ type: "object", ...schema }) }],
  };
  const query = setup();
  try {
    fireEvent.click(await screen.findByRole("button", { name: chatText.findInConversation }));
    const search = screen.getByRole("searchbox", { name: chatText.searchMessages });
    fireEvent.change(search, { target: { value: "launch notes" } });
    fireEvent.submit(search.closest("form")!);
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/channels/{channelID}/call", {
      params: { path: { channelID: "ch_1" } },
      body: { name: "search", arguments: args, stream: false },
    }));
    expect(await screen.findByText(chatText.noSearchResults)).toBeTruthy();
  } finally {
    query.clear();
  }
});

it.each([
  { name: "no search tool", items: [] },
  { name: "no schema", items: [{ name: "search", readOnly: true }] },
  { name: "a required pattern", items: [{ name: "search", readOnly: true, inputSchema: jsonObject({ type: "object", properties: { pattern: stringField }, required: ["pattern"] }) }] },
  { name: "an unsupported required field with query", items: [{ name: "search", readOnly: true, inputSchema: jsonObject({ type: "object", properties: { query: stringField, pattern: stringField }, required: ["pattern"] }) }] },
  { name: "a numeric query in a closed schema", items: [{ name: "search", readOnly: true, inputSchema: jsonObject({ type: "object", properties: { query: { type: "number" } }, additionalProperties: false }) }] },
])("disables keyword input and never calls /call for $name", async ({ items }) => {
  const post = replyTo("POST", `${channelPath}/call`, { result: { items: [] } });
  channelTools = { items, online: true };
  stored = [earlier];
  const query = setup();
  try {
    await waitFor(() => expect(query.getQueryData(channelKeys.tools("ch_1"))).toEqual(channelTools));
    await act(async () => reads[0].respond());
    await screen.findByText("earlier message");
    fireEvent.click(screen.getByRole("button", { name: chatText.findInConversation }));
    const search = screen.getByRole<HTMLInputElement>("searchbox", { name: chatText.searchMessages });
    expect(search.disabled).toBe(true);
    fireEvent.submit(search.closest("form")!);
    expect(post).not.toHaveBeenCalled();
  } finally {
    query.clear();
  }
});

/** setup mounts the conversation of one channel and session. */
function setup(search = "", history = createMemoryHistory({ initialEntries: [`/chat/ch_1/room${search}`] })) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const routes = [
    ...["/chat", "/chat/$channelID", "/channels/$channelID", "/chat/$channelID/$sessionID"].map((path) => createRoute({ getParentRoute: () => root, path, validateSearch: chatSearch, component: ChatPage })),
    createRoute({ getParentRoute: () => root, path: "/events", component: () => null }),
  ];
  const router = createRouter({ routeTree: root.addChildren(routes), history });
  render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RouterProvider router={router} />
      </TooltipProvider>
    </QueryClientProvider>,
  );
  return queryClient;
}

/** open is the socket announcing that the events published while it was closed were missed. */
async function open() {
  await act(async () => opens.forEach((fn) => fn()));
}

/** publish hands a stored message to the socket subscribers. */
async function publish(data: Message) {
  await act(async () => listeners.forEach((fn) => fn({ id: `event-${data.id}`, source: "/channels/ch_1", type: "message.created", data })));
}

/** publishStatus hands a channel.status fact to the socket subscribers. */
async function publishStatus(online: boolean) {
  await act(async () => listeners.forEach((fn) => fn({ id: `status-${online}`, source: "/channels/ch_1", type: "channel.status", data: { online } })));
}

it("stores the Channel filter in the path, restores direct links, and prevents missing Channels from leaking other sessions", async () => {
  mockRequest("GET", (path) => {
    if (path === "/api/v1/channels") return ok({ items: [channel, { ...channel, id: "ch_other", name: "另一账号" }], pagination: {} });
    if (path === sessionsPath) return ok({ items: [session], pagination: {} });
    if (path === "/api/v1/channels/ch_other/sessions") return ok({ items: [{ ...session, channelID: "ch_other", name: "另一账号会话" }], pagination: {} });
    if (path === `${channelPath}/tools` || path === "/api/v1/channels/ch_other/tools") return ok(channelTools);
    return unexpectedRequest("GET", path);
  });
  const history = createMemoryHistory({ initialEntries: ["/chat/ch_1"] });
  const query = setup("", history);
  try {
    await screen.findByRole("link", { name: /客户群/ });
    expect(screen.queryByRole("link", { name: /另一账号会话/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: chatText.all }));
    await screen.findByRole("link", { name: /另一账号会话/ });
    expect(history.location.pathname).toBe("/chat");
    fireEvent.click(screen.getByRole("button", { name: /工作号/ }));
    await waitFor(() => expect(history.location.pathname).toBe("/channels/ch_1"));
    expect(screen.queryByRole("link", { name: /另一账号会话/ })).toBeNull();
    for (const id of ["ch_missing"]) {
      await act(async () => history.push(`/chat/${id}`));
      await screen.findByText(chatText.thisAccountDoesNotExistOrIs);
      expect(screen.queryByRole("link", { name: /客户群|另一账号会话/ })).toBeNull();
    }
  } finally {
    query.clear();
  }
});

it("does not probe history for original-message errors or unknown times, with a 404 returning to latest as a positive control", async () => {
  let historyReads = 0;
  mockRequest("GET", (path) => {
    if (path === `${messagesPath}/unknown-time`) return ok(message("unknown-time", "没有时间的原消息", "0001-01-01T00:00:00Z"));
    for (const [id, status] of [["forbidden", 403], ["unavailable", 503], ["missing-original", 404]] as const) {
      if (path === `${messagesPath}/${id}`) return { response: new Response(null, { status }), error: { code: status, message: id } };
    }
    if (path === messagesPath) {
      historyReads++;
      return ok({ items: [earlier], pagination: {} });
    }
    return chatGet(path);
  });
  const history = createMemoryHistory({ initialEntries: ["/chat/ch_1/room?message=forbidden&at=2024-01-01T00%3A00%3A00Z"] });
  const query = setup("", history);
  try {
    await screen.findByText(chatText.youCannotViewThisConversation, { exact: true });
    expect(historyReads).toBe(0);
    expect(screen.getByRole("button", { name: chatText.backToLatestMessage })).toBeTruthy();
    await act(async () => history.push("/chat/ch_1/room?message=unavailable"));
    await screen.findByText(chatText.theSourceIsTemporarilyUnavailable);
    expect(historyReads).toBe(0);
    await act(async () => history.push("/chat/ch_1/room?message=unknown-time"));
    await screen.findByText(chatText.theOriginalMessageTimeIs);
    expect(screen.getByLabelText(chatText.originalMessagePreview).textContent).toContain("没有时间的原消息");
    expect(historyReads).toBe(0);
    await act(async () => history.push("/chat/ch_1/room?message=missing-original"));
    await screen.findByText(formatMessage(chatText.originalUnavailable, { fallback: chatText.openedTheLatestMessages }));
    await screen.findByText("earlier message");
    expect(historyReads).toBeGreaterThan(0);
    expect(screen.queryByLabelText(chatText.locatingMessage)).toBeNull();
  } finally {
    query.clear();
  }
});

it("automatically reopens the full window once after a source change and permits manual retry after another failure", async () => {
  let targets = 0;
  let ranges = 0;
  let recover = false;
  const original = message("switch-original", "切换后的原消息", "2024-01-01T00:25:00.123456789Z");
  mockRequest("GET", (path, range) => {
    if (path === `${messagesPath}/${original.id}`) {
      targets++;
      return { ...ok(original), response: new Response(null, { headers: targets > 1 ? { "X-Morning-Source": "backup" } : {} }) };
    }
    if (path === messagesPath) {
      expect(!!range.start || !!range.end).toBe(true);
      ranges++;
      if (targets > 1 && !recover) return { response: new Response(null, { status: 409 }), error: { code: "common.conflict", message: "source changed" } };
      return { ...ok({ items: range.start ? [original] : [], pagination: { has_more_before: false, has_more_after: false } }), response: new Response(null, { headers: { "X-Morning-Source": "backup" } }) };
    }
    return chatGet(path);
  });
  const query = setup("?message=switch-original");
  try {
    await screen.findByRole("button", { name: chatText.retry });
    await waitFor(() => expect(query.isFetching()).toBe(0));
    expect([targets, ranges]).toEqual([2, 4]);
    expect(screen.queryByLabelText(chatText.locatingMessage)).toBeNull();
    recover = true;
    fireEvent.click(await screen.findByRole("button", { name: chatText.retry }));
    await screen.findByText("切换后的原消息");
    await screen.findByText(chatText.backup, { exact: true });
    expect(await screen.findByLabelText(chatText.locatingMessage)).toHaveProperty("textContent", expect.stringContaining("切换后的原消息"));
    expect([targets, ranges]).toEqual([3, 6]);
  } finally {
    query.clear();
  }
});

it.each([false, true])("shows a read-only explanation instead of a composer when the online source has no message.send (remote=%s)", async (remote) => {
  channelRemote = remote;
  channelTools = { online: true, items: [{ name: "message.list", readOnly: true }, { name: "group.rename", readOnly: false }] };
  const queryClient = setup();
  try {
    await screen.findByRole("heading", { name: "客户群" });
    await waitFor(() => expect(screen.queryByRole("textbox", { name: chatText.messageContent })).toBeNull());
    expect(screen.queryByRole("button", { name: chatText.send })).toBeNull();
    expect(await screen.findByText(chatText.sourceReadOnly)).toBeTruthy();
  } finally {
    queryClient.clear();
  }
});

it.each(["local admin", "remote admin", "remote key"])("sends through message.send and clears the composer after acceptance: %s", async (viewer) => {
  channelRemote = viewer.startsWith("remote");
  const post = replyTo("POST", `${channelPath}/messages`, { messages: [] });
  const queryClient = setup();
  if (viewer === "remote key") queryClient.setQueryData(["me"], { kind: "apikey", channelPermissions: [{ channelID: "ch_1", readOnly: false }] });
  try {
    await waitFor(() => expect(queryClient.getQueryData(["channel-tools", "ch_1"])).toEqual(channelTools));
    const input = screen.getByRole<HTMLTextAreaElement>("textbox", { name: chatText.messageContent });
    fireEvent.change(input, { target: { value: "  测试消息  " } });
    fireEvent.click(screen.getByRole("button", { name: chatText.send }));
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/channels/{channelID}/messages", {
      params: { path: { channelID: "ch_1" } }, body: { sessionID: "room", contents: [{ type: "text", content: "测试消息" }] },
    }));
    await waitFor(() => expect(input.value).toBe(""));
    expect(screen.queryByText(chatText.sourceReadOnly)).toBeNull();
  } finally {
    queryClient.clear();
  }
});

it("keeps sending available when HTTP succeeds but toolsError reports a refresh failure", async () => {
  channelTools = { online: true, items: [], toolsError: "Tool declaration refresh failed." };
  const post = replyTo("POST", `${channelPath}/messages`, { messages: [] });
  const queryClient = setup();
  try {
    await screen.findByRole("heading", { name: "客户群" });
    await waitFor(() => expect(queryClient.getQueryData(["channel-tools", "ch_1"])).toEqual(channelTools));
    expect(screen.queryByText(chatText.sourceReadOnly)).toBeNull();
    const input = screen.getByRole<HTMLTextAreaElement>("textbox", { name: chatText.messageContent });
    expect(input.disabled).toBe(false);
    fireEvent.change(input, { target: { value: "保留发送能力" } });
    const send = screen.getByRole<HTMLButtonElement>("button", { name: chatText.send });
    expect(send.disabled).toBe(false);
    fireEvent.click(send);
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/channels/{channelID}/messages", {
      params: { path: { channelID: "ch_1" } }, body: { sessionID: "room", contents: [{ type: "text", content: "保留发送能力" }] },
    }));
    await waitFor(() => expect(input.value).toBe(""));
  } finally {
    queryClient.clear();
  }
});

it.each(["loading", "error", "offline tools"])("keeps the existing composer when tools are unknown: %s", async (state) => {
  if (state === "loading") toolsResponse = () => new Promise(() => {});
  if (state === "error") toolsResponse = async () => { throw new Error("工具读取失败"); };
  if (state === "offline tools") channelTools = { online: false, items: [] };
  const queryClient = setup();
  try {
    const input = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: chatText.messageContent });
    if (state !== "loading") await waitFor(() => expect(queryClient.isFetching({ queryKey: ["channel-tools", "ch_1"] })).toBe(0));
    expect(input.disabled).toBe(false);
    fireEvent.change(input, { target: { value: "保留输入能力" } });
    expect(screen.getByRole<HTMLButtonElement>("button", { name: chatText.send }).disabled).toBe(false);
    expect(screen.queryByText(chatText.sourceReadOnly)).toBeNull();
  } finally {
    queryClient.clear();
  }
});

it("refreshes tool declarations on status and socket open, keeping offline ahead of read-only", async () => {
  const queryClient = setup();
  try {
    await waitFor(() => expect(queryClient.getQueryData(["channel-tools", "ch_1"])).toEqual(channelTools));
    channelTools = { online: true, items: [] };
    await publishStatus(true);
    expect(await screen.findByText(chatText.sourceReadOnly)).toBeTruthy();
    expect(screen.queryByRole("textbox", { name: chatText.messageContent })).toBeNull();

    channelOnline = false;
    await publishStatus(false);
    expect(await screen.findByText(chatText.accountOfflineSendingIsUnavailable)).toBeTruthy();
    expect(screen.getByRole<HTMLTextAreaElement>("textbox", { name: chatText.messageContent }).disabled).toBe(true);
    expect(screen.queryByText(chatText.sourceReadOnly)).toBeNull();

    channelOnline = true;
    await publishStatus(true);
    expect(await screen.findByText(chatText.sourceReadOnly)).toBeTruthy();
    channelTools = { online: true, items: [{ name: "message.send" }] };
    await open();
    expect((await screen.findByRole<HTMLTextAreaElement>("textbox", { name: chatText.messageContent })).disabled).toBe(false);
    expect(screen.queryByText(chatText.sourceReadOnly)).toBeNull();
  } finally {
    queryClient.clear();
  }
});

it("keeps a realtime message on screen while the reads that started before it return", async () => {
  stored = [earlier];
  const queryClient = setup();
  try {
    await waitFor(() => expect(reads).toHaveLength(1));
    await act(async () => reads[0].respond());
    await waitFor(() => expect(screen.getByText("earlier message")).toBeTruthy());

    await open();
    await waitFor(() => expect(reads).toHaveLength(2));
    stored = [earlier, later];
    await publish(later);
    await waitFor(() => expect(screen.getByText("later message")).toBeTruthy());

    await act(async () => reads[1].respond());
    await waitFor(() => expect(reads).toHaveLength(3));
    await waitFor(() => expect(screen.getByText("later message")).toBeTruthy());

    await act(async () => reads[2].respond());
    await waitFor(() => expect(queryClient.isFetching({ queryKey: key })).toBe(0));
    expect(screen.getByText("earlier message")).toBeTruthy();
    expect(screen.getByText("later message")).toBeTruthy();
  } finally {
    queryClient.clear();
  }
});

it("follows channel.status in both directions without reloading the page", async () => {
  channelOnline = false;
  const queryClient = setup();
  try {
    await waitFor(() => expect(screen.getByText(chatText.accountOfflineSendingIsUnavailable)).toBeTruthy());
    expect(screen.getByLabelText<HTMLTextAreaElement>(chatText.messageContent).disabled).toBe(true);

    channelOnline = true;
    await publishStatus(true);
    await waitFor(() => expect(screen.queryByText(chatText.accountOfflineSendingIsUnavailable)).toBeNull());
    expect(screen.getByLabelText<HTMLTextAreaElement>(chatText.messageContent).disabled).toBe(false);

    channelOnline = false;
    await publishStatus(false);
    await waitFor(() => expect(screen.getByText(chatText.accountOfflineSendingIsUnavailable)).toBeTruthy());
    expect(screen.getByLabelText<HTMLTextAreaElement>(chatText.messageContent).disabled).toBe(true);
  } finally {
    queryClient.clear();
  }
});

it("pauses locating after five pages and continues on request", async () => {
  const time = "2023-01-01T00:00:00.123456789Z";
  const history = Array.from({ length: 181 }, (_, i) => message(`m${i}`, `same-time ${i}`, time));
  const pages: { after: unknown; respond: () => void }[] = [];
  const ranges: unknown[] = [];
  mockRequest("GET", (path, range) => {
    if (path === `${messagesPath}/m180`) return ok(history[180]);
    if (path !== messagesPath) return chatGet(path);
    ranges.push(range);
    if (!range.start) return ok({ items: [], pagination: {} });
    const offset = Number(range.after ?? 0);
    const more = offset + 30 < history.length;
    return new Promise((resolve) => pages.push({ after: range.after, respond: () => resolve(ok({
      items: history.slice(offset, offset + 30),
      pagination: { has_more_after: more, after_cursor: more ? String(offset + 30) : undefined },
    })) }));
  });
  const queryClient = setup("?message=m180");
  try {
    for (let page = 0; page < 5; page++) {
      await waitFor(() => expect(pages).toHaveLength(page + 1));
      expect(screen.queryByRole("button", { name: chatText.continueLocating })).toBeNull();
      await act(async () => pages[page].respond());
      if (page < 4) await waitFor(() => expect(pages).toHaveLength(page + 2));
      else await screen.findByRole("button", { name: chatText.continueLocating });
    }
    expect(pages.map((p) => p.after)).toEqual([undefined, "30", "60", "90", "120"]);
    expect(ranges).toHaveLength(6);
    expect(screen.queryByRole("button", { name: /refresh|刷新/i })).toBeNull();
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(screen.queryByLabelText(chatText.locatingMessage)).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: chatText.continueLocating }));
    for (let page = 5; page < 7; page++) {
      await waitFor(() => expect(pages).toHaveLength(page + 1));
      await act(async () => pages[page].respond());
      if (page === 5) await waitFor(() => expect(pages).toHaveLength(7));
      else await screen.findByLabelText(chatText.locatingMessage);
    }
    expect(pages).toHaveLength(7);
    expect(ranges).toHaveLength(8);
    expect(screen.queryByRole("button", { name: chatText.continueLocating })).toBeNull();
    await publish({ ...history[50], content: "edited loaded message" });
    expect(await screen.findByText("edited loaded message")).toBeTruthy();
    expect(ranges).toHaveLength(8);
  } finally {
    queryClient.clear();
  }
});

it.each(["socket-open", "changed-socket-open"])("shows the current message content after %s without a manual refresh button", async (trigger) => {
  stored = Array.from({ length: 30 }, (_, i) => message(`r${i}`, `refresh-row-${i}`, "2023-01-01T00:00:00Z"));
  const queryClient = setup();
  try {
    await waitFor(() => expect(reads).toHaveLength(1));
    await act(async () => reads[0].respond());
    await screen.findByText("refresh-row-29");
    await waitFor(() => expect(queryClient.isFetching({ queryKey: key })).toBe(0));
    expect(screen.queryByRole("button", { name: /refresh|刷新/i })).toBeNull();
    stored = structuredClone(stored);
    if (trigger === "changed-socket-open") stored[12].content = "updated row from server";
    await open();
    await waitFor(() => expect(reads).toHaveLength(2));
    await act(async () => reads[1].respond());
    await waitFor(() => expect(queryClient.isFetching({ queryKey: key })).toBe(0));
    if (trigger === "changed-socket-open") expect(screen.getByText("updated row from server")).toBeTruthy();
    else expect(screen.getByText("refresh-row-12")).toBeTruthy();
  } finally {
    queryClient.clear();
  }
});

it.each(["status", "media", "submessages", "payload"].flatMap((field) => [[field, "socket-open"], [field, "message.updated"]]))("propagates non-content field %s via %s", async (field, trigger) => {
  stored = Array.from({ length: 30 }, (_, i) => message(`field${i}`, `field-row-${i}`, "2023-01-01T00:00:00Z"));
  const oldType = channel.type;
  if (field === "status") {
    channel.type = "morning-cli";
    stored[12].status = "running";
  }
  if (field === "media") {
    stored[12].type = "file";
    stored[12].media = [{ type: "file", url: "media://file_0000000000e008000000000017", name: "before.txt" }];
  }
  if (field === "submessages") {
    stored[12].type = "forward";
    stored[12].submessageCount = 1;
    stored[12].submessages = [{ type: "text", content: "nested before" }];
  }
  if (field === "payload") {
    stored[12].type = "link";
    stored[12].payload = { link: { url: "https://example.com/", title: "link before" } };
  }
  const queryClient = setup();
  try {
    await waitFor(() => expect(reads).toHaveLength(1));
    await act(async () => reads[0].respond());
    await screen.findByText("field-row-29");
    await waitFor(() => expect(queryClient.isFetching({ queryKey: key })).toBe(0));
    if (field === "status") {
      expect(screen.queryByText("field-row-12")).toBeNull();
    }
    if (field === "media") expect(screen.getByText("before.txt")).toBeTruthy();
    if (field === "submessages") expect(screen.getByText("nested before")).toBeTruthy();
    if (field === "payload") expect(screen.getByText("link before")).toBeTruthy();
    stored = structuredClone(stored);
    if (field === "status") stored[12].status = "succeeded";
    if (field === "media") stored[12].media![0].name = "after.txt";
    if (field === "submessages") stored[12].submessages![0].content = "nested after";
    if (field === "payload") stored[12].payload = { link: { url: "https://example.com/", title: "link after" } };
    if (trigger === "socket-open") {
      await open();
      await waitFor(() => expect(reads).toHaveLength(2));
      await act(async () => reads[1].respond());
    } else {
      await act(async () => listeners.forEach((fn) => fn({ id: "event-field12", source: "/channels/ch_1", type: "message.updated", data: stored[12] })));
      expect(reads).toHaveLength(1);
    }
    await waitFor(() => expect(queryClient.isFetching({ queryKey: key })).toBe(0));
    if (field === "status") {
      expect.soft(screen.queryByText("field-row-12")).not.toBeNull();
    }
    if (field === "media") {
      expect.soft(screen.queryByText("after.txt")).not.toBeNull();
    }
    if (field === "submessages") {
      expect.soft(screen.queryByText("nested after")).not.toBeNull();
    }
    if (field === "payload") expect.soft(screen.queryByText("link after")).not.toBeNull();
  } finally {
    queryClient.clear();
    channel.type = oldType;
  }
});

it("restores the original session list after clearing a filter", async () => {
  const query = setup("", createMemoryHistory({ initialEntries: ["/chat"] }));
  try {
    await screen.findByRole("link", { name: /客户群/ });
    fireEvent.change(screen.getByPlaceholderText(chatText.filterLoadedSessions), { target: { value: "没有这个会话" } });
    await waitFor(() => expect(screen.queryByRole("link", { name: /客户群/ })).toBeNull());
    expect(screen.getByText(chatText.noMatchingConversations)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: shared.clearSearch }));
    expect(screen.getByRole("link", { name: /客户群/ })).toBeTruthy();
  } finally { query.clear(); }
});

it("preserves and sends a draft after returning from the original message to latest", async () => {
  const original = message("原/消息", "原消息正文", "2024-01-01T00:25:00.123456789Z");
  const latest = message("latest", "最新消息正文", "2026-10-01T09:02:00Z");
  const ranges: unknown[] = [];
  mockRequest("GET", (path, range) => {
    if (path === `${messagesPath}/${encodeURIComponent(original.id)}`) return ok(original);
    if (path === messagesPath) {
      ranges.push(range);
      return ok({ items: range.start ? [original] : range.end ? [message("before", "原消息之前", "2024-01-01T00:24:00Z")] : [latest], pagination: {} });
    }
    return chatGet(path);
  });
  const post = replyTo("POST", `${channelPath}/messages`, { messages: [] });
  const search = `?${new URLSearchParams({ message: "原/消息", at: "2020-01-01T00:00:00Z" })}`;
  const history = createMemoryHistory({ initialEntries: [`/chat/ch_1/room${search}`] });
  const query = setup("", history);
  try {
    expect((await screen.findByLabelText(chatText.locatingMessage)).textContent).toContain("原消息正文");
    expect(ranges).toContainEqual({ start: original.time, limit: 30 });
    expect(ranges).toContainEqual({ end: original.time, limit: 30 });
    await publish(latest);
    await screen.findByText(chatText.newMessages);
    const input = screen.getByRole<HTMLTextAreaElement>("textbox", { name: chatText.messageContent });
    fireEvent.change(input, { target: { value: "保留草稿" } });
    fireEvent.click(screen.getByRole("button", { name: chatText.backToLatestMessage }));
    await screen.findByText("最新消息正文");
    expect(history.location.search).toBe("");
    expect(screen.getByRole<HTMLTextAreaElement>("textbox", { name: chatText.messageContent }).value).toBe("保留草稿");
    await act(async () => history.push(`/chat/ch_1/room${search}`));
    await screen.findByLabelText(chatText.locatingMessage);
    fireEvent.click(screen.getByRole("button", { name: chatText.send }));
    await waitFor(() => expect(history.location.search).toBe(""));
    expect(post).toHaveBeenCalledWith("/api/v1/channels/{channelID}/messages", {
      params: { path: { channelID: "ch_1" } }, body: { sessionID: "room", contents: [{ type: "text", content: "保留草稿" }] },
    });
    await screen.findByText("最新消息正文");
  } finally { query.clear(); }
});

it("shows both sides of a time location and returns to latest for invalid dates", async () => {
  const valid = "2024-01-01T00:25:00.123456789Z";
  const invalid = "2024-02-30T00:00:00Z";
  mockRequest("GET", (path, range) => {
    if (path !== messagesPath) return chatGet(path);
    if (range.start === invalid || range.end === invalid) return { response: new Response(null, { status: 400 }), error: { code: "common.invalid_argument", message: "Invalid date" } };
    if (range.start || range.end) {
      expect(range.start ?? range.end).toBe(valid);
      return ok({ items: range.start ? [message("after", "later message", "2024-01-01T00:26:00Z")] : [message("before", "earlier message", "2024-01-01T00:24:00Z")], pagination: {} });
    }
    return ok({ items: [message("latest", "当前消息", "2026-10-02T00:00:00Z")], pagination: {} });
  });
  const history = createMemoryHistory({ initialEntries: [`/chat/ch_1/room?at=${encodeURIComponent(valid)}`] });
  const query = setup("", history);
  try {
    await screen.findByText(chatText.openedMessagesNearThatTime);
    await screen.findByText("earlier message");
    await screen.findByText("later message");
    expect(screen.queryByLabelText(chatText.locatingMessage)).toBeNull();
    await act(async () => history.push(`/chat/ch_1/room?at=${encodeURIComponent(invalid)}`));
    await screen.findByText("当前消息");
    expect(history.location.search).toBe("");
    expect(screen.queryByText(chatText.openedMessagesNearThatTime)).toBeNull();
  } finally { query.clear(); }
});

it("keeps messages contiguous when paging across the location boundary", async () => {
  const rows = [0, 1, 2, 3].map((i) => message(`edge-${i}`, `边界消息 ${i}`, `2024-01-01T00:0${i}:00Z`));
  const sentinels: Element[] = [];
  let intersect!: IntersectionObserverCallback;
  vi.stubGlobal("IntersectionObserver", class {
    private transcript: boolean;
    constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
      this.transcript = options?.root instanceof Element && options.root.getAttribute("aria-label") === "聊天消息";
      if (this.transcript) { intersect = callback; sentinels.length = 0; }
    }
    observe(element: Element) { if (this.transcript) sentinels.push(element); }
    disconnect() {}
  });
  mockRequest("GET", (path, range) => {
    if (path === `${messagesPath}/${rows[1].id}`) return ok(rows[1]);
    if (path !== messagesPath) return chatGet(path);
    if (range.end) {
      expect(range.end).toBe(rows[1].time);
      return ok({ items: [rows[0]], pagination: {} });
    }
    if (range.after) {
      expect(range).toMatchObject({ start: rows[1].time, after: "next" });
      return ok({ items: [rows[3]], pagination: {} });
    }
    expect(range.start).toBe(rows[1].time);
    return ok({ items: [rows[1], rows[2]], pagination: { has_more_after: true, after_cursor: "next" } });
  });
  const query = setup("?message=edge-1");
  try {
    await screen.findByText(chatText.originalMessageContext);
    const transcript = screen.getByLabelText(chatText.chatMessages);
    fireEvent.wheel(transcript, { deltaY: 1 });
    await act(async () => intersect([{ target: sentinels[1], isIntersecting: true }] as IntersectionObserverEntry[], {} as IntersectionObserver));
    await screen.findByText("边界消息 3");
    fireEvent.wheel(transcript, { deltaY: -1 });
    await act(async () => intersect([{ target: sentinels[1], isIntersecting: false }, { target: sentinels[0], isIntersecting: true }] as IntersectionObserverEntry[], {} as IntersectionObserver));
    await waitFor(() => expect(query.isFetching()).toBe(0));
    expect(within(transcript).getAllByText(/^边界消息 \d$/).map((row) => row.textContent)).toEqual(["边界消息 0", "边界消息 1", "边界消息 2", "边界消息 3"]);
  } finally { query.clear(); vi.unstubAllGlobals(); }
});

it.each(["/chat/ch_1", "/chat/ch_1/room"])("refreshes indexing history without live events on %s", async (path) => {
  let indexing = true;
  mockRequest("GET", (endpoint) => {
    const current = { ...session, name: indexing ? "正在导入" : "已导入", indexingState: indexing ? "indexing" : "indexed" };
    if (endpoint === sessionsPath) return ok({ items: [current], pagination: {} });
    if (endpoint === sessionPath) return ok(current);
    if (endpoint === messagesPath) return ok({ items: indexing ? [] : [later], pagination: {} });
    return chatGet(endpoint);
  });
  const query = setup("", createMemoryHistory({ initialEntries: [path] }));
  try {
    await screen.findByText(chatText.indexing);
    await waitFor(() => expect(query.isFetching()).toBe(0));
    vi.useFakeTimers();
    await act(async () => { await query.invalidateQueries({ queryKey: ["sessions"] }); await query.invalidateQueries({ queryKey: ["session"] }); });
    indexing = false;
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
    await act(async () => { await vi.advanceTimersByTimeAsync(10); });
    expect(screen.queryByText(chatText.indexing)).toBeNull();
    expect(screen.getAllByText("已导入").length).toBeGreaterThan(0);
    if (path.endsWith("/room")) expect(screen.getByText("later message")).toBeTruthy();
    const finishedReads = vi.mocked(client.GET).mock.calls.length;
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
    expect(vi.mocked(client.GET).mock.calls.length).toBe(finishedReads);
  } finally {
    vi.useRealTimers();
    query.clear();
  }
});

it.each([false, true])("keeps a read-only key from composing on a source that supports sends (remote=%s)",async(remote)=>{
 channelRemote = remote;
 const query=setup();
 query.setQueryData(["me"],{kind:"apikey",apiKeyID:"key",channelPermissions: [{channelID: "ch_1", readOnly: true}]});
 try {
  await screen.findByRole("heading",{name:"客户群"});
  expect(await screen.findByText(chatText.thisChannelCannotSendMessages)).toBeTruthy();
  expect(screen.queryByRole("textbox",{name:chatText.messageContent})).toBeNull();
  expect(screen.queryByRole("button",{name:chatText.send})).toBeNull();
 } finally { query.clear(); }
});

it("preserves member display name in collapsed find bar when filtering from SessionInspector", async () => {
  chooseLocale("en");
  const groupSession = { ...session, groupID: "grp_1" };
  mockRequest("GET", (path) => {
    if (path === sessionsPath) return ok({ items: [groupSession], pagination: {} });
    if (path === sessionPath) return ok(groupSession);
    if (path === `${channelPath}/groups/grp_1`) return ok({ id: "grp_1", name: "客户群", announcement: "周五发版" });
    if (path === `${channelPath}/groups/grp_1/members`) {
      return ok({ items: [{ contactID: "u_alice", displayName: "Alice Wang" }], total: 37, pagination: {} });
    }
    if (path === messagesPath) return ok({ items: [], pagination: {} });
    return chatGet(path);
  });
  const history = createMemoryHistory({ initialEntries: ["/chat/ch_1/room"] });
  const query = setup("", history);
  try {
    expect(screen.queryByRole("button", { name: chatText.groupMembers })).toBeNull();
    const detailsBtn = await screen.findByRole("button", { name: chatText.sessionDetails });
    fireEvent.click(detailsBtn);
    const drawer = await screen.findByRole("dialog", { name: chatText.sessionDetails });
    expect(await within(drawer).findByText("周五发版")).toBeTruthy();
    expect(await within(drawer).findByText("37")).toBeTruthy();
    const scrollBody = drawer.querySelector(".overflow-y-auto");
    expect(scrollBody?.className).toContain("overflow-x-hidden");
    expect(scrollBody?.firstElementChild?.className).toContain("grid-cols-[minmax(0,1fr)]");
    const filterBtn = await within(drawer).findByRole("button", { name: chatText.onlyTheirMessages });
    expect(filterBtn.textContent?.trim()).toBe("");
    fireEvent.click(filterBtn);
    await waitFor(() => expect(screen.queryByRole("dialog", { name: chatText.sessionDetails })).toBeNull());
    await waitFor(() => {
      const senderButton = screen.getByRole("button", { name: chatText.sender });
      expect(senderButton.textContent).toContain("Alice Wang");
      expect(senderButton.textContent).not.toContain("u_alice");
    });
    expect(history.location.search).toContain("sender=u_alice");
  } finally {
    query.clear();
  }
});

it("AC-4: filters /chat aggregation to session-capable or backed-up Channels and never fetches /sessions for tool-only Channels", async () => {
  const imChannel = { id: "ch_im", type: "discord", name: "Team IM", online: true, messageBackupEnabled: false };
  const offlineBackedUp = { id: "ch_bak", type: "discord", name: "Offline Backup", online: false, messageBackupEnabled: true };
  const toolOnly = { id: "ch_rpa", type: "rpa", name: "RPA Node", online: true, messageBackupEnabled: false };
  const onlineToolWithBackup = { id: "ch_rpa_bak", type: "rpa", name: "RPA Stale Backup", online: true, messageBackupEnabled: true };
  const requestedPaths: string[] = [];
  mockRequest("GET", (path) => {
    requestedPaths.push(path);
    if (path === "/api/v1/channels") return ok({ items: [imChannel, offlineBackedUp, toolOnly, onlineToolWithBackup], pagination: {} });
    if (path === "/api/v1/channels/ch_im/tools") return ok({ online: true, items: [{ name: "session.list", readOnly: true }] });
    if (path === "/api/v1/channels/ch_rpa/tools") return ok({ online: true, items: [{ name: "channel.info", readOnly: true }, { name: "rpa.click", readOnly: false }] });
    if (path === "/api/v1/channels/ch_rpa_bak/tools") return ok({ online: true, items: [{ name: "channel.info", readOnly: true }, { name: "rpa.click", readOnly: false }] });
    if (path === "/api/v1/channels/ch_im/sessions") {
      return ok({ items: [{ ...session, id: "ses_im", channelID: "ch_im", name: "IM Room" }], pagination: {} });
    }
    if (path === "/api/v1/channels/ch_bak/sessions") {
      return ok({ items: [{ ...session, id: "ses_bak", channelID: "ch_bak", name: "Backup Room" }], pagination: {} });
    }
    if (path === "/api/v1/channels/ch_rpa/sessions" || path === "/api/v1/channels/ch_rpa_bak/sessions") {
      return { error: { code: "channel.tool_not_found", message: "session.list not declared" }, response: new Response(null, { status: 404 }) };
    }
    return unexpectedRequest("GET", path);
  });

  const history = createMemoryHistory({ initialEntries: ["/chat"] });
  const query = setup("", history);
  try {
    await screen.findByRole("link", { name: /IM Room/ });
    await screen.findByRole("link", { name: /Backup Room/ });
    const filterGroup = screen.getByRole("group", { name: chatText.channelFilter });
    expect(within(filterGroup).getByRole("button", { name: /Team IM/ })).toBeTruthy();
    expect(within(filterGroup).getByRole("button", { name: /Offline Backup/ })).toBeTruthy();
    expect(within(filterGroup).queryByRole("button", { name: /RPA Node/ })).toBeNull();
    expect(within(filterGroup).queryByRole("button", { name: /RPA Stale Backup/ })).toBeNull();
    expect(requestedPaths).not.toContain("/api/v1/channels/ch_rpa/sessions");
    expect(requestedPaths).not.toContain("/api/v1/channels/ch_rpa_bak/sessions");
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    query.clear();
  }
});

it("keeps codex channels in fixed assistant view without a view toggle button", async () => {
  const codexChannel = { id: "ch_codex", type: "codex", name: "Codex", online: true };
  const codexSession = { id: "codex:s1", channelID: "ch_codex", name: "Audit session", lastMessageTime: "2026-12-03T13:42:48+08:00" };
  const codexMessages = [
    { id: "u1", sessionID: "codex:s1", isSelf: true, senderID: "user:dev@host", senderName: "dev@host", time: "2026-12-03T13:42:31.853+08:00", type: "text", content: "Run audit" },
    {
      id: "t1",
      sessionID: "codex:s1",
      isSelf: false,
      senderID: "agent:codex",
      senderName: "Codex",
      time: "2026-12-03T13:42:48.378+08:00",
      type: "text",
      content: "Audit complete",
      replyTo: "u1",
      status: "succeeded",
      payload: { turn: { durationMs: 1200, stats: { steps: 1, texts: 1, reasoning: 0, tools: 0, failedTools: 0 } } },
    },
  ];
  mockRequest("GET", (path) => {
    if (path === "/api/v1/analyze/watches") return ok({ items: [] });
    if (path === "/api/v1/channels") return ok({ items: [codexChannel], pagination: {} });
    if (path === "/api/v1/channels/ch_codex/tools") return ok({ online: true, items: [{ name: "session.list", readOnly: true }] });
    if (path === "/api/v1/channels/ch_codex/sessions") return ok({ items: [codexSession], pagination: {} });
    if (path === "/api/v1/channels/ch_codex/sessions/codex%3As1") return ok(codexSession);
    if (path === "/api/v1/channels/ch_codex/sessions/codex%3As1/messages") return ok({ items: codexMessages, pagination: {} });
    return unexpectedRequest("GET", path);
  });

  const history = createMemoryHistory({ initialEntries: ["/chat/ch_codex/codex:s1"] });
  const query = setup("", history);
  try {
    await screen.findByText("Run audit");
    await screen.findByText("Audit complete");
    expect(screen.queryByRole("button", { name: /chat view|assistant view|聊天视图|助手视图/i })).toBeNull();
    expect(screen.getByText(chatText.readOnlyLocalSession)).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("refreshes unsynced 1:1 contact details on demand and hides refresh when offline or undeclared", async () => {
  chooseLocale("en");
  const contactSession = { ...session, contactID: "c1" };
  let flushed = false;
  channelTools = { online: true, items: [{ name: "session.list", readOnly: true }, { name: "contact.get", readOnly: true }] };
  mockRequest("GET", (path, query) => {
    if (path === sessionsPath) return ok({ items: [contactSession], pagination: {} });
    if (path === sessionPath) return ok(contactSession);
    if (path === `${channelPath}/contacts/c1`) {
      if (query.flush) {
        flushed = true;
        return ok({ id: "c1", name: "Bob", remark: "Ops Lead", signature: "Always ready" });
      }
      if (!flushed) return { error: { code: "common.not_found", message: "not found" }, response: new Response(null, { status: 404 }) };
      return ok({ id: "c1", name: "Bob", remark: "Ops Lead", signature: "Always ready" });
    }
    if (path === messagesPath) return ok({ items: [], pagination: {} });
    return chatGet(path);
  });

  const query = setup();
  try {
    fireEvent.click(await screen.findByRole("button", { name: chatText.sessionDetails }));
    const drawer = await screen.findByRole("dialog", { name: chatText.sessionDetails });
    expect(await within(drawer).findByText(chatText.contactNotSyncedYet)).toBeTruthy();
    fireEvent.click(within(drawer).getByRole("button", { name: channelsText.refreshFromSource }));
    expect(await within(drawer).findByText("Ops Lead")).toBeTruthy();
    expect(within(drawer).getByText("Always ready")).toBeTruthy();
    const lists = Array.from(drawer.querySelectorAll("dl"));
    expect(lists.length).toBeGreaterThanOrEqual(2);
    for (const dl of lists) {
      expect(dl.className).toContain("grid-cols-[minmax(0,1fr)]");
      expect(dl.className).not.toContain("grid-cols-[minmax(6rem,auto)_1fr]");
    }
  } finally {
    query.clear();
  }

  cleanup();
  channelTools = { online: true, items: [{ name: "session.list", readOnly: true }] };
  flushed = false;
  const queryNoTool = setup();
  try {
    fireEvent.click(await screen.findByRole("button", { name: chatText.sessionDetails }));
    const drawer = await screen.findByRole("dialog", { name: chatText.sessionDetails });
    expect(await within(drawer).findByText(chatText.contactNotSyncedYet)).toBeTruthy();
    expect(within(drawer).queryByRole("button", { name: channelsText.refreshFromSource })).toBeNull();
  } finally {
    queryNoTool.clear();
  }
});

it("updates cached group announcement on flush and preserves announcement on flush error", async () => {
  chooseLocale("en");
  const groupSession = { ...session, groupID: "grp_1" };
  let failFlush = false;
  channelTools = { online: true, items: [{ name: "session.list", readOnly: true }, { name: "group.get", readOnly: true }] };
  mockRequest("GET", (path, query) => {
    if (path === sessionsPath) return ok({ items: [groupSession], pagination: {} });
    if (path === sessionPath) return ok(groupSession);
    if (path === `${channelPath}/groups/grp_1`) {
      if (query.flush && failFlush) {
        return { error: { code: "common.upstream_error", message: "upstream failed" }, response: new Response(null, { status: 502 }) };
      }
      if (query.flush) return ok({ id: "grp_1", name: "客户群", announcement: "Updated notice" });
      return ok({ id: "grp_1", name: "客户群", announcement: "Initial notice" });
    }
    if (path === `${channelPath}/groups/grp_1/members`) return ok({ items: [], total: 0, pagination: {} });
    if (path === messagesPath) return ok({ items: [], pagination: {} });
    return chatGet(path);
  });

  const query = setup();
  try {
    fireEvent.click(await screen.findByRole("button", { name: chatText.sessionDetails }));
    const drawer = await screen.findByRole("dialog", { name: chatText.sessionDetails });
    expect(await within(drawer).findByText("Initial notice")).toBeTruthy();

    failFlush = true;
    fireEvent.click(within(drawer).getByRole("button", { name: channelsText.refreshFromSource }));
    await waitFor(() => expect(within(drawer).getByText("Initial notice")).toBeTruthy());

    failFlush = false;
    fireEvent.click(within(drawer).getByRole("button", { name: channelsText.refreshFromSource }));
    expect(await within(drawer).findByText("Updated notice")).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("renders unattributed external sessions cleanly in SessionInspector without errors", async () => {
  chooseLocale("en");
  mockRequest("GET", (path) => {
    if (path === messagesPath) return ok({ items: [], pagination: {} });
    return chatGet(path);
  });
  const query = setup();
  try {
    fireEvent.click(await screen.findByRole("button", { name: chatText.sessionDetails }));
    const drawer = await screen.findByRole("dialog", { name: chatText.sessionDetails });
    expect(within(drawer).getByText("客户群")).toBeTruthy();
    expect(within(drawer).getByText("room")).toBeTruthy();
    expect(within(drawer).queryByRole("alert")).toBeNull();
  } finally {
    query.clear();
  }
});

it("collapses find bar on Escape when filters are active and clears all filters on Clear all", async () => {
  chooseLocale("en");
  mockRequest("GET", (path) => {
    if (path === `${channelPath}/contacts/u_alice`) return ok({ id: "u_alice", name: "Alice" });
    if (path === messagesPath) return ok({ items: [{ ...earlier, senderID: "u_alice", senderName: "Alice" }], pagination: {} });
    return chatGet(path);
  });
  const history = createMemoryHistory({ initialEntries: ["/chat/ch_1/room?sender=u_alice&date=2026-10-01"] });
  const query = setup("", history);
  try {
    await screen.findByRole("button", { name: chatText.sender });
    fireEvent.keyDown(window, { key: "f", metaKey: true });
    const searchInput = await screen.findByRole("searchbox", { name: chatText.searchMessages });
    fireEvent.keyDown(searchInput, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("searchbox", { name: chatText.searchMessages })).toBeNull());
    expect(screen.getByRole("button", { name: chatText.sender })).toBeTruthy();
    expect(screen.getByRole("button", { name: chatText.date })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: chatText.clearAllFilters }));
    await waitFor(() => expect(screen.queryByRole("button", { name: chatText.clearAllFilters })).toBeNull());
    expect(history.location.search).toBe("");
  } finally {
    query.clear();
  }
});

it("shows cwd and sessionID in SessionInspector and omits sender/type filters for Codex sessions", async () => {
  chooseLocale("en");
  const codexChannel = { id: "ch_codex", type: "codex", name: "Codex", online: true };
  const codexSession = {
    id: "codex:s1",
    channelID: "ch_codex",
    name: "Audit session",
    lastMessageTime: "2026-12-03T13:42:48+08:00",
    payload: { cwd: "/Users/dev/morning" },
  };
  mockRequest("GET", (path) => {
    if (path === "/api/v1/analyze/watches") return ok({ items: [] });
    if (path === "/api/v1/channels") return ok({ items: [codexChannel], pagination: {} });
    if (path === "/api/v1/channels/ch_codex/tools") return ok({ online: true, items: [{ name: "session.list", readOnly: true }] });
    if (path === "/api/v1/channels/ch_codex/sessions") return ok({ items: [codexSession], pagination: {} });
    if (path === "/api/v1/channels/ch_codex/sessions/codex%3As1") return ok(codexSession);
    if (path === "/api/v1/channels/ch_codex/sessions/codex%3As1/messages") return ok({ items: [], pagination: {} });
    return unexpectedRequest("GET", path);
  });

  const history = createMemoryHistory({ initialEntries: ["/chat/ch_codex/codex:s1"] });
  const query = setup("", history);
  try {
    fireEvent.click(await screen.findByRole("button", { name: chatText.findInConversation }));
    expect(screen.queryByRole("button", { name: chatText.sender })).toBeNull();
    expect(screen.queryByRole("button", { name: chatText.messageType })).toBeNull();
    expect(screen.getByRole("button", { name: chatText.date })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: chatText.sessionDetails }));
    const drawer = await screen.findByRole("dialog", { name: chatText.sessionDetails });
    expect(within(drawer).getByText("/Users/dev/morning")).toBeTruthy();
    expect(within(drawer).getByText("codex:s1")).toBeTruthy();
    expect(screen.getByText(chatText.readOnlyLocalSession)).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("remounts ConversationTarget with a fresh scroller when Conversation switches sessionID", async () => {
  const room2 = { ...session, id: "room2", name: "二号群" };
  mockRequest("GET", (path) => {
    if (path === `${sessionsPath}/room2`) return ok(room2);
    if (path === `${sessionsPath}/room2/messages`) return ok({ items: [{ ...later, id: "r2_m1", sessionID: "room2", content: "room2 latest" }], pagination: {} });
    if (path === messagesPath) return ok({ items: [later], pagination: {} });
    return chatGet(path);
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const route = createRoute({
    getParentRoute: () => root,
    path: "/chat/$channelID/$sessionID",
    validateSearch: chatSearch,
    component: function DirectConversationRoute() {
      const { sessionID } = route.useParams();
      return <Conversation channel={{ ...channel, morningID: "mo_1" }} sessionID={sessionID} />;
    },
  });
  const router = createRouter({
    routeTree: root.addChildren([route]),
    history: createMemoryHistory({ initialEntries: ["/chat/ch_1/room"] }),
  });
  render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RouterProvider router={router} />
      </TooltipProvider>
    </QueryClientProvider>,
  );
  try {
    await screen.findByText("later message");
    const firstScroller = screen.getByLabelText(chatText.chatMessages);

    await act(async () => {
      await router.navigate({ to: "/chat/$channelID/$sessionID", params: { channelID: "ch_1", sessionID: "room2" } });
    });
    await screen.findByText("room2 latest");
    const secondScroller = screen.getByLabelText(chatText.chatMessages);
    expect(secondScroller).not.toBe(firstScroller);
  } finally {
    queryClient.clear();
  }
});

it("trims multi-page cache and resets evicted-newest cache on session switch while preserving deep links", async () => {
  const roomMulti = { ...session, id: "room-multi", name: "多页会话" };
  const roomEvicted = { ...session, id: "room-evicted", name: "远古会话" };
  const roomDeep = { ...session, id: "room-deep", name: "定位会话" };
  const targetMessage = { ...earlier, id: "target-1", sessionID: "room-deep", content: "deep link target" };
  let evictedFetches = 0;

  mockRequest("GET", (path, range) => {
    if (path === sessionsPath) return ok({ items: [session, roomMulti, roomEvicted, roomDeep], pagination: {} });
    if (path === `${sessionsPath}/room-multi`) return ok(roomMulti);
    if (path === `${sessionsPath}/room-evicted`) return ok(roomEvicted);
    if (path === `${sessionsPath}/room-deep`) return ok(roomDeep);
    if (path === messagesPath) return ok({ items: [later], pagination: {} });
    if (path === `${sessionsPath}/room-multi/messages`) {
      return ok({ items: [{ ...later, id: "multi-latest", sessionID: "room-multi", content: "multi latest page" }], pagination: { has_more_before: true, before_cursor: "older-1" } });
    }
    if (path === `${sessionsPath}/room-evicted/messages`) {
      evictedFetches++;
      return ok({ items: [{ ...later, id: "evicted-fresh", sessionID: "room-evicted", content: "evicted fresh latest" }], pagination: {} });
    }
    if (path === `${sessionsPath}/room-deep/messages/target-1`) return ok(targetMessage);
    if (path === `${sessionsPath}/room-deep/messages`) {
      return ok({ items: range.start ? [targetMessage] : [], pagination: {} });
    }
    return chatGet(path);
  });

  const history = createMemoryHistory({ initialEntries: ["/chat/ch_1/room"] });
  const query = setup("", history);
  try {
    await screen.findByText("later message");

    const multiCached: MessagePages = {
      pages: [
        {
          items: [{ ...later, id: "multi-latest", sessionID: "room-multi", content: "multi latest page" }],
          pagination: { has_more_before: true, has_more_after: false, before_cursor: "older-1" },
          source: "",
          older: { before: "older-1" },
        },
        {
          items: [{ ...earlier, id: "multi-old", sessionID: "room-multi", content: "multi old page" }],
          pagination: { has_more_before: false, has_more_after: false },
          source: "",
        },
      ],
      pageParams: [undefined, { before: "older-1" }],
    };
    query.setQueryData(messagesKey("ch_1", "room-multi"), multiCached);

    const evictedCached: MessagePages = {
      pages: [
        {
          items: [{ ...earlier, id: "evicted-stale", sessionID: "room-evicted", content: "evicted stale page" }],
          pagination: { has_more_before: false, has_more_after: true, after_cursor: "newer-1" },
          source: "",
          newer: { after: "newer-1" },
        },
      ],
      pageParams: [{ before: "ancient" }],
    };
    query.setQueryData(messagesKey("ch_1", "room-evicted"), evictedCached);

    const deepCached: MessagePages = {
      pages: [
        { items: [{ ...later, id: "deep-latest", sessionID: "room-deep", content: "deep latest" }], pagination: { has_more_before: false, has_more_after: false }, source: "" },
        { items: [{ ...earlier, id: "deep-older", sessionID: "room-deep", content: "deep older" }], pagination: { has_more_before: false, has_more_after: false }, source: "" },
      ],
      pageParams: [undefined, { before: "c1" }],
    };
    query.setQueryData(messagesKey("ch_1", "room-deep"), deepCached);

    await act(async () => history.push("/chat/ch_1/room-multi"));
    await screen.findByText("multi latest page");
    expect(screen.queryByText("multi old page")).toBeNull();
    expect(query.getQueryData<MessagePages>(messagesKey("ch_1", "room-multi"))?.pages).toHaveLength(1);

    await act(async () => history.push("/chat/ch_1/room-evicted"));
    await screen.findByText("evicted fresh latest");
    expect(screen.queryByText("evicted stale page")).toBeNull();
    expect(evictedFetches).toBeGreaterThan(0);

    await act(async () => history.push("/chat/ch_1/room-deep?message=target-1"));
    expect((await screen.findByLabelText(chatText.locatingMessage)).textContent).toContain("deep link target");
    expect(query.getQueryData<MessagePages>(messagesKey("ch_1", "room-deep"))?.pages).toHaveLength(2);
  } finally {
    cleanup();
    query.clear();
  }
});

it("preserves the composer draft and shows the exact plugin deny reason on 403 message.before_send deny (L-009)", async () => {
  const toastError = vi.spyOn(toast, "error").mockImplementation(() => "" as never);
  vi.spyOn(client, "POST").mockResolvedValue({
    error: { code: "plugin.denied", message: "denied by local-guard: secret leak" },
    response: new Response(null, { status: 403 }),
  } as never);
  const queryClient = setup();
  try {
    await waitFor(() => expect(queryClient.getQueryData(["channel-tools", "ch_1"])).toEqual(channelTools));
    const input = screen.getByRole<HTMLTextAreaElement>("textbox", { name: chatText.messageContent });
    fireEvent.change(input, { target: { value: "机密内容草稿" } });
    fireEvent.click(screen.getByRole("button", { name: chatText.send }));
    await waitFor(() => expect(toastError).toHaveBeenCalledWith("denied by local-guard: secret leak"));
    expect(input.value).toBe("机密内容草稿");
    expect(toastError).not.toHaveBeenCalledWith(expect.stringContaining(chatText.theOutcomeMayBeUnknown));
    expect(screen.queryByText(chatText.theOutcomeMayBeUnknown)).toBeNull();
  } finally {
    queryClient.clear();
  }
});

it("re-checks a stale running channel turn after crossing 15m silence and stops submessages polling", async () => {
  const startedAt = "2026-12-03T10:00:00.000Z";
  const startedMs = Date.parse(startedAt);
  const staleAfterMs = 15 * 60 * 1000;
  vi.useFakeTimers({ now: startedMs + staleAfterMs - 1000 });

  const codexChannel = { id: "ch_codex", type: "codex", name: "Codex", online: true };
  const codexSession = { id: "codex:s-stale", channelID: "ch_codex", name: "Stale running session", lastMessageTime: startedAt };
  let messageReads = 0;
  let submessageReads = 0;

  mockRequest("GET", (path) => {
    if (path === "/api/v1/analyze/watches") return ok({ items: [] });
    if (path === "/api/v1/channels") return ok({ items: [codexChannel], pagination: {} });
    if (path === "/api/v1/channels/ch_codex/tools") return ok({ online: true, items: [{ name: "session.list", readOnly: true }] });
    if (path === "/api/v1/channels/ch_codex/sessions") return ok({ items: [codexSession], pagination: {} });
    if (path === "/api/v1/channels/ch_codex/sessions/codex%3As-stale") return ok(codexSession);
    if (path === "/api/v1/channels/ch_codex/sessions/codex%3As-stale/messages") {
      messageReads++;
      const expired = Date.now() - startedMs > staleAfterMs;
      return ok({
        items: [
          { id: "u1", sessionID: "codex:s-stale", isSelf: true, senderID: "user:dev@host", senderName: "dev@host", time: startedAt, type: "text", content: "Run check" },
          {
            id: "t1",
            sessionID: "codex:s-stale",
            isSelf: false,
            senderID: "agent:codex",
            senderName: "Codex",
            time: startedAt,
            type: "text",
            content: "",
            replyTo: "u1",
            status: expired ? "interrupted" : "running",
            payload: { turn: { startedAt, durationMs: 0, stats: { steps: 1, texts: 0, reasoning: 0, tools: 1, failedTools: 0 } } },
          },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/channels/ch_codex/sessions/codex%3As-stale/messages/t1/submessages") {
      submessageReads++;
      const expired = Date.now() - startedMs > staleAfterMs;
      return ok({
        items: [
          {
            id: "blk_1",
            position: 0,
            type: "tool",
            status: expired ? "interrupted" : "running",
            data: { name: "shell", title: "Run build" },
          },
        ],
        pagination: { has_more_after: false },
      });
    }
    return unexpectedRequest("GET", path);
  });

  const history = createMemoryHistory({ initialEntries: ["/chat/ch_codex/codex:s-stale"] });
  const query = setup("", history);
  try {
    await act(async () => { await vi.advanceTimersByTimeAsync(100); });
    const workingBtn = screen.getByRole("button", { name: new RegExp(assistantText.working) });
    expect(workingBtn.getAttribute("aria-expanded")).toBe("false");
    expect(messageReads).toBe(1);
    expect(submessageReads).toBe(0);

    fireEvent.click(workingBtn);
    await act(async () => { await vi.advanceTimersByTimeAsync(100); });
    expect(workingBtn.getAttribute("aria-expanded")).toBe("true");
    expect(submessageReads).toBe(1);

    await act(async () => { await vi.advanceTimersByTimeAsync(6500); });

    expect(messageReads).toBeGreaterThanOrEqual(2);
    expect(screen.queryByText(assistantText.working)).toBeNull();
    expect(screen.getAllByText(new RegExp(assistantText.interrupted)).length).toBeGreaterThan(0);

    const settledMessages = messageReads;
    const settledSubmessages = submessageReads;
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
    expect(messageReads).toBe(settledMessages);
    expect(submessageReads).toBe(settledSubmessages);
  } finally {
    vi.useRealTimers();
    query.clear();
  }
});

it("Final Gate MUST-2: View events from a chat message menu navigates with view=any, channelID, and messageID", async () => {
  stored = [later];
  const history = createMemoryHistory({ initialEntries: ["/chat/ch_1/room"] });
  const query = setup("", history);
  try {
    await waitFor(() => expect(reads.length).toBeGreaterThan(0));
    await act(async () => reads[0].respond());
    const msgEl = await screen.findByText("later message");
    const row = msgEl.closest('[data-mid="m2"]') as HTMLElement;
    fireEvent.mouseEnter(row.firstElementChild!);
    const menuTrigger = await waitFor(() => {
      const btn = row.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]');
      expect(btn).not.toBeNull();
      return btn!;
    });
    fireEvent.pointerDown(menuTrigger, { button: 0, ctrlKey: false });
    fireEvent.click(menuTrigger);
    const viewEventsItem = await screen.findByText(eventsText.viewEvents);
    fireEvent.click(viewEventsItem);
    await waitFor(() => {
      const url = new URL(history.location.href, "http://localhost");
      expect(url.pathname).toBe("/events");
      expect(url.searchParams.get("view")).toBe("any");
      expect(url.searchParams.get("channelID")).toBe("ch_1");
      expect(url.searchParams.get("messageID")).toBe("m2");
    });
  } finally {
    query.clear();
  }
});

it("M4: removes a message immediately when message.removed arrives with {sessionID, id}", async () => {
  stored = [earlier, later];
  const query = setup();
  try {
    await waitFor(() => expect(reads.length).toBeGreaterThan(0));
    await act(async () => reads[0].respond());
    expect(await screen.findByText("earlier message")).toBeTruthy();
    expect(screen.getByText("later message")).toBeTruthy();

    await act(async () =>
      listeners.forEach((fn) =>
        fn({
          id: "evt-removed-m2",
          source: "/channels/ch_1",
          type: "message.removed",
          data: { sessionID: "room", id: "m2" },
        }),
      ),
    );
    await waitFor(() => expect(screen.queryByText("later message")).toBeNull());
    expect(screen.getByText("earlier message")).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("keeps attach button interactive while desktop chooseFiles is pending and sends uploaded attachments via upload queue", async () => {
  stored = [earlier];
  const prevBridge = window.morningBridge;
  let resolvePick: ((value: { files?: { handle: string; name: string; size: number }[] }) => void) | undefined;
  const chooseFiles = vi.fn(
    () =>
      new Promise<{ files?: { handle: string; name: string; size: number }[] }>((resolve) => {
        resolvePick = resolve;
      }),
  );
  const uploadFile = vi.fn(async () => {});
  const sendPost = vi.fn(async () => ok({ id: "sent_1" }));
  mockRequest("POST", (path) => {
    if (path === `${channelPath}/messages`) return sendPost();
    return unexpectedRequest("POST", path);
  });

  window.morningBridge = {
    version: 1,
    localAdministrator: true,
    channel: <T,>() => {
      let emitted = false;
      return {
        close: vi.fn(),
        async *[Symbol.asyncIterator]() {
          if (emitted) return;
          emitted = true;
          yield {
            progress: 12,
            total: 12,
            response: {
              status: 200,
              statusText: "OK",
              headers: { "content-type": "application/json" },
              body: btoa(JSON.stringify({
                code: "ok",
                data: {
                  ref: "media://file_0000000000e008000000000055",
                  name: "photo.png",
                  mimeType: "image/png",
                  size: 12,
                },
              })),
            },
          } as T;
        },
      };
    },
    stream: vi.fn(),
    events: vi.fn(),
    request: vi.fn(),
    chooseFiles,
    uploadFile,
    uploadBytes: vi.fn(),
  };

  const query = setup();
  try {
    await waitFor(() => expect(reads.length).toBeGreaterThan(0));
    await act(async () => reads[0].respond());
    expect(await screen.findByText("earlier message")).toBeTruthy();

    const attachBtn = screen.getByRole("button", { name: /附加文件|Attach file/ });
    fireEvent.click(attachBtn);
    expect(chooseFiles).toHaveBeenCalledTimes(1);
    expect((attachBtn as HTMLButtonElement).disabled).toBe(false);

    await act(async () => {
      resolvePick?.({ files: [{ handle: "h_1", name: "photo.png", size: 12 }] });
    });

    await waitFor(() => expect(screen.getByText("photo.png")).toBeTruthy());
    const sendBtn = screen.getByRole("button", { name: chatText.send });
    await waitFor(() => expect((sendBtn as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(sendBtn);
    await waitFor(() => expect(sendPost).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(screen.queryByText("photo.png")).toBeNull());
  } finally {
    window.morningBridge = prevBridge;
    query.clear();
  }
});

it("M1/M2/M3: locks attachment removal while sending, hides retry for consumed desktop handles, and preserves new uploads across same-session jumps", async () => {
  stored = [earlier, later];
  const prevBridge = window.morningBridge;
  let resolveFirstSend: ((value: unknown) => void) | undefined;
  let sendCount = 0;
  mockRequest("POST", (path) => {
    if (path === `${channelPath}/messages`) {
      sendCount += 1;
      if (sendCount === 1) {
        return new Promise((resolve) => {
          resolveFirstSend = resolve;
        });
      }
      return Promise.resolve(ok({ id: `sent_${sendCount}` }));
    }
    return unexpectedRequest("POST", path);
  });

  let uploadAttempt = 0;
  const uploadFileMock = vi.fn(async () => {});
  const chooseFiles = vi.fn()
    .mockResolvedValueOnce({ files: [{ handle: "h_1", name: "photo.png", size: 12 }] })
    .mockResolvedValueOnce({ files: [{ handle: "h_fail", name: "broken.png", size: 12 }] });

  window.morningBridge = {
    version: 1,
    localAdministrator: true,
    channel: <T,>() => {
      uploadAttempt += 1;
      const current = uploadAttempt;
      let emitted = false;
      return {
        close: vi.fn(),
        async *[Symbol.asyncIterator]() {
          if (emitted) return;
          emitted = true;
          if (current === 1) {
            yield {
              progress: 12,
              total: 12,
              response: {
                status: 200,
                statusText: "OK",
                headers: { "content-type": "application/json" },
                body: btoa(JSON.stringify({
                  code: "ok",
                  data: {
                    ref: "media://file_0000000000e008000000000066",
                    name: "photo.png",
                    mimeType: "image/png",
                    size: 12,
                  },
                })),
              },
            } as T;
            return;
          }
          yield {
            progress: 12,
            total: 12,
            response: {
              status: 503,
              statusText: "Service Unavailable",
              headers: { "content-type": "application/json" },
              body: btoa('{"code":"common.unavailable","message":"upstream 503"}'),
            },
          } as T;
        },
      };
    },
    stream: vi.fn(),
    events: vi.fn(),
    request: vi.fn(),
    chooseFiles,
    uploadFile: uploadFileMock,
    uploadBytes: vi.fn(),
  };

  vi.spyOn(toast, "error").mockImplementation(() => "");
  const query = setup();
  try {
    await waitFor(() => expect(reads.length).toBeGreaterThan(0));
    await act(async () => reads[0].respond());
    expect(await screen.findByText("earlier message")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /附加文件|Attach file/ }));
    await waitFor(() => expect(screen.getByText("photo.png")).toBeTruthy());

    const sendBtn = screen.getByRole("button", { name: chatText.send });
    fireEvent.click(sendBtn);
    await waitFor(() => expect(sendCount).toBe(1));

    const removeBtn = screen.getByRole("button", { name: /移除 photo\.png|Remove photo\.png/ });
    expect((removeBtn as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(removeBtn);
    expect(screen.getByText("photo.png")).toBeTruthy();

    await act(async () => {
      resolveFirstSend?.({
        error: { code: "common.conflict", message: "conflict" },
        response: new Response(null, { status: 409 }),
      });
    });

    await waitFor(() => expect((screen.getByRole("button", { name: /移除 photo\.png|Remove photo\.png/ }) as HTMLButtonElement).disabled).toBe(false));
    expect(screen.getByText("photo.png")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: chatText.send }));
    await waitFor(() => expect(sendCount).toBe(2));
    await waitFor(() => expect(screen.queryByText("photo.png")).toBeNull());

    fireEvent.click(screen.getByRole("button", { name: /附加文件|Attach file/ }));
    await waitFor(() => expect(screen.getByText("broken.png")).toBeTruthy());
    await waitFor(() => expect(uploadFileMock).toHaveBeenCalledTimes(2));
    expect(screen.queryByRole("button", { name: assistantText.retryUpload })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /移除 broken\.png|Remove broken\.png/ }));
    await waitFor(() => expect(screen.queryByText("broken.png")).toBeNull());
  } finally {
    window.morningBridge = prevBridge;
    query.clear();
  }
});

it("M3: keeps send lock across same-session jump and never cancels unrelated uploads on prior send success", async () => {
  stored = [earlier, later];
  const prevBridge = window.morningBridge;
  let resolveSend: ((value: unknown) => void) | undefined;
  mockRequest("GET", (path) => {
    if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true });
    if (path === `${messagesPath}/m1`) return ok(earlier);
    return chatGet(path);
  });
  mockRequest("POST", (path) => {
    if (path === `${channelPath}/messages`) {
      return new Promise((resolve) => {
        resolveSend = resolve;
      });
    }
    return unexpectedRequest("POST", path);
  });

  const chooseFiles = vi.fn(async () => ({ files: [{ handle: "h_jump", name: "after-jump.png", size: 12 }] }));
  window.morningBridge = {
    version: 1,
    localAdministrator: true,
    channel: vi.fn(),
    stream: vi.fn(),
    events: vi.fn(),
    request: vi.fn(),
    chooseFiles,
    uploadFile: vi.fn(),
    uploadBytes: vi.fn(),
  };

  const history = createMemoryHistory({ initialEntries: ["/chat/ch_1/room"] });
  const query = setup("", history);

  try {
    await waitFor(() => expect(reads.length).toBeGreaterThan(0));
    await act(async () => reads[0].respond());
    expect(await screen.findByText("earlier message")).toBeTruthy();

    const textbox = screen.getByRole("textbox", { name: chatText.messageContent });
    fireEvent.change(textbox, { target: { value: "hello before jump" } });
    fireEvent.click(screen.getByRole("button", { name: chatText.send }));
    await waitFor(() => expect(resolveSend).toBeDefined());

    await act(async () => {
      history.push("/chat/ch_1/room?message=m1");
    });
    await waitFor(() => expect(reads.length).toBeGreaterThan(1));
    await act(async () => reads[reads.length - 1].respond());

    fireEvent.click(screen.getByRole("button", { name: /附加文件|Attach file/ }));
    expect(chooseFiles).not.toHaveBeenCalled();

    await act(async () => {
      resolveSend?.(ok({ id: "sent_jump" }));
    });
    await waitFor(() => {
      fireEvent.click(screen.getByRole("button", { name: /附加文件|Attach file/ }));
      expect(chooseFiles).toHaveBeenCalledTimes(1);
    });
  } finally {
    window.morningBridge = prevBridge;
    query.clear();
  }
});
