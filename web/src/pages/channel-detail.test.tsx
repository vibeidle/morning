// @vitest-environment jsdom
import { channelsText } from "@/locales/channels";
import { automationsText } from "@/locales/automations";
import { chatText } from "@/locales/chat";
import { formatMessage } from "@/locales/format-message";
import { pluginsChinese } from "@/locales/plugins";
import { shared } from "@/locales/shared";
import { chooseLocale } from "@/locales/locale-state";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { beforeEach, afterEach, expect, it, vi } from "vitest";
import { ChannelWorkspace } from "@/components/channel/channel-workspace";
import { RegisterSubnavToggleContext, type SubnavToggle } from "@/components/layout/page";
import { SourceScope } from "@/components/source-scope";
import { client, type Schemas } from "@/lib/api";
import { events } from "@/lib/events";
import ChannelDetailPage from "./channel-detail";
import ChannelInfoPage, { ChannelNamesSection } from "./channel-info";
import ChannelToolsPage from "./channel-tools";

beforeEach(() => chooseLocale("zh-Hans"));

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = ((media: string) => ({ matches: true, media, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
  if (typeof globalThis.ResizeObserver === "undefined") {
    globalThis.ResizeObserver = class ResizeObserver {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
  }
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });
let query: QueryClient;
afterEach(() => { cleanup(); query?.clear(); vi.useRealTimers(); vi.restoreAllMocks(); });

function mount(
  items: () => Schemas["http.ChannelTaskResp"][],
  remote = false,
  admin = true,
  contacts?: (after?: string) => unknown,
  tools?: unknown[],
  initialPath = "/channels/ch_tasks",
) {
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  const paths = new Set<string>();
  vi.spyOn(client, "GET").mockImplementation(((path: string, options: { params?: { query?: { after?: string } } }) => {
    paths.add(path);
    return Promise.resolve(ok(
    path === "/api/v1/channels/{channelID}" ? { id: "ch_tasks", type: "fixture", name: "Task source", online: true, remote, morningID: "mo_owner", morningName: "NAS" } :
    path === "/api/v1/channels/{channelID}/tasks" ? { items: items() } :
    path === "/api/v1/channels/{channelID}/tools" ? { items: tools ?? [] } :
    path === "/api/v1/channels/{channelID}/contacts" && contacts ? contacts(options.params?.query?.after) : { items: [], pagination: {} },
    ));
  }) as never);
  query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin, channelPermissions: [{ channelID: "ch_tasks", readOnly: true }] });
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app", component: ChannelWorkspace });
  const detail = createRoute({ getParentRoute: () => app, path: "/channels/$channelID", staticData: { channelSubnav: "view" as const }, component: ChannelDetailPage });
  const info = createRoute({ getParentRoute: () => app, path: "/channels/$channelID/info", component: ChannelInfoPage });
  const toolsRoute = createRoute({ getParentRoute: () => app, path: "/channels/$channelID/tools", staticData: { channelSubnav: "tools" as const }, component: ChannelToolsPage });
  const router = createRouter({
    routeTree: root.addChildren([app.addChildren([detail, info, toolsRoute])]),
    history: createMemoryHistory({ initialEntries: [initialPath] }),
  });
  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  return paths;
}

it("shows running and pending tasks and polls progress only while visible", async () => {
  let current = 10;
  let hidden = false;
  vi.spyOn(document, "visibilityState", "get").mockImplementation(() => hidden ? "hidden" : "visible");
  mount(() => [
    { id: "idx", type: "index", title: "Index sessions", state: "running", progress: { current, total: 100, unit: "sessions" }, startedAt: "2026-11-06T10:00:00Z", updatedAt: "2026-11-06T10:00:00Z" },
    { id: "send-1", type: "send", title: "Send reply", state: "pending", startedAt: "2026-11-06T10:00:00Z", updatedAt: "2026-11-06T10:00:00Z" },
  ], false, true, undefined, undefined, "/channels/ch_tasks/info");
  const list = await screen.findByRole("list", { name: channelsText.currentTasks });
  expect(within(list).getByText("Index sessions")).toBeTruthy();
  expect(within(list).getByText(shared.statusRunning)).toBeTruthy();
  expect(within(list).getByText("Send reply")).toBeTruthy();
  expect(within(list).getByText(shared.statusQueued)).toBeTruthy();
  expect(within(list).getByText("10 / 100 sessions")).toBeTruthy();
  vi.useFakeTimers();
  await act(async () => { await query.invalidateQueries({ queryKey: ["channel-tasks"] }); });
  current = 40;
  await act(async () => { await vi.advanceTimersByTimeAsync(2001); });
  expect(within(list).getByText("40 / 100 sessions")).toBeTruthy();
  hidden = true;
  await act(async () => { document.dispatchEvent(new Event("visibilitychange")); });
  current = 70;
  await act(async () => { await vi.advanceTimersByTimeAsync(4001); });
  expect(within(list).getByText("40 / 100 sessions")).toBeTruthy();
  hidden = false;
  await act(async () => { document.dispatchEvent(new Event("visibilitychange")); await vi.advanceTimersByTimeAsync(2001); });
  expect(within(list).getByText("70 / 100 sessions")).toBeTruthy();
});

it("shows an empty state when the Channel reports no tasks", async () => {
  mount(() => [], false, true, undefined, undefined, "/channels/ch_tasks/info");
  expect(await screen.findByText(channelsText.noTasks)).toBeTruthy();
});

it("runs an empty object-schema tool inline with an empty object and no arguments editor", async () => {
  const post = vi.spyOn(client, "POST").mockResolvedValue(ok({ result: { status: "ok" } }) as never);
  mount(() => [], false, true, undefined, [{ name: "example.empty", readOnly: true, inputSchema: { type: "object", properties: {}, additionalProperties: false } }], "/channels/ch_tasks/tools");
  fireEvent.click(await screen.findByRole("link", { name: /example\.empty/ }));
  await screen.findByText(channelsText.noParametersRequired);
  expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("example.empty");
  expect(screen.queryByRole("textbox")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: channelsText.run }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/channels/{channelID}/call", expect.objectContaining({ body: expect.objectContaining({ name: "example.empty", arguments: {} }) })));
});

