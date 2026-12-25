// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import type { Channel, Session } from "@/lib/api";
import { messagesKey, sessionPreview, sessionTitle, type MessagePages } from "@/lib/chat-history";
import { mockRequest, unexpectedRequest } from "@/test/api-fixture";
import { chatText } from "@/locales/chat";
import { SessionSidebar } from "./session-sidebar";

vi.hoisted(() => { window.scrollTo = () => {}; });

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it.each([
  ["an empty block", "<environment_context></environment_context>\n# Fix channel titles", "Fix channel titles"],
  ["a closed block", "<environment_context>\n/Users/example/project\n</environment_context>\n# Fix channel titles", "Fix channel titles"],
  ["an unclosed block", "<environment_context>\n/Users/example/project\n# Fix channel titles", "<environment_context>"],
  ["an unclosed block before a task", "<environment_context>\n/Users/example/project\n=== TASK ===\n# Fix channel titles", "Fix channel titles"],
  ["an unclosed block before a user request", "<environment_context>\n/Users/example/project\n<USER_REQUEST>\n# Fix channel titles\n</USER_REQUEST>", "Fix channel titles"],
  ["a single line", "<environment_context>", "<environment_context>"],
])("derives the session title and preview from %s", (_name, content, title) => {
  expect(sessionTitle({ content })).toBe(title);
  expect(sessionPreview(content, title)).toBe("");
});

it("clips long previews, removes duplicate titles, shortens same-day time and preserves the active highlight", async () => {
  const item: Session = {
    id: "session_1",
    channelID: "ch_1",
    name: "You are working inside Orca with an agent.",
    content: `You are working inside Orca with an agent.\n=== TASK ===\n# Fix CORS boundary\n${"session detail ".repeat(300)}`,
    lastMessageTime: new Date().toISOString(),
  };
  mockRequest("GET", (path) => {
    if (path === "/api/v1/channels/ch_1/tools") return { data: { code: "ok", data: { items: [{ name: "session.list", inputSchema: { type: "object", properties: { filter: { type: "object", properties: { cwd: { type: "string" }, status: { type: "string" } } } } } }], online: true } }, response: new Response(null) };
    if (path === "/api/v1/channels/ch_1/sessions") return { data: { code: "ok", data: { items: [item], pagination: {} } }, response: new Response(null) };
    return unexpectedRequest("GET", path);
  });

  const channel: Channel = { id: "ch_1", morningID: "mo_1", type: "codex", name: "Codex", online: true };
  const applyFilter = vi.fn();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const route = createRoute({
    getParentRoute: () => root,
    path: "/chat/$channelID/$sessionID",
    component: () => <SessionSidebar channelID="ch_1" channel={channel} selectedSessionID={item.id} filterValues={{}} filterLabels={{}} onFilterChange={applyFilter} quickKeyword="" onQuickKeywordChange={() => {}} />,
  });
  const router = createRouter({ routeTree: root.addChildren([route]), history: createMemoryHistory({ initialEntries: ["/chat/ch_1/session_1"] }) });
  render(<QueryClientProvider client={queryClient}><RouterProvider router={router} /></QueryClientProvider>);

  const link = await screen.findByRole("link", { name: /Fix CORS boundary/ });
  const preview = link.querySelector(".text-muted-foreground")!;
  await waitFor(() => expect(preview.textContent?.length).toBeLessThanOrEqual(120));
  expect(preview.textContent).not.toContain("Fix CORS boundary");
  expect(preview.textContent).toContain("session detail session detail");
  expect(link.className).toContain("sidebar-active");
  expect(link.className).not.toContain("hover:bg-hover");
  expect(link.textContent).toMatch(/\d{2}:\d{2}/);
  fireEvent.click(screen.getByRole("button", { name: chatText.filters }));
  fireEvent.click(within(await screen.findByRole("group", { name: chatText.filters })).getByRole("button", { name: chatText.filters }));
  fireEvent.click(await screen.findByRole("button", { name: chatText.apply }));
  await waitFor(() => expect(applyFilter).toHaveBeenCalledWith({}, {}));
  queryClient.clear();
});