it("validates optional tool fields against parsed objects and explains invalid JSON", async () => {
  const post = vi.spyOn(client, "POST").mockResolvedValue(ok({ result: { status: "ok" } }) as never);
  mount(() => [], false, true, undefined, [{ name: "example.optional", readOnly: true, inputSchema: { type: "object", properties: { query: { type: "string" } }, additionalProperties: false } }], "/channels/ch_tasks/tools");
  fireEvent.click(await screen.findByRole("link", { name: /example\.optional/ }));
  const run = await screen.findByRole<HTMLButtonElement>("button", { name: channelsText.run });
  expect(run.disabled).toBe(false);
  fireEvent.click(screen.getByRole("button", { name: automationsText.advancedJson }));
  const input = screen.getByRole("textbox", { name: automationsText.functionInputJsonObject });
  fireEvent.change(input, { target: { value: "{" } });
  expect(screen.getByRole("alert").textContent).toContain(automationsText.enterValidJson);
  expect(run.disabled).toBe(true);
  fireEvent.change(input, { target: { value: "{}" } });
  fireEvent.click(run);
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/channels/{channelID}/call", expect.objectContaining({ body: { name: "example.optional", arguments: {}, stream: false } })));
});

it("sorts named directory contacts before blank names and shows a muted fallback", async () => {
  mount(() => [], false, true, () => ({ items: [
    { id: "contact_blank", name: "   ", displayName: "", remark: "First fallback" },
    { id: "contact_named", name: "Alice", displayName: "Alice", remark: "" },
    { id: "contact_symbols", name: "!", displayName: "##", remark: "Second fallback" },
  ], pagination: {} }), [{ name: "sync.pull", readOnly: true }, { name: "contact.get", readOnly: true }]);
  const sidebar = await screen.findByRole("complementary", { name: channelsText.directory });
  await within(sidebar).findByText("Alice");
  const links = within(sidebar).getAllByRole("link");
  expect(links[0].textContent).toContain("Alice");
  expect(links[1].textContent).toContain("First fallback");
  expect(links[2].textContent).toContain("Second fallback");
  expect(links[1].querySelector(".text-muted-foreground")?.textContent).toBe("First fallback");
});

it("retries the failed contacts continuation instead of rereading page one", async () => {
  const cursors: (string | undefined)[] = [];
  let offline = true;
  mount(() => [], false, true, after => {
    cursors.push(after);
    if (after && offline) throw new TypeError("Offline");
    return { items: [{ id: after ? "contact-b" : "contact-a", name: after ? "Second contact" : "First contact" }], pagination: after ? {} : { has_more_after: true, after_cursor: "next" } };
  }, [{ name: "sync.pull", readOnly: true }, { name: "contact.get", readOnly: true }]);
  const sidebar = await screen.findByRole("complementary", { name: channelsText.directory });
  fireEvent.click(await within(sidebar).findByRole("button", { name: shared.loadMore }));
  const alert = within(await screen.findByRole("alert"));
  offline = false;
  fireEvent.click(alert.getByRole("button", { name: shared.retry }));
  await within(sidebar).findByText("First contact");
  expect(cursors).toEqual([undefined, "next", "next"]);
  expect(within(sidebar).getByText("Second contact")).toBeTruthy();
});

it("opens a granted Channel with only the sharing APIs", async () => {
  const paths = mount(() => [], false, false, undefined, undefined, "/channels/ch_tasks/info");
  expect(await screen.findByText(channelsText.noTasks)).toBeTruthy();
  expect(screen.queryByText(channelsText.basicInfoSection)).toBeNull();
  expect(paths).toEqual(new Set(["/api/v1/channels/{channelID}", "/api/v1/channels/{channelID}/tasks", "/api/v1/channels/{channelID}/tools"]));
});

it("edits owner fields and keeps validation and conflict errors next to the form", async () => {
 let status = 409;
 vi.spyOn(client, "PUT").mockImplementation((async (_path: string, request: {body: unknown}) => {
  if (status === 200) return ok({ ...channel, ...request.body as object });
  return {error: {code:status, message:status === 409 ? "Name already in use" : "Alias cannot contain /"}, response:new Response(null,{status})};
 }) as never);
 const channel = {id:"ch_fixture", morningID:"mo_fixture", type:"fixture", name:"bob", alias:"", comment:""};
 query = new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}});
 render(<QueryClientProvider client={query}><ChannelNamesSection channel={channel}/><SourceScope channelID={channel.id}/></QueryClientProvider>);
 fireEvent.change(screen.getByLabelText(channelsText.name),{target:{value:"alice"}});
 fireEvent.change(screen.getByLabelText(channelsText.alias),{target:{value:"bj"}});
 fireEvent.change(screen.getByLabelText(channelsText.note),{target:{value:"owner note"}});
 fireEvent.click(screen.getByRole("button",{name:channelsText.saveNames}));
 expect(await screen.findByText("Name already in use")).toBeTruthy();
 status=400;
 fireEvent.change(screen.getByLabelText(channelsText.alias),{target:{value:"x/y"}});
 fireEvent.click(screen.getByRole("button",{name:channelsText.saveNames}));
 expect(await screen.findByText("Alias cannot contain /")).toBeTruthy();
 status=200;
 fireEvent.change(screen.getByLabelText(channelsText.alias),{target:{value:"bj"}});
 fireEvent.click(screen.getByRole("button",{name:channelsText.saveNames}));
 await vi.waitFor(()=>expect(query.getQueryData(["channel","ch_fixture"])).toMatchObject({name:"alice",alias:"bj",comment:"owner note"}));
 expect(screen.getByText(`bj · ${shared.allSessions}`)).toBeTruthy();
 expect(screen.queryByRole("alert")).toBeNull();
});

it("keeps remote owner names read-only while saving the local alias and comment", async () => {
 const channel = {id:"ch_remote", morningID:"mo_owner", morningName:"NAS", remote:true, type:"fixture", name:"alice", alias:"", comment:""};
 vi.spyOn(client,"PUT").mockImplementation((async (_path:string,request:{body:Record<string,unknown>}) => {
   if ("name" in request.body) return {error:{code:"common.permission_denied",message:"Owner name is read-only"},response:new Response(null,{status:403})};
   return ok({...channel,...request.body});
 }) as never);
 query = new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}});
 render(<QueryClientProvider client={query}><ChannelNamesSection channel={channel}/></QueryClientProvider>);
 expect((screen.getByLabelText(channelsText.name) as HTMLInputElement).disabled).toBe(true);
 fireEvent.change(screen.getByLabelText(channelsText.alias),{target:{value:"remote-alice"}});
 fireEvent.change(screen.getByLabelText(channelsText.note),{target:{value:"local note"}});
 fireEvent.click(screen.getByRole("button",{name:channelsText.saveNames}));
 await vi.waitFor(()=>expect(query.getQueryData(["channel","ch_remote"])).toMatchObject({name:"alice",alias:"remote-alice",comment:"local note"}));
 expect(screen.queryByRole("alert")).toBeNull();
});

it("opens remote Channels on the same read pages without sync, backup or task controls", async () => {
 mount(() => [], true, true, undefined, [{ name: "sync.pull", readOnly: true }, { name: "contact.get", readOnly: true }, { name: "group.get", readOnly: true }]);
 expect(await screen.findByText(`NAS${channelsText.remoteSuffix}`)).toBeTruthy();
 const sidebar = await screen.findByRole("complementary", { name: channelsText.directory });
 expect(within(sidebar).getByRole("button", { name: new RegExp(channelsText.groupsSection) })).toBeTruthy();
 expect(within(sidebar).getByRole("button", { name: new RegExp(channelsText.contactsSection) })).toBeTruthy();
 expect(screen.queryByRole("button",{name:new RegExp(channelsText.fullSync)})).toBeNull();
 expect(screen.queryByText(channelsText.messageBackup)).toBeNull();
 expect(screen.queryByText(channelsText.noTasks)).toBeNull();
});

it("AC-2: renders Open tools CTA without Directory/Tools/Events tabs for a pure tool Channel", async () => {
  mount(() => [], false, true, undefined, [
    { name: "channel.info", readOnly: true },
    { name: "rpa.click", readOnly: false },
  ]);
  await screen.findByText(channelsText.toolOnlyOverviewHint);
  expect(screen.getByRole("link", { name: channelsText.openTools })).toBeTruthy();
  expect(screen.queryByRole("navigation", { name: channelsText.channelViews })).toBeNull();
  expect(screen.queryByRole("tab", { name: channelsText.tools })).toBeNull();
  expect(screen.queryByRole("tab", { name: channelsText.events })).toBeNull();
  expect(screen.queryByText(channelsText.messageBackup)).toBeNull();
});

it("AC-3: renders sidebar Chats/Contacts switcher and Tasks card on landing while keeping Backup and Full sync on /info for a generic fallback IM Channel", async () => {
  mount(() => [
    { id: "sync-1", type: "sync", title: "Sync history", state: "running", progress: { current: 5, total: 20, unit: "chats" }, startedAt: "2026-12-03T10:00:00Z", updatedAt: "2026-12-03T10:00:00Z" },
  ], false, true, undefined, [
    { name: "channel.info", readOnly: true },
    { name: "session.list", readOnly: true },
    { name: "message.list", readOnly: true },
    { name: "message.send", readOnly: false },
    { name: "sync.pull", readOnly: true },
    { name: "contact.get", readOnly: true },
    { name: "group.get", readOnly: true },
  ]);
  const switcher = await screen.findByRole("navigation", { name: channelsText.channelViews });
  expect(within(switcher).getByRole("link", { name: channelsText.chatsMode }).getAttribute("aria-current")).toBe("page");
  expect(within(switcher).getByRole("link", { name: channelsText.contactsMode })).toBeTruthy();
  expect(screen.getByText(channelsText.connectionAndSource)).toBeTruthy();
  expect(await screen.findByText("Sync history")).toBeTruthy();
  expect(screen.getByText("5 / 20 chats")).toBeTruthy();
  expect(screen.queryByRole("tab", { name: channelsText.tools })).toBeNull();
  expect(screen.queryByRole("tab", { name: channelsText.events })).toBeNull();
  expect(screen.queryByText(channelsText.messageBackup)).toBeNull();
  expect(screen.queryByText(channelsText.localCollection)).toBeNull();

  cleanup();
  query?.clear();
  mount(() => [], false, true, undefined, [
    { name: "channel.info", readOnly: true },
    { name: "session.list", readOnly: true },
    { name: "message.list", readOnly: true },
    { name: "message.send", readOnly: false },
    { name: "sync.pull", readOnly: true },
    { name: "contact.get", readOnly: true },
    { name: "group.get", readOnly: true },
  ], "/channels/ch_tasks/info");
  await screen.findByText(channelsText.noTasks);
  expect(screen.getByRole("button", { name: new RegExp(channelsText.fullSync) })).toBeTruthy();
  expect(screen.getByText(channelsText.messageBackup)).toBeTruthy();
  expect(screen.getByText(channelsText.basicInfoSection)).toBeTruthy();
});

it("AC-1: restores ChannelTasksCard and LocalAgentOverviewPanel on built-in local agent overview without BackupCard", async () => {
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  vi.spyOn(client, "GET").mockImplementation(((path: string) => Promise.resolve(ok(
    path === "/api/v1/channels/{channelID}" ? { id: "ch_codex", type: "codex", name: "Codex", online: true, morningID: "mo_owner" } :
    path === "/api/v1/channels/{channelID}/tasks" ? {
      items: [{
        id: "idx-codex",
        type: "index",
        title: "Index Codex sessions",
        state: "running",
        progress: { current: 42, total: 100, unit: "sessions" },
        startedAt: "2026-12-03T10:00:00Z",
        updatedAt: "2026-12-03T10:00:00Z",
      }],
    } :
    path === "/api/v1/channels/{channelID}/tools" ? { online: true, items: [{ name: "session.list", readOnly: true }, { name: "message.list", readOnly: true }] } :
    path === "/api/v1/channels/{channelID}/sessions" ? { items: [{ id: "ses_1", channelID: "ch_codex", name: "Build Phase 1", content: "hi" }], pagination: {} } :
    path === "/api/v1/local-agents" ? {
      items: [{
        agent: "codex",
        channelType: "codex",
        title: "Codex",
        supported: true,
        available: true,
        sourcePath: "/Users/dev/.codex",
        enabled: true,
        online: true,
        processState: "online",
      }],
    } :
    { items: [], pagination: {} },
  ))) as never);
  query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app", component: ChannelWorkspace });
  const detail = createRoute({ getParentRoute: () => app, path: "/channels/$channelID", staticData: { channelSubnav: "view" as const }, component: ChannelDetailPage });
  const router = createRouter({
    routeTree: root.addChildren([app.addChildren([detail])]),
    history: createMemoryHistory({ initialEntries: ["/channels/ch_codex"] }),
  });
  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);

  const sidebar = await screen.findByRole("complementary", { name: chatText.conversations });
  expect(await within(sidebar).findByText("Build Phase 1")).toBeTruthy();
  expect(await screen.findByText("Index Codex sessions")).toBeTruthy();
  expect(screen.getByText("42 / 100 sessions")).toBeTruthy();
  expect(await screen.findByText(channelsText.localCollection)).toBeTruthy();
  expect(screen.getByText("/Users/dev/.codex")).toBeTruthy();
  expect(screen.getByRole("switch", { name: formatMessage(channelsText.localAgentSwitch, { name: "Codex" }) })).toBeTruthy();
  expect(screen.queryByText(channelsText.messageBackup)).toBeNull();
});