it("resets cached multi-page or evicted-newest messages when clicking another session", async () => {
  const items: Session[] = [
    { id: "session_1", channelID: "ch_1", name: "Current room", content: "", lastMessageTime: "2026-10-01T09:00:00Z" },
    { id: "session_2", channelID: "ch_1", name: "Multi-page room", content: "", lastMessageTime: "2026-10-01T08:00:00Z" },
    { id: "session_3", channelID: "ch_1", name: "Evicted room", content: "", lastMessageTime: "2026-10-01T07:00:00Z" },
  ];
  mockRequest("GET", (path) => {
    if (path === "/api/v1/channels/ch_1/tools") return { data: { code: "ok", data: { items: [{ name: "session.list" }], online: true } }, response: new Response(null) };
    if (path === "/api/v1/channels/ch_1/sessions") return { data: { code: "ok", data: { items, pagination: {} } }, response: new Response(null) };
    return unexpectedRequest("GET", path);
  });

  const channel: Channel = { id: "ch_1", morningID: "mo_1", type: "discord", name: "Work", online: true };
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const multiCached: MessagePages = {
    pages: [
      { items: [{ id: "m2", channelID: "ch_1", sessionID: "session_2", type: "text", content: "newest", time: "2026-10-01T08:00:00Z", isSelf: false }], pagination: { has_more_before: true, has_more_after: false, before_cursor: "b1" }, source: "", older: { before: "b1" } },
      { items: [{ id: "m1", channelID: "ch_1", sessionID: "session_2", type: "text", content: "older", time: "2026-10-01T07:00:00Z", isSelf: false }], pagination: { has_more_before: false, has_more_after: false }, source: "" },
    ],
    pageParams: [undefined, { before: "b1" }],
  };
  const evictedCached: MessagePages = {
    pages: [
      { items: [{ id: "old", channelID: "ch_1", sessionID: "session_3", type: "text", content: "ancient", time: "2026-10-01T06:00:00Z", isSelf: false }], pagination: { has_more_before: false, has_more_after: true, after_cursor: "a1" }, source: "", newer: { after: "a1" } },
    ],
    pageParams: [{ before: "ancient" }],
  };
  queryClient.setQueryData(messagesKey("ch_1", "session_2"), multiCached);
  queryClient.setQueryData(messagesKey("ch_1", "session_3"), evictedCached);

  const root = createRootRoute();
  const route = createRoute({
    getParentRoute: () => root,
    path: "/chat/$channelID/$sessionID",
    component: () => <SessionSidebar channelID="ch_1" channel={channel} selectedSessionID="session_1" filterValues={{}} filterLabels={{}} onFilterChange={() => {}} quickKeyword="" onQuickKeywordChange={() => {}} />,
  });
  const router = createRouter({ routeTree: root.addChildren([route]), history: createMemoryHistory({ initialEntries: ["/chat/ch_1/session_1"] }) });
  render(<QueryClientProvider client={queryClient}><RouterProvider router={router} /></QueryClientProvider>);

  fireEvent.click(await screen.findByRole("link", { name: /Multi-page room/ }));
  expect(queryClient.getQueryData<MessagePages>(messagesKey("ch_1", "session_2"))?.pages).toHaveLength(1);
  expect(queryClient.getQueryData<MessagePages>(messagesKey("ch_1", "session_2"))?.pages[0].items[0].id).toBe("m2");

  fireEvent.click(screen.getByRole("link", { name: /Evicted room/ }));
  expect(queryClient.getQueryData(messagesKey("ch_1", "session_3"))).toBeUndefined();
  queryClient.clear();
});

it("renders Session.avatarURL directly in SessionSidebar with zero contact or group directory requests", async () => {
  const items: Session[] = [
    {
      id: "session_contact",
      channelID: "ch_1",
      name: "Alice",
      contactID: "contact_1",
      avatarURL: "https://example.test/alice.png",
      content: "hi",
      lastMessageTime: "2026-10-01T09:00:00Z",
    },
    {
      id: "session_group",
      channelID: "ch_1",
      name: "Design Group",
      groupID: "group_1",
      avatarURL: "https://example.test/group.png",
      content: "hello",
      lastMessageTime: "2026-10-01T08:00:00Z",
    },
  ];
  const requestedPaths: string[] = [];
  mockRequest("GET", (path) => {
    requestedPaths.push(path);
    if (path === "/api/v1/channels/ch_1/tools") return { data: { code: "ok", data: { items: [{ name: "session.list" }], online: true } }, response: new Response(null) };
    if (path === "/api/v1/channels/ch_1/sessions") return { data: { code: "ok", data: { items, pagination: {} } }, response: new Response(null) };
    return unexpectedRequest("GET", path);
  });

  const channel: Channel = { id: "ch_1", morningID: "mo_1", type: "discord", name: "Work", online: true };
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const route = createRoute({
    getParentRoute: () => root,
    path: "/chat/$channelID/$sessionID",
    component: () => <SessionSidebar channelID="ch_1" channel={channel} selectedSessionID="session_contact" filterValues={{}} filterLabels={{}} onFilterChange={() => {}} quickKeyword="" onQuickKeywordChange={() => {}} />,
  });
  const router = createRouter({ routeTree: root.addChildren([route]), history: createMemoryHistory({ initialEntries: ["/chat/ch_1/session_contact"] }) });
  const view = render(<QueryClientProvider client={queryClient}><RouterProvider router={router} /></QueryClientProvider>);

  await screen.findByRole("link", { name: /Alice/ });
  const srcs = Array.from(view.container.querySelectorAll("img")).map((img) => img.getAttribute("src"));
  expect(srcs).toEqual(["https://example.test/alice.png", "https://example.test/group.png"]);
  expect(requestedPaths.filter((p) => p.includes("/contacts/") || p.includes("/groups/"))).toEqual([]);
  queryClient.clear();
});