it("AC-2: hides Directory and Full sync while keeping BackupCard on /info for a session-only custom Channel", async () => {
  mount(() => [], false, true, undefined, [
    { name: "session.list", readOnly: true },
    { name: "message.list", readOnly: true },
  ], "/channels/ch_tasks/info");
  await screen.findByText(channelsText.noTasks);
  expect(screen.queryByRole("link", { name: channelsText.directory })).toBeNull();
  expect(screen.queryByRole("button", { name: new RegExp(channelsText.fullSync) })).toBeNull();
  expect(screen.getByText(channelsText.messageBackup)).toBeTruthy();
});

it("AC-2: keeps LocalAgentOverviewPanel on /info for a local coding agent while hiding Directory, Full sync, and BackupCard", async () => {
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  vi.spyOn(client, "GET").mockImplementation(((path: string) => Promise.resolve(ok(
    path === "/api/v1/channels/{channelID}" ? { id: "ch_claude", type: "claude-code", name: "Claude Code", online: true, morningID: "mo_owner" } :
    path === "/api/v1/channels/{channelID}/tasks" ? { items: [] } :
    path === "/api/v1/channels/{channelID}/tools" ? { online: true, items: [{ name: "session.list", readOnly: true }, { name: "message.list", readOnly: true }] } :
    path === "/api/v1/local-agents" ? { items: [{ agent: "claude-code", channelType: "claude-code", title: "Claude Code", supported: true, available: true, sourcePath: "/Users/dev/.claude", enabled: true, online: true, processState: "online" }] } :
    { items: [], pagination: {} },
  ))) as never);
  query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app", component: ChannelWorkspace });
  const info = createRoute({ getParentRoute: () => app, path: "/channels/$channelID/info", component: ChannelInfoPage });
  const router = createRouter({ routeTree: root.addChildren([app.addChildren([info])]), history: createMemoryHistory({ initialEntries: ["/channels/ch_claude/info"] }) });
  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);

  expect(await screen.findByText(channelsText.localCollection)).toBeTruthy();
  expect(screen.getByText("/Users/dev/.claude")).toBeTruthy();
  expect(screen.queryByRole("button", { name: new RegExp(channelsText.fullSync) })).toBeNull();
  expect(screen.queryByText(channelsText.messageBackup)).toBeNull();
});

class TestPort {
  onmessage: ((event: MessageEvent) => void) | null = null;
  peer?: TestPort;
  closed = false;
  start() {}
  close() {
    this.closed = true;
  }
  postMessage(data: unknown) {
    if (this.closed || !this.peer || this.peer.closed) return;
    const peer = this.peer;
    queueMicrotask(() => {
      if (!peer.closed) peer.onmessage?.({ data } as MessageEvent);
    });
  }
}

function connectViewFrame(source: Window | null) {
  const port1 = new TestPort();
  const port2 = new TestPort();
  port1.peer = port2;
  port2.peer = port1;
  const replyWaiters = new Map<string, (msg: Record<string, unknown>) => void>();
  const eventWaiters: Array<(msg: Record<string, unknown>) => void> = [];
  const eventQueue: Array<Record<string, unknown>> = [];
  port2.onmessage = (event) => {
    const msg = event.data as Record<string, unknown>;
    if (typeof msg.id === "string" && replyWaiters.has(msg.id)) {
      const resolve = replyWaiters.get(msg.id)!;
      replyWaiters.delete(msg.id);
      resolve(msg);
      return;
    }
    const next = eventWaiters.shift();
    if (next) next(msg);
    else eventQueue.push(msg);
  };
  const nextEvent = () => {
    if (eventQueue.length > 0) return Promise.resolve(eventQueue.shift()!);
    return new Promise<Record<string, unknown>>((resolve) => eventWaiters.push(resolve));
  };
  const handshake = new MessageEvent("message", { source, data: { type: "morning-plugin-connect" } });
  Object.defineProperty(handshake, "ports", { value: [port1] });
  window.dispatchEvent(handshake);
  return {
    async exchange(message: { id: string } & Record<string, unknown>) {
      const pending = new Promise<Record<string, unknown>>((resolve) => {
        replyWaiters.set(message.id, resolve);
      });
      port2.postMessage(message);
      return await pending;
    },
    nextEvent,
    close() {
      port1.close();
      port2.close();
    },
  };
}

it("W3 AC-2: renders custom uiManifest.ui in 3-state loading/ready/error below 44px host topbar with orthogonal hasUpdate reload", async () => {
  const SHA_1 = "1".repeat(64);
  const SHA_2 = "2".repeat(64);
  let currentSha = SHA_1;
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  vi.spyOn(client, "GET").mockImplementation(((path: string) => Promise.resolve(ok(
    path === "/api/v1/channels/{channelID}"
      ? {
          id: "ch_custom",
          type: "custom-board",
          name: "Ops Board",
          online: true,
          morningID: "mo_owner",
          uiManifest: {
            ui: {
              document: "media://ch_custom/index.html",
              sha256: currentSha,
              bridge: 1,
              title: "Live Dashboard",
            },
          },
        }
      : path === "/api/v1/channels/{channelID}/tasks"
        ? { items: [] }
        : path === "/api/v1/channels/{channelID}/tools"
          ? { online: true, items: [{ name: "channel.info", readOnly: true }, { name: "board.refresh", readOnly: true }] }
          : { items: [], pagination: {} },
  ))) as never);
  query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app", component: ChannelWorkspace });
  const detail = createRoute({ getParentRoute: () => app, path: "/channels/$channelID", staticData: { channelSubnav: "view" as const }, component: ChannelDetailPage });
  const router = createRouter({
    routeTree: root.addChildren([app.addChildren([detail])]),
    history: createMemoryHistory({ initialEntries: ["/channels/ch_custom"] }),
  });
  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);

  expect(await screen.findByRole("heading", { level: 1, name: "Ops Board" })).toBeTruthy();
  expect(screen.queryByRole("tab", { name: /^(View|视图)$/ })).toBeNull();
  expect(screen.queryByRole("tab", { name: channelsText.tools })).toBeNull();
  expect(screen.queryByRole("tab", { name: channelsText.events })).toBeNull();

  const iframeTitle = formatMessage(channelsText.customViewTitle, { name: "Live Dashboard" });
  const frame = (await screen.findByTitle(iframeTitle)) as HTMLIFrameElement;
  expect(frame.getAttribute("sandbox")).toBe("allow-scripts");
  expect(frame.getAttribute("src")).toBe(`/api/v1/views/channel/ch_custom/${SHA_1}?scheme=light`);
  expect(document.querySelector("[data-view-status='loading']")).not.toBeNull();

  const bridge = connectViewFrame(frame.contentWindow);
  try {
    const readyReply = await bridge.exchange({ id: "r1", op: "ready" });
    expect(readyReply).toMatchObject({ id: "r1", value: { event: "theme" } });
    await waitFor(() => expect(document.querySelector("[data-view-status='ready']")).not.toBeNull());
    expect(screen.queryByText(pluginsChinese.ViewUpdateAvailable)).toBeNull();

    currentSha = SHA_2;
    await act(async () => {
      await query.refetchQueries({ queryKey: ["channel", "ch_custom"] });
    });
    await waitFor(() => {
      expect(screen.getByTitle(iframeTitle).getAttribute("src")).toBe(`/api/v1/views/channel/ch_custom/${SHA_2}?scheme=light`);
    });
    expect(screen.queryByText(pluginsChinese.ViewUpdateAvailable)).toBeNull();
  } finally {
    bridge.close();
  }
});

it("W3 AC-3 & AC-4: bridges files.get Blob, scoped kv CAS + 409 conflict, and admin-only host suggestion strip", async () => {
  const SHA_1 = "a".repeat(64);
  const ASSET_SHA = "f".repeat(64);
  const blobBytes = new Blob(["png-bytes"], { type: "image/png" });
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  const get = vi.spyOn(client, "GET").mockImplementation(((path: string) => {
    if (path === "/api/v1/channels/{channelID}") {
      return Promise.resolve(ok({
        id: "ch_bridge",
        type: "custom-board",
        name: "Bridge Board",
        online: true,
        morningID: "mo_owner",
        uiManifest: {
          ui: {
            document: "media://ch_bridge/index.html",
            sha256: SHA_1,
            bridge: 1,
            assets: { banner: { ref: "media://ch_bridge/banner.png", sha256: ASSET_SHA } },
          },
        },
      }));
    }
    if (path === "/api/v1/views/channel/{channelID}/file") {
      return Promise.resolve({ data: blobBytes, response: new Response(null, { status: 200 }) });
    }
    return Promise.resolve(ok({ items: [], pagination: {} }));
  }) as never);
  const put = vi.spyOn(client, "PUT").mockResolvedValue({
    error: {
      code: "common.conflict",
      message: "Revision mismatch",
      data: { scope: "channel:ch_bridge", key: "draft", value: "newer", revision: 4, updatedAt: "2026-12-03T01:00:00Z" },
    },
    response: new Response(null, { status: 409 }),
  } as never);

  const mountView = (admin: boolean) => {
    cleanup();
    query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    query.setQueryData(["me"], {
      kind: "apikey",
      admin,
      channelPermissions: [{ channelID: "ch_bridge", readOnly: false }],
    });
    const root = createRootRoute();
    const app = createRoute({ getParentRoute: () => root, id: "app", component: ChannelWorkspace });
    const detail = createRoute({ getParentRoute: () => app, path: "/channels/$channelID", staticData: { channelSubnav: "view" as const }, component: ChannelDetailPage });
    const router = createRouter({
      routeTree: root.addChildren([app.addChildren([detail])]),
      history: createMemoryHistory({ initialEntries: ["/channels/ch_bridge"] }),
    });
    render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  };

  mountView(true);
  const iframeTitle = formatMessage(channelsText.customViewTitle, { name: "Bridge Board" });
  const frame = (await screen.findByTitle(iframeTitle)) as HTMLIFrameElement;
  const adminBridge = connectViewFrame(frame.contentWindow);
  try {
    await adminBridge.exchange({ id: "ready", op: "ready" });

    const fileReply = await adminBridge.exchange({ id: "f1", op: "files.get", ref: "media://ch_bridge/banner.png" });
    expect(fileReply.value).toBeInstanceOf(Blob);
    expect((fileReply.value as Blob).type).toBe("image/png");
    expect(await (fileReply.value as Blob).text()).toBe("png-bytes");
    expect(get).toHaveBeenCalledWith("/api/v1/views/channel/{channelID}/file", {
      params: { path: { channelID: "ch_bridge" }, query: { ref: "media://ch_bridge/banner.png", sha256: ASSET_SHA } },
      headers: { "X-Morning-View": "channel:ch_bridge" },
      parseAs: "blob",
    });

    const kvReply = await adminBridge.exchange({
      id: "k1",
      op: "kv.set",
      scope: "admin",
      key: "draft",
      value: "mine",
      expectedRevision: 3,
    });
    expect(kvReply).toMatchObject({
      id: "k1",
      error: "Revision mismatch",
      status: 409,
      code: "common.conflict",
      current: { scope: "channel:ch_bridge", key: "draft", revision: 4 },
    });
    expect(put).toHaveBeenCalledWith(
      "/api/v1/views/kv",
      expect.objectContaining({
        body: { scope: "channel:ch_bridge", key: "draft", value: "mine", expectedRevision: 3 },
        headers: { "X-Morning-View": "channel:ch_bridge" },
      }),
    );

    await adminBridge.exchange({
      id: "p1",
      op: "publishContext",
      context: {
        summary: "2 follow-ups",
        suggestions: [{ label: "Send ack", text: "Received, on it." }],
      },
    });
    const strip = await screen.findByRole("region", { name: pluginsChinese.Suggestions });
    expect(frame.contains(strip)).toBe(false);
    const chip = within(strip).getByRole("button", { name: formatMessage(pluginsChinese.InsertSuggestion, { label: "Send ack" }) });
    const draftEvent = adminBridge.nextEvent();
    fireEvent.click(chip);
    expect(await draftEvent).toEqual(
      expect.objectContaining({
        type: "morning-plugin",
        event: "draft.insert",
        value: "Received, on it.",
        ackID: expect.any(String),
      }),
    );
  } finally {
    adminBridge.close();
  }

  mountView(false);
  const nonAdminFrame = (await screen.findByTitle(iframeTitle)) as HTMLIFrameElement;
  const nonAdminBridge = connectViewFrame(nonAdminFrame.contentWindow);
  try {
    await nonAdminBridge.exchange({ id: "ready-2", op: "ready" });
    await nonAdminBridge.exchange({
      id: "p2",
      op: "publishContext",
      context: {
        summary: "Admin only",
        suggestions: [{ label: "Hidden", text: "Should not render" }],
      },
    });
    expect(screen.queryByRole("region", { name: pluginsChinese.Suggestions })).toBeNull();
  } finally {
    nonAdminBridge.close();
  }
});

it("W3: respects uiManifest.builtinView without rendering a custom View tab", async () => {
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  vi.spyOn(client, "GET").mockImplementation(((path: string) => Promise.resolve(ok(
    path === "/api/v1/channels/{channelID}"
      ? {
          id: "ch_builtin",
          type: "custom-agent",
          name: "Agent Channel",
          online: true,
          morningID: "mo_owner",
          uiManifest: { builtinView: "agent-turn" },
        }
      : path === "/api/v1/channels/{channelID}/tasks"
        ? { items: [] }
        : path === "/api/v1/channels/{channelID}/tools"
          ? { online: true, items: [{ name: "session.list", readOnly: true }, { name: "message.list", readOnly: true }] }
          : { items: [], pagination: {} },
  ))) as never);
  query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app", component: ChannelWorkspace });
  const detail = createRoute({ getParentRoute: () => app, path: "/channels/$channelID", staticData: { channelSubnav: "view" as const }, component: ChannelDetailPage });
  const router = createRouter({
    routeTree: root.addChildren([app.addChildren([detail])]),
    history: createMemoryHistory({ initialEntries: ["/channels/ch_builtin"] }),
  });
  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);

  expect(await screen.findByRole("heading", { level: 1, name: "Agent Channel" })).toBeTruthy();
  expect(screen.queryByRole("tab", { name: /^(View|视图)$/ })).toBeNull();
  expect(screen.queryByTitle(/channel view/i)).toBeNull();
});

it("keeps /channels/x?tab=directory on a skeleton while /tools is pending and never rewrites the URL", async () => {
  let resolveTools!: (value: ReturnType<typeof ok>) => void;
  const toolsPending = new Promise<ReturnType<typeof ok>>((resolve) => { resolveTools = resolve; });
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  vi.spyOn(client, "GET").mockImplementation(((path: string) => {
    if (path === "/api/v1/channels/{channelID}") {
      return Promise.resolve(ok({ id: "ch_slow", type: "discord", name: "Slow IM", online: true, morningID: "mo_owner" }));
    }
    if (path === "/api/v1/channels/{channelID}/tools") return toolsPending;
    if (path === "/api/v1/channels/{channelID}/contacts") return Promise.resolve(ok({ items: [{ id: "c1", name: "Alice" }], pagination: {} }));
    return Promise.resolve(ok({ items: [], pagination: {} }));
  }) as never);
  query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app", component: ChannelWorkspace });
  const detail = createRoute({ getParentRoute: () => app, path: "/channels/$channelID", staticData: { channelSubnav: "view" as const }, component: ChannelDetailPage });
  const history = createMemoryHistory({ initialEntries: ["/channels/ch_slow?tab=directory"] });
  const router = createRouter({ routeTree: root.addChildren([app.addChildren([detail])]), history });
  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);

  await screen.findByRole("heading", { level: 1, name: channelsText.directory });
  expect(screen.queryByRole("complementary")).toBeNull();
  expect(history.location.href).toBe("/channels/ch_slow?tab=directory");
  expect(screen.queryByText(channelsText.connectionAndSource)).toBeNull();

  await act(async () => {
    resolveTools(ok({ online: true, items: [{ name: "contact.get", readOnly: true }] }));
  });
  const sidebar = await screen.findByRole("complementary", { name: channelsText.directory });
  expect(await within(sidebar).findByText("Alice")).toBeTruthy();
  expect(history.location.href).toBe("/channels/ch_slow?tab=directory");
});

it("shows recoverable tools LoadError on /channels/x?tab=directory when cold /tools fails and recovers on Retry without rewriting URL", async () => {
  let failTools = true;
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  vi.spyOn(client, "GET").mockImplementation(((path: string) => {
    if (path === "/api/v1/channels/{channelID}") {
      return Promise.resolve(ok({ id: "ch_err", type: "discord", name: "Flaky IM", online: true, morningID: "mo_owner" }));
    }
    if (path === "/api/v1/channels/{channelID}/tools") {
      if (failTools) {
        return Promise.resolve({
          error: { code: "common.unavailable", message: "Tools endpoint unavailable" },
          response: new Response(null, { status: 503 }),
        });
      }
      return Promise.resolve(ok({ online: true, items: [{ name: "contact.get", readOnly: true }] }));
    }
    if (path === "/api/v1/channels/{channelID}/contacts") {
      return Promise.resolve(ok({ items: [{ id: "c1", name: "Alice" }], pagination: {} }));
    }
    return Promise.resolve(ok({ items: [], pagination: {} }));
  }) as never);
  query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app", component: ChannelWorkspace });
  const detail = createRoute({ getParentRoute: () => app, path: "/channels/$channelID", staticData: { channelSubnav: "view" as const }, component: ChannelDetailPage });
  const history = createMemoryHistory({ initialEntries: ["/channels/ch_err?tab=directory"] });
  const router = createRouter({ routeTree: root.addChildren([app.addChildren([detail])]), history });
  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);

  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toContain(shared.loadErrorTitle(shared.resources.tools));
  expect(document.querySelector(".animate-pulse")).toBeNull();
  expect(screen.getByRole("heading", { level: 1, name: channelsText.directory })).toBeTruthy();
  expect(screen.getByRole("link", { name: "Flaky IM" })).toBeTruthy();
  expect(screen.queryByRole("complementary")).toBeNull();
  expect(history.location.href).toBe("/channels/ch_err?tab=directory");

  failTools = false;
  fireEvent.click(within(alert).getByRole("button", { name: shared.retry }));

  const sidebar = await screen.findByRole("complementary", { name: channelsText.directory });
  expect(await within(sidebar).findByText("Alice")).toBeTruthy();
  expect(screen.queryByRole("alert")).toBeNull();
  expect(history.location.href).toBe("/channels/ch_err?tab=directory");
});

it("avoids duplicate /tools queries and surfaces tools LoadError in ChannelDetailPage", async () => {
  let toolsCalls = 0;
  let failTools = true;
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  vi.spyOn(client, "GET").mockImplementation(((path: string) => {
    if (path === "/api/v1/channels/{channelID}") {
      return Promise.resolve(ok({ id: "ch_standalone", type: "discord", name: "Standalone IM", online: true, morningID: "mo_owner" }));
    }
    if (path === "/api/v1/channels/{channelID}/tools") {
      toolsCalls += 1;
      if (failTools) {
        return Promise.resolve({
          error: { code: "common.unavailable", message: "Upstream down" },
          response: new Response(null, { status: 503 }),
        });
      }
      return Promise.resolve(ok({ online: true, items: [{ name: "contact.get", readOnly: true }] }));
    }
    return Promise.resolve(ok({ items: [], pagination: {} }));
  }) as never);
  query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app", component: ChannelWorkspace });
  const detail = createRoute({ getParentRoute: () => app, path: "/channels/$channelID", staticData: { channelSubnav: "view" as const }, component: ChannelDetailPage });
  const history = createMemoryHistory({ initialEntries: ["/channels/ch_standalone?tab=directory"] });
  const router = createRouter({ routeTree: root.addChildren([app.addChildren([detail])]), history });
  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);

  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toContain(shared.loadErrorTitle(shared.resources.tools));
  expect(toolsCalls).toBe(1);
  expect(history.location.href).toBe("/channels/ch_standalone?tab=directory");

  failTools = false;
  fireEvent.click(within(alert).getByRole("button", { name: shared.retry }));
  await screen.findByText(channelsText.selectContactOrGroup);
  expect(screen.queryByRole("alert")).toBeNull();
  expect(toolsCalls).toBe(2);
  expect(history.location.href).toBe("/channels/ch_standalone?tab=directory");
});

it("AC-5: pushes live deep-link context and locale updates into a custom Channel view without remounting the iframe", async () => {
  const SHA_1 = "e".repeat(64);
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  vi.spyOn(events, "onGap").mockImplementation(() => () => {});
  vi.spyOn(client, "GET").mockImplementation(((path: string) => {
    if (path === "/api/v1/channels/{channelID}") {
      return Promise.resolve(ok({
        id: "chA",
        type: "discord",
        name: "Discord",
        online: true,
        morningID: "mo_owner",
        uiManifest: {
          ui: {
            document: "media://file_0193a8b2c4d570008000000000000001",
            sha256: SHA_1,
            bridge: 1,
            title: "Discord UI",
          },
        },
      }));
    }
    return Promise.resolve(ok({ items: [], pagination: {} }));
  }) as never);

  query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app", component: ChannelWorkspace });
  const detail = createRoute({
    getParentRoute: () => app,
    path: "/channels/$channelID",
    staticData: { channelSubnav: "view" as const },
    component: ChannelDetailPage,
  });
  const history = createMemoryHistory({ initialEntries: ["/channels/chA"] });
  const router = createRouter({ routeTree: root.addChildren([app.addChildren([detail])]), history });
  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);

  const iframeTitle = formatMessage(channelsText.customViewTitle, { name: "Discord UI" });
  const initialFrame = (await screen.findByTitle(iframeTitle)) as HTMLIFrameElement;
  const bridge = connectViewFrame(initialFrame.contentWindow);
  try {
    const readyReply = await bridge.exchange({ id: "r1", op: "ready" });
    expect(readyReply).toMatchObject({
      id: "r1",
      value: {
        event: "theme",
        context: { slot: "page", channelID: "chA", channelType: "discord", locale: "zh-Hans" },
      },
    });

    const firstPush = bridge.nextEvent();
    await act(async () => {
      await router.navigate({
        to: "/channels/$channelID",
        params: { channelID: "chA" },
        search: { session: "ses_1", message: "msg_1" } as never,
      });
    });
    expect(screen.getByTitle(iframeTitle)).toBe(initialFrame);
    expect(await firstPush).toMatchObject({
      type: "morning-plugin",
      event: "context",
      value: {
        slot: "page",
        channelID: "chA",
        channelType: "discord",
        locale: "zh-Hans",
        sessionID: "ses_1",
        messageID: "msg_1",
        canWrite: true,
        isAdmin: true,
        layout: { docked: true, subnav: true, wide: true },
        subnav: { docked: true, open: true },
      },
    });

    const localePush = bridge.nextEvent();
    await act(async () => {
      chooseLocale("en");
    });
    expect(screen.getByTitle(formatMessage(channelsText.customViewTitle, { name: "Discord UI" }))).toBe(initialFrame);
    expect(await localePush).toMatchObject({
      type: "morning-plugin",
      event: "context",
      value: {
        slot: "page",
        channelID: "chA",
        channelType: "discord",
        locale: "en",
        sessionID: "ses_1",
        messageID: "msg_1",
        canWrite: true,
        isAdmin: true,
        layout: { docked: true, subnav: true, wide: true },
        subnav: { docked: true, open: true },
      },
    });
  } finally {
    bridge.close();
  }
});

it("AC-2 & AC-4: bridges ui.setHeader, single-writer subnav toggle, ui.setRoute + /info return memory, host Cmd+F, and admin topbar diagnostics without canvas TechInfo", async () => {
  chooseLocale("en");
  const SHA_1 = "f".repeat(64);
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  vi.spyOn(events, "onGap").mockImplementation(() => () => {});
  vi.spyOn(client, "GET").mockImplementation(((path: string) => {
    if (path === "/api/v1/channels/{channelID}") {
      return Promise.resolve(ok({
        id: "ch_dc",
        type: "discord",
        name: "Discord",
        online: true,
        morningID: "mo_owner",
        uiManifest: {
          ui: {
            document: "media://file_0193a8b2c4d570008000000000000001",
            sha256: SHA_1,
            bridge: 1,
            title: "Discord UI",
          },
        },
      }));
    }
    if (path === "/api/v1/channels/{channelID}/tools") {
      return Promise.resolve(ok({ online: true, items: [{ name: "message.send", readOnly: false }] }));
    }
    return Promise.resolve(ok({ items: [], pagination: {} }));
  }) as never);

  let registeredSubnav: SubnavToggle | undefined;
  query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app", component: ChannelWorkspace });
  const detail = createRoute({
    getParentRoute: () => app,
    path: "/channels/$channelID",
    staticData: { channelSubnav: "view" as const },
    component: ChannelDetailPage,
  });
  const info = createRoute({
    getParentRoute: () => app,
    path: "/channels/$channelID/info",
    component: ChannelInfoPage,
  });
  const history = createMemoryHistory({ initialEntries: ["/channels/ch_dc"] });
  const router = createRouter({ routeTree: root.addChildren([app.addChildren([detail, info])]), history });
  render(
    <QueryClientProvider client={query}>
      <RegisterSubnavToggleContext.Provider value={(control) => { registeredSubnav = control; }}>
        <RouterProvider router={router} />
      </RegisterSubnavToggleContext.Provider>
    </QueryClientProvider>,
  );

  const iframeTitle = formatMessage(channelsText.customViewTitle, { name: "Discord UI" });
  const frame = (await screen.findByTitle(iframeTitle)) as HTMLIFrameElement;
  expect(registeredSubnav).toBeUndefined();

  const bridge = connectViewFrame(frame.contentWindow);
  try {
    await bridge.exchange({ id: "r1", op: "ready" });

    await bridge.exchange({
      id: "h1",
      op: "ui.setHeader",
      header: {
        title: "Room A",
        crumbs: [{ id: "dir", label: "Contacts" }],
        badges: [{ tone: "warning", icon: "cloud-off", label: "Backup" }],
        actions: [
          { id: "search", label: "Search", icon: "search", pressed: true, shortcut: "mod+f" },
          { id: "info", label: "Details", icon: "info" },
          { id: "refresh", label: "Refresh", icon: "refresh" },
          { id: "export", label: "Export", icon: "download" },
        ],
        subnav: true,
      },
    });

    expect(await screen.findByRole("heading", { level: 1, name: "Room A" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "Discord" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Contacts" })).toBeTruthy();
    expect(screen.getByText("Backup")).toBeTruthy();

    const searchBtn = screen.getByRole("button", { name: "Search" });
    expect(searchBtn.getAttribute("aria-pressed")).toBe("true");
    expect(screen.getByRole("button", { name: "Details" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Refresh" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Export" })).toBeNull();

    await waitFor(() => expect(registeredSubnav).toBeDefined());
    expect(registeredSubnav!.open).toBe(true);

    const crumbAction = bridge.nextEvent();
    fireEvent.click(screen.getByRole("button", { name: "Contacts" }));
    expect(await crumbAction).toEqual({
      type: "morning-plugin",
      event: "ui.action",
      value: { kind: "crumb", id: "dir" },
    });

    const cmdFAction = bridge.nextEvent();
    fireEvent.keyDown(window, { key: "f", metaKey: true });
    expect(await cmdFAction).toEqual({
      type: "morning-plugin",
      event: "ui.action",
      value: { kind: "action", id: "search" },
    });

    const subnavContextPush = bridge.nextEvent();
    act(() => {
      registeredSubnav!.toggle();
    });
    expect(await subnavContextPush).toMatchObject({
      type: "morning-plugin",
      event: "context",
      value: { subnav: { docked: true, open: false } },
    });
    expect(registeredSubnav!.open).toBe(false);

    await bridge.exchange({ id: "sub-open", op: "ui.setSubnavOpen", open: true });
    await waitFor(() => expect(registeredSubnav!.open).toBe(true));
    expect(await bridge.nextEvent()).toMatchObject({
      type: "morning-plugin",
      event: "context",
      value: { subnav: { docked: true, open: true } },
    });

    await bridge.exchange({ id: "err1", op: "console", text: "TypeError: boom" });
    const diagLabel = formatMessage("Console errors ({count})", { count: 1 });
    const diagBtn = await screen.findByRole("button", { name: diagLabel });
    expect(screen.queryByText(shared.techInfo)).toBeNull();
    fireEvent.click(diagBtn);
    expect(await screen.findByText("TypeError: boom")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Clear" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: diagLabel })).toBeNull());

    await bridge.exchange({
      id: "route1",
      op: "ui.setRoute",
      route: { sessionID: "s1", view: "chats" },
    });
    await waitFor(() => expect(history.location.href).toBe("/channels/ch_dc?session=s1&view=chats"));
    expect(await bridge.nextEvent()).toMatchObject({
      type: "morning-plugin",
      event: "context",
      value: { sessionID: "s1", view: "chats" },
    });

    await act(async () => {
      await router.navigate({ to: "/channels/$channelID/info", params: { channelID: "ch_dc" } });
    });
    await screen.findByRole("heading", { level: 1, name: "Discord" });
    const returnLink = screen.getByRole("link", { name: channelsText.enterChannel });
    expect(returnLink.getAttribute("href")).toBe("/channels/ch_dc?session=s1&view=chats");
    fireEvent.click(returnLink);
    await waitFor(() => expect(history.location.href).toBe("/channels/ch_dc?session=s1&view=chats"));
  } finally {
    bridge.close();
  }
});
