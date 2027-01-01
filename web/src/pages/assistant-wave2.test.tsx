// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { toast } from "sonner";
import { client, type Message } from "@/lib/api";
import { chatKeys } from "@/lib/chat-session";
import type { ChatSessionItem } from "@/components/chat-history-sidebar";
import { events, type CloudEvent } from "@/lib/events";
import { assistantText } from "@/locales/assistant";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { shared } from "@/locales/shared";
import { shellText } from "@/locales/library";
import { AssistantFindBar } from "@/components/assistant-find-bar";
import { ChatMessageRail } from "@/components/chat-message-rail";
import { ChatRunDetailsPeek, extractSettledTurns } from "@/components/chat-run-details-peek";
import type { Row } from "@/lib/turn";
import AssistantPage from "./assistant";

vi.hoisted(() => {
  window.scrollTo = (() => {}) as typeof window.scrollTo;
  window.matchMedia = ((query: string) => ({
    matches: query.includes("reduce") || query.includes("960px"),
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  let resizeCallback: ResizeObserverCallback | undefined;
  globalThis.ResizeObserver = class {
    constructor(cb: ResizeObserverCallback) {
      resizeCallback = cb;
    }
    observe() {}
    unobserve() {}
    disconnect() {}
  } as never;
  (globalThis as unknown as { __triggerResize?: () => void }).__triggerResize = () => {
    resizeCallback?.([], {} as ResizeObserver);
  };
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });
const listeners = new Set<(event: CloudEvent) => void>();

beforeEach(() => {
  chooseLocale("zh-Hans");
  listeners.clear();
  localStorage.setItem("morning-chat-history-open", "true");
  vi.spyOn(events, "subscribe").mockImplementation((fn) => {
    listeners.add(fn);
    return () => {
      listeners.delete(fn);
    };
  });
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
});

afterEach(() => {
  cleanup();
  localStorage.removeItem("morning-chat-history-open");
  vi.restoreAllMocks();
});

function setup(path: string, history = createMemoryHistory({ initialEntries: [path] })) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const list = createRoute({ getParentRoute: () => root, path: "/assistant", component: AssistantPage });
  const session = createRoute({ getParentRoute: () => list, path: "$sessionID" });
  const botRoute = createRoute({ getParentRoute: () => root, path: "/bots/$botID", component: () => <p>Bot detail</p> });
  const router = createRouter({ routeTree: root.addChildren([list.addChildren([session]), botRoute]), history });
  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return { queryClient, router };
}

function settledTurnMessage(id: string, content: string, extraPayload: Record<string, unknown> = {}): Message {
  return {
    id,
    sessionID: "sess_peek",
    type: "text",
    status: "succeeded",
    content,
    isSelf: false,
    time: "2026-12-20T10:00:00Z",
    payload: {
      projectionVersion: 2,
      toolSummary: {
        items: [{ kind: "search", name: "messages.search", count: 2, failed: 0 }],
        totalTools: 2,
        failedTools: 0,
      },
      turn: {
        durationMs: 12000,
        changedFileCount: 0,
        model: "anthropic/claude-opus-5.5",
        stats: { steps: 3, texts: 1, reasoning: 1, tools: 2, failedTools: 0, kinds: { search: 2 } },
        usage: { input: 1200, cachedInput: 400, output: 300, reasoning: 0 },
      },
      ...extraPayload,
    },
  };
}

it("opens Side Peek from header More menu, keeps turn selection stable on new turns, renders 4 tabs, and returns focus on Escape", async () => {
  const submessageGets: string[] = [];
  const turn1 = settledTurnMessage("turn_1", "第一轮总结", {
    turn: {
      durationMs: 8000,
      changedFileCount: 0,
      model: "openai/gpt-6",
      stats: { steps: 2, texts: 1, reasoning: 1, tools: 1, failedTools: 0, kinds: { read: 1 } },
      usage: { input: 500, cachedInput: 0, output: 120, reasoning: 240 },
    },
  });
  const turn2 = settledTurnMessage("turn_2", "第二轮总结");
  let messages: Message[] = [
    { id: "u_1", sessionID: "sess_peek", type: "text", isSelf: true, content: "帮我查周一纪要", time: "2026-12-20T09:59:00Z" },
    turn1,
    { id: "u_2", sessionID: "sess_peek", type: "text", isSelf: true, content: "再核对一下客户表", time: "2026-12-20T10:00:00Z" },
    turn2,
  ];

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: Record<string, string> } }) => {
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/bots/{botID}") return ok({ id: "bot_ops", name: "运维助手", enabled: true });
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ id: "sess_peek", botID: "bot_ops", name: "巡检记录", running: false });
    if (path === "/api/v1/chat/sessions/{sessionID}/messages") return ok({ items: messages, pagination: {} });
    if (path === "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages") {
      const mid = opts?.params?.path?.messageID ?? "";
      submessageGets.push(mid);
      return ok({
        items: [
          { id: `${mid}-r`, position: 0, type: "reasoning", status: "succeeded", content: "先检查只读结果" },
          { id: `${mid}-t`, position: 1, type: "tool", status: "succeeded", data: { name: "messages.search", title: "检索群聊" } },
        ],
        pagination: {},
      });
    }
    if (path.endsWith("/questions") || path.endsWith("/approvals")) return ok({ items: [] });
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  const { queryClient } = setup("/assistant/sess_peek");
  try {
    await screen.findByText("第二轮总结");
    expect(submessageGets).toEqual([]);
    expect(screen.queryByText(assistantText.executionDetails)).toBeNull();

    const header = screen.getByRole("region", { name: shellText("ShellPageHeader") });
    const moreBtn = within(header).getByRole("button", { name: shellText("ShellPageActions") });
    fireEvent.keyDown(moreBtn, { key: "ArrowDown" });
    const menuItems = await screen.findAllByRole("menuitem");
    expect(menuItems.map((el) => el.textContent?.trim())).toEqual([
      assistantText.executionDetails,
      assistantText.rename,
      assistantText.botSettings,
      assistantText.delete,
    ]);
    expect(screen.getByRole("separator")).toBeTruthy();

    fireEvent.click(screen.getByRole("menuitem", { name: assistantText.executionDetails }));

    const peek = await screen.findByRole("complementary", { name: assistantText.executionDetails });
    expect(peek.className).toContain("absolute");
    expect(peek.className).toContain("shadow-peek");

    const turnPicker = within(peek).getByRole("button", { name: assistantText.selectTurn });
    await waitFor(() => expect(document.activeElement).toBe(turnPicker));
    expect(turnPicker.textContent).toContain("2");
    await waitFor(() => expect(submessageGets).toEqual(["turn_2"]));
    expect(await within(peek).findByText("检索群聊")).toBeTruthy();

    fireEvent.click(within(peek).getByRole("button", { name: assistantText.previousTurn }));
    expect(turnPicker.textContent).toContain("1");
    await waitFor(() => expect(submessageGets).toEqual(["turn_2", "turn_1"]));

    messages = [
      ...messages,
      { id: "u_3", sessionID: "sess_peek", type: "text", isSelf: true, content: "第三轮问题", time: "2026-12-20T10:02:00Z" },
      settledTurnMessage("turn_3", "第三轮总结"),
    ];
    await act(async () => {
      listeners.forEach((fn) =>
        fn({
          id: "ev-turn-3",
          source: "/chat/sessions/sess_peek",
          type: "message.created",
          data: messages.at(-1),
        }),
      );
    });
    expect(turnPicker.textContent).toContain("1");

    fireEvent.click(within(peek).getByRole("tab", { name: assistantText.tabReceipt }));
    expect(await within(peek).findByText(assistantText.noWritesInTurn)).toBeTruthy();

    fireEvent.click(within(peek).getByRole("tab", { name: assistantText.tabUsage }));
    expect(within(peek).getByText(assistantText.usageReasoning)).toBeTruthy();
    expect(within(peek).getByText(/240/)).toBeTruthy();

    fireEvent.click(turnPicker);
    const listbox = within(peek).getByRole("listbox");
    const options = within(listbox).getAllByRole("option");
    fireEvent.click(options[1]);
    expect(within(peek).queryByText(assistantText.usageReasoning)).toBeNull();
    expect(within(peek).getByText("anthropic/claude-opus-5.5")).toBeTruthy();

    fireEvent.click(within(peek).getByRole("tab", { name: assistantText.tabRaw }));
    expect(within(peek).getByText(/"messageID": "turn_2"/)).toBeTruthy();
    expect(within(peek).getByRole("button", { name: assistantText.copyJson }).textContent).toContain(assistantText.copyJson);

    fireEvent.keyDown(window, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("complementary", { name: assistantText.executionDetails })).toBeNull());
    await waitFor(() => expect(document.activeElement).toBe(moreBtn));
  } finally {
    queryClient.clear();
  }
});

it("shows write status unknown in Side Peek Receipts tab when write evidence is incomplete", async () => {
  vi.spyOn(client, "GET").mockResolvedValue(ok({ items: [], pagination: {} }) as never);
  const rows: Row[] = [
    {
      type: "turn",
      id: "turn_unknown",
      message: {
        id: "turn_unknown",
        sessionID: "sess_u",
        type: "text",
        status: "succeeded",
        content: "已尝试执行",
        isSelf: false,
        payload: {
          projectionVersion: 2,
          toolSummary: {
            items: [{ kind: "execute", name: "execute", count: 1, failed: 0 }],
            totalTools: 1,
            failedTools: 0,
          },
          turn: { durationMs: 3000, changedFileCount: 1 },
        },
      },
      turn: { durationMs: 3000, changedFileCount: 1 },
      steers: [],
    },
  ];
  const settled = extractSettledTurns(rows);
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <ChatRunDetailsPeek open sessionID="sess_u" turns={settled} onClose={() => {}} />
    </QueryClientProvider>,
  );
  const peek = await screen.findByRole("complementary", { name: assistantText.executionDetails });
  fireEvent.click(within(peek).getByRole("tab", { name: assistantText.tabReceipt }));
  expect(await within(peek).findByText(assistantText.writeStatusUnknown)).toBeTruthy();
});

it("renders Plan B sidebar: direct New conversation + inline Esc search, top-4 active Bots prioritizing enabled over disabled, mixed timeline, Bot welcome recent 5 sessions, and unified header breadcrumb", async () => {
  const sessionCalls: Array<Record<string, unknown>> = [];
  const bots = [
    { id: "bot_1", slug: "ops", name: "巡检助手", avatar: "preset:owl/mint", enabled: true },
    { id: "bot_2", slug: "sales", name: "销售顾问", avatar: "preset:fox/sky", enabled: true, description: "跟进重点客户报价" },
    { id: "bot_3", slug: "docs", name: "文档整理", avatar: "preset:cat/peach", enabled: true },
    { id: "bot_4", slug: "hr", name: "招聘助手", avatar: "preset:bear/sand", enabled: true },
    { id: "bot_5", slug: "finance", name: "财务助手", avatar: "preset:duck/rose", enabled: true },
    { id: "bot_disabled", slug: "legacy", name: "归档助手", avatar: "preset:robot/slate", enabled: false },
  ];
  const mixedSessions: ChatSessionItem[] = [
    { id: "sess_bot_2", botID: "bot_2", name: "Q4 报价复盘", content: "查报价", lastMessageTime: "2026-12-20T10:00:00Z", running: true },
    { id: "sess_gen_1", name: "日常整理", content: "整理周报", lastMessageTime: "2026-12-20T09:00:00Z" },
    { id: "sess_bot_5", botID: "bot_5", name: "月度报销核对", content: "核对发票", lastMessageTime: "2026-12-20T08:00:00Z" },
    { id: "sess_bot_dis", botID: "bot_disabled", name: "历史归档记录", content: "归档", lastMessageTime: "2026-12-20T11:00:00Z" },
  ];
  const bot2Recent: ChatSessionItem[] = [
    mixedSessions[0],
    { id: "sess_bot_2_old", botID: "bot_2", name: "Q3 报价回溯", content: "回溯", lastMessageTime: "2026-12-19T12:00:00Z" },
  ];

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: Record<string, string>; query?: Record<string, unknown> } }) => {
    if (path === "/api/v1/bots") return ok({ items: bots });
    if (path === "/api/v1/bots/{botID}") {
      const id = opts?.params?.path?.botID;
      return ok(bots.find((b) => b.id === id) ?? bots[0]);
    }
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions") {
      const q = opts?.params?.query ?? {};
      sessionCalls.push(q);
      if (q.keyword) return ok({ items: [mixedSessions[0], mixedSessions[1]], pagination: {} });
      if (q.botID === "bot_2") return ok({ items: bot2Recent, pagination: {} });
      return ok({ items: mixedSessions, pagination: {} });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}") {
      const id = opts?.params?.path?.sessionID;
      return ok(mixedSessions.find((s) => s.id === id) ?? mixedSessions[0]);
    }
    if (path.endsWith("/messages") || path.endsWith("/questions") || path.endsWith("/approvals")) {
      return ok({ items: [], pagination: {} });
    }
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  const { queryClient, router } = setup("/assistant/sess_bot_2");
  try {
    const aside = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("aside");
      expect(el).not.toBeNull();
      return el!;
    });
    const runningRow = await within(aside).findByRole("link", { name: /Q4 报价复盘/ });
    expect(runningRow.textContent).toContain(assistantText.replying);
    expect(await within(aside).findByRole("link", { name: /日常整理/ })).toBeTruthy();
    expect(sessionCalls.some((q) => q.limit === 100 && q.general === undefined && q.botID === undefined)).toBe(true);

    const visibleBotRows = Array.from(document.querySelectorAll<HTMLElement>("[data-agent-bot-row]")).map((el) =>
      el.getAttribute("data-agent-bot-row"),
    );
    expect(visibleBotRows).toEqual(["bot_2", "bot_5", "bot_1", "bot_3"]);
    expect(visibleBotRows).not.toContain("bot_disabled");

    const toggleBotsBtn = screen.getByRole("button", { name: "全部 6 个 Bot" });
    fireEvent.click(toggleBotsBtn);
    const allBotRows = Array.from(document.querySelectorAll<HTMLElement>("[data-agent-bot-row]")).map((el) =>
      el.getAttribute("data-agent-bot-row"),
    );
    expect(allBotRows).toEqual(["bot_2", "bot_5", "bot_1", "bot_3", "bot_4", "bot_disabled"]);
    expect(document.querySelector('[data-agent-bot-row="bot_disabled"]')?.textContent).toContain(assistantText.botDisabledStatus);

    const header = screen.getByRole("region", { name: shellText("ShellPageHeader") });
    const breadcrumbNav = within(header).getByRole("navigation");
    expect(within(breadcrumbNav).getByRole("link", { name: shellText("ShellChat") }).getAttribute("href")).toBe("/assistant");
    expect(within(breadcrumbNav).getByRole("link", { name: /销售顾问/ }).getAttribute("href")).toBe("/assistant?botID=bot_2");
    expect(breadcrumbNav.querySelector('[data-bot-avatar="销售顾问"]')?.getAttribute("data-bot-avatar-preset")).toBe("fox/sky");

    fireEvent.click(document.querySelector<HTMLElement>('[data-agent-bot-row="bot_2"]')!);
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/assistant");
      expect(router.state.location.searchStr).toContain("botID=bot_2");
    });
    expect(document.querySelector('[data-agent-bot-row="bot_2"]')?.className).toContain("sidebar-active");

    const recentSection = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-bot-recent-sessions]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(within(recentSection).getByRole("link", { name: /Q3 报价回溯/ })).toBeTruthy();
    expect(sessionCalls.some((q) => q.botID === "bot_2" && q.limit === 5)).toBe(true);

    fireEvent.click(screen.getByRole("button", { name: assistantText.searchSessions }));
    const searchInput = await screen.findByPlaceholderText(assistantText.searchConversations);
    fireEvent.change(searchInput, { target: { value: "复盘" } });
    await waitFor(() =>
      expect(sessionCalls.some((q) => q.keyword === "复盘" && q.botID === undefined && q.general === undefined)).toBe(true),
    );
    expect(await within(aside).findByRole("link", { name: /Q4 报价复盘/ })).toBeTruthy();

    fireEvent.keyDown(searchInput, { key: "Escape" });
    await waitFor(() => expect(screen.queryByPlaceholderText(assistantText.searchConversations)).toBeNull());
    expect(document.querySelector("[data-chat-top-row]")).not.toBeNull();

    fireEvent.click(within(breadcrumbNav).getByRole("link", { name: shellText("ShellChat") }));
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/assistant");
      expect(router.state.location.searchStr).toBe("");
    });
  } finally {
    queryClient.clear();
  }
});

it("hides Bots section in Chat sidebar when no Bots exist", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions") {
      return ok({ items: [{ id: "sess_only", name: "纯直接对话", content: "hello", lastMessageTime: "2026-12-20T09:00:00Z" }], pagination: {} });
    }
    return ok({ items: [], pagination: {} });
  }) as never);

  const { queryClient } = setup("/assistant");
  try {
    expect(await screen.findByRole("link", { name: /纯直接对话/ })).toBeTruthy();
    expect(document.querySelector("[data-agents-section]")).toBeNull();
  } finally {
    queryClient.clear();
  }
});

it("handles page-level session.updated when sidebar is truly collapsed, patching title+suggestion and invalidating mixed session cache on unknown ID", async () => {
  const sessionCalls: Array<Record<string, unknown>> = [];
  const bots = [{ id: "bot_a", slug: "sales", name: "销售顾问", avatar: "preset:fox/sky", enabled: true }];

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { query?: Record<string, unknown> } }) => {
    if (path === "/api/v1/bots") return ok({ items: bots });
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions") {
      const q = opts?.params?.query ?? {};
      sessionCalls.push(q);
      return ok({
        items: [
          { id: "sess_live_title", name: "", content: "帮我整理客户回访" },
          { id: "sess_b1", botID: "bot_a", name: "Bot 旧会话", content: "hi" },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}") {
      return ok({ id: "sess_live_title", name: "", content: "帮我整理客户回访", running: false });
    }
    if (path.endsWith("/messages")) {
      return ok({
        items: [{ id: "m_1", sessionID: "sess_live_title", type: "text", isSelf: true, content: "帮我整理客户回访", time: "2026-12-20T09:00:00Z" }],
        pagination: {},
      });
    }
    if (path.endsWith("/questions") || path.endsWith("/approvals")) return ok({ items: [] });
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  const { queryClient } = setup("/assistant/sess_live_title");
  try {
    await screen.findByText("帮我整理客户回访", { selector: "div" });
    await screen.findByRole("link", { name: /Bot 旧会话/ });
    expect(queryClient.getQueryData(chatKeys.mixedSessions())).toBeTruthy();

    fireEvent.keyDown(window, { key: "\\", code: "Backslash", ctrlKey: true, shiftKey: true });
    await waitFor(() => expect(document.querySelector("aside")).toBeNull());
    expect(localStorage.getItem("morning-chat-history-open")).toBe("false");

    await act(async () => {
      listeners.forEach((fn) =>
        fn({
          id: "ev-title",
          source: "/chat/sessions/sess_live_title",
          type: "chat.session.updated",
          data: {
            sessionID: "sess_live_title",
            name: "客户回访整理",
            suggestion: { messageID: "m_1", text: "是否同步更新到客户跟进表？" },
          },
        }),
      );
    });

    expect(await screen.findByRole("heading", { name: "客户回访整理" })).toBeTruthy();
    const cached = queryClient.getQueryData<ChatSessionItem>(chatKeys.library("sess_live_title"));
    expect(cached?.suggestion).toEqual({ messageID: "m_1", text: "是否同步更新到客户跟进表？" });

    const invalidateSpy = vi.spyOn(queryClient, "invalidateQueries");
    await act(async () => {
      listeners.forEach((fn) =>
        fn({
          id: "ev-unknown",
          source: "/chat/sessions/sess_brand_new",
          type: "chat.session.updated",
          data: { sessionID: "sess_brand_new", name: "新后台会话" },
        }),
      );
    });
    const invalidatedKeys = invalidateSpy.mock.calls.map(([filter]) => JSON.stringify((filter as { queryKey?: unknown[] })?.queryKey));
    expect(invalidatedKeys).toContain(JSON.stringify(chatKeys.mixedSessions()));

    const beforeReopen = sessionCalls.length;
    fireEvent.keyDown(window, { key: "\\", code: "Backslash", ctrlKey: true, shiftKey: true });
    await waitFor(() => expect(sessionCalls.length).toBeGreaterThan(beforeReopen));
  } finally {
    queryClient.clear();
  }
});

it("shows floating frosted-glass Latest pill past 48px without stealing focus, searches chat messages without Channel calls, and supports Message Rail hover/focus", async () => {
  const messageQueries: Array<Record<string, unknown>> = [];
  const olderMsg: Message = { id: "m_old", sessionID: "sess_nav", type: "text", isSelf: true, content: "关键预算数字 8800", time: "2026-12-20T08:00:00Z" };
  const recentMessages: Message[] = [
    { id: "u_1", sessionID: "sess_nav", type: "text", isSelf: true, content: "第一轮提问", time: "2026-12-20T09:00:00Z" },
    settledTurnMessage("t_1", "第一轮回复"),
    { id: "u_2", sessionID: "sess_nav", type: "text", isSelf: true, content: "第二轮提问", time: "2026-12-20T09:05:00Z" },
    settledTurnMessage("t_2", "第二轮回复"),
    { id: "u_3", sessionID: "sess_nav", type: "text", isSelf: true, content: "第三轮提问", time: "2026-12-20T09:10:00Z" },
    settledTurnMessage("t_3", "第三轮回复"),
  ];

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { query?: Record<string, unknown> } }) => {
    if (path.startsWith("/api/v1/channels")) throw new Error("Must not call channel route");
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ id: "sess_nav", name: "导航验收", running: false });
    if (path === "/api/v1/chat/sessions/{sessionID}/messages") {
      const q = opts?.params?.query ?? {};
      messageQueries.push(q);
      if (q.keyword) return ok({ items: [olderMsg], pagination: {} });
      if (q.before === "cur_older") return ok({ items: [olderMsg], pagination: { has_more_before: false } });
      return ok({ items: recentMessages, pagination: { has_more_before: true, before_cursor: "cur_older" } });
    }
    if (path.endsWith("/questions") || path.endsWith("/approvals")) return ok({ items: [] });
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  const { queryClient } = setup("/assistant/sess_nav");
  try {
    await screen.findByText("第三轮回复");

    let scrollerHeight = 1000;
    const scroller = document.querySelector<HTMLDivElement>("[data-assistant-transcript]")!;
    Object.defineProperties(scroller, {
      scrollHeight: { get: () => scrollerHeight, configurable: true },
      clientHeight: { value: 300, configurable: true },
    });
    scroller.scrollTop = 660;
    fireEvent.scroll(scroller);
    expect(document.querySelector("[data-assistant-latest-pill]")).toBeNull();

    scroller.scrollTop = 500;
    fireEvent.scroll(scroller);
    const pill = document.querySelector<HTMLButtonElement>("[data-assistant-latest-pill]")!;
    expect(pill).toBeTruthy();

    scroller.scrollTop = 660;
    fireEvent.scroll(scroller);
    expect(document.querySelector("[data-assistant-latest-pill]")).toBeNull();

    scrollerHeight = 1200;
    act(() => {
      (globalThis as unknown as { __triggerResize?: () => void }).__triggerResize?.();
    });
    const grownPill = document.querySelector<HTMLButtonElement>("[data-assistant-latest-pill]")!;
    expect(grownPill).toBeTruthy();
    const mouseDownEvent = new MouseEvent("mousedown", { bubbles: true, cancelable: true });
    grownPill.dispatchEvent(mouseDownEvent);
    expect(mouseDownEvent.defaultPrevented).toBe(true);
    fireEvent.click(grownPill);
    expect(scroller.scrollTop).toBe(1200);
    expect(document.querySelector("[data-assistant-latest-pill]")).toBeNull();

    fireEvent.keyDown(window, { key: "f", metaKey: true });
    const searchInput = await screen.findByRole("searchbox", { name: assistantText.searchInConversation });
    fireEvent.change(searchInput, { target: { value: "8800" } });
    fireEvent.submit(searchInput.closest("form")!);
    const hitBtn = await screen.findByRole("button", { name: /关键预算数字 8800/ });
    expect(messageQueries.some((q) => q.keyword === "8800")).toBe(true);

    const scrollSpy = vi.fn();
    Element.prototype.scrollIntoView = scrollSpy;
    fireEvent.click(hitBtn);
    expect(document.querySelector("[data-find-results]")).toBeNull();
    await waitFor(() => expect(document.querySelector('[data-mid="m_old"][data-located="true"]')).toBeTruthy());
    await waitFor(() => expect(scrollSpy).toHaveBeenCalledWith({ behavior: "smooth", block: "center" }));
  } finally {
    queryClient.clear();
  }
});

it("renders ChatMessageRail at >= 960px with >= 3 turns and reveals summary popover only on hover or focus", () => {
  const onJump = vi.fn();
  const containerRef = { current: document.createElement("div") };
  Object.defineProperty(containerRef.current, "clientWidth", { value: 1120 });
  const scrollerRef = { current: document.createElement("div") };
  const rows: Row[] = [
    { type: "user", id: "u1", message: { id: "u1", sessionID: "s", type: "text", isSelf: true, content: "第一轮摘要问题" } },
    { type: "turn", id: "t1", message: { id: "t1", sessionID: "s", type: "text", status: "succeeded", isSelf: false, content: "答复一" }, turn: { durationMs: 1000, changedFileCount: 0 }, steers: [] },
    { type: "user", id: "u2", message: { id: "u2", sessionID: "s", type: "text", isSelf: true, content: "第二轮摘要问题" } },
    { type: "turn", id: "t2", message: { id: "t2", sessionID: "s", type: "text", status: "succeeded", isSelf: false, content: "答复二" }, turn: { durationMs: 1000, changedFileCount: 0 }, steers: [] },
    { type: "user", id: "u3", message: { id: "u3", sessionID: "s", type: "text", isSelf: true, content: "第三轮摘要问题" } },
    { type: "turn", id: "t3", message: { id: "t3", sessionID: "s", type: "text", status: "succeeded", isSelf: false, content: "答复三" }, turn: { durationMs: 1000, changedFileCount: 0 }, steers: [] },
  ];

  const { container } = render(
    <ChatMessageRail rows={rows} containerRef={containerRef} scrollerRef={scrollerRef} onJump={onJump} />,
  );

  const rail = container.querySelector<HTMLElement>("[data-message-rail]");
  expect(rail).toBeTruthy();
  const ticks = within(rail!).getAllByRole("button");
  expect(ticks).toHaveLength(3);
  expect(within(rail!).queryByRole("tooltip")).toBeNull();

  fireEvent.focus(ticks[1]);
  expect(within(rail!).getByRole("tooltip").textContent).toContain("第二轮摘要问题");
  fireEvent.blur(ticks[1]);
  expect(within(rail!).queryByRole("tooltip")).toBeNull();

  fireEvent.mouseEnter(ticks[2]);
  expect(within(rail!).getByRole("tooltip").textContent).toContain("第三轮摘要问题");
  fireEvent.click(ticks[2]);
  expect(onJump).toHaveBeenCalledWith("u3");
  fireEvent.mouseLeave(ticks[2]);
  expect(within(rail!).queryByRole("tooltip")).toBeNull();
});

it("places empty-state horizontal padding outside max-w-(--doc-width) so empty normal, Bot, and disabled bars never shrink to 832px (M1)", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/bots/{botID}") return ok({ id: "bot_d", name: "已停用助手", enabled: false });
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/models" || path === "/api/v1/skills" || path === "/api/v1/chat/sessions") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [], pagination: {} });
  }) as never);

  const r1 = setup("/assistant");
  try {
    await screen.findByRole("textbox", { name: assistantText.message });
    const emptyInner = document.querySelector<HTMLElement>("[data-assistant-empty]")!;
    expect(emptyInner.className).toContain("max-w-(--doc-width)");
    expect(emptyInner.className).not.toContain("px-4");
    expect(emptyInner.className).not.toContain("sm:px-8");
    expect(emptyInner.parentElement?.className).toContain("sm:px-8");
    expect(emptyInner.parentElement?.className).not.toContain("max-w-(--doc-width)");
  } finally {
    r1.queryClient.clear();
    cleanup();
  }

  const r2 = setup("/assistant?botID=bot_d");
  try {
    await screen.findByText(assistantText.botDisabledStatus);
    const emptyInner = document.querySelector<HTMLElement>("[data-assistant-empty]")!;
    expect(emptyInner.className).toContain("max-w-(--doc-width)");
    expect(emptyInner.className).not.toContain("sm:px-8");
    const disabledWrapper = document.querySelector<HTMLElement>("[data-bot-disabled-bar]")!.parentElement!;
    expect(disabledWrapper.className).not.toContain("sm:px-8");
    expect(disabledWrapper.className).not.toContain("px-4");
  } finally {
    r2.queryClient.clear();
  }
});

it("evaluates Side Peek Write Receipts at whole-turn level, merges outbox + multi-page writes, and excludes awaiting_input turns (M6, M7)", async () => {
  const pageCalls: Array<string | undefined> = [];
  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { query?: { after?: string } } }) => {
    if (path === "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages") {
      const after = opts?.params?.query?.after;
      pageCalls.push(after);
      if (!after) {
        return ok({
          items: [
            { id: "b1", position: 0, type: "tool", status: "succeeded", data: { name: "execute", output: JSON.stringify({ receiptID: "scr_ro", writeAttempted: false, output: 1 }) } },
            { id: "b2", position: 1, type: "tool", status: "succeeded", data: { name: "outbox.draft", output: JSON.stringify({ outboxID: "obx_9", status: "draft", holdReason: "policy" }) } },
          ],
          pagination: { has_more_after: true, after_cursor: "p2" },
        });
      }
      return ok({
        items: [
          {
            id: "b3",
            position: 2,
            type: "tool",
            status: "succeeded",
            data: {
              name: "doc.write",
              output: JSON.stringify({ requestID: "req_p2", status: "committed", items: [{ action: "write", status: "applied", nodeID: "n_p2", path: "/p2.md" }] }),
            },
          },
        ],
        pagination: { has_more_after: false },
      });
    }
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  const rows: Row[] = [
    {
      type: "turn",
      id: "t_mixed",
      message: {
        id: "t_mixed",
        sessionID: "s_m6",
        type: "text",
        status: "succeeded",
        content: "Done",
        isSelf: false,
        payload: { projectionVersion: 2, turn: { durationMs: 2000, changedFileCount: 1 } },
      },
      turn: { durationMs: 2000, changedFileCount: 1 },
      steers: [],
    },
    {
      type: "turn",
      id: "t_wait",
      message: {
        id: "t_wait",
        sessionID: "s_m6",
        type: "text",
        status: "awaiting_input",
        content: "",
        isSelf: false,
      },
      turn: { durationMs: 500, changedFileCount: 0 },
      steers: [],
    },
  ];
  const settled = extractSettledTurns(rows);
  expect(settled.map((s) => s.row.id)).toEqual(["t_mixed"]);

  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <ChatRunDetailsPeek open sessionID="s_m6" turns={settled} onClose={() => {}} />
    </QueryClientProvider>,
  );

  const peek = await screen.findByRole("complementary", { name: assistantText.executionDetails });
  fireEvent.click(within(peek).getByRole("tab", { name: assistantText.tabReceipt }));

  await waitFor(() => expect(pageCalls).toEqual([undefined, "p2"]));
  expect(await within(peek).findByText("obx_9")).toBeTruthy();
  expect(await within(peek).findByText("req_p2")).toBeTruthy();
  expect(within(peek).queryByText(assistantText.noWritesInTurn)).toBeNull();

  fireEvent.click(within(peek).getByRole("tab", { name: assistantText.tabRaw }));
  expect(within(peek).getByText(/"id": "b3"/)).toBeTruthy();
});

it("resets find bar across sessions, invalidates stale hits on edit, paginates >50 matches, and locates hits past 20 pages (M8, M9)", async () => {
  const history = createMemoryHistory({ initialEntries: ["/assistant/sess_a"] });
  let loadedPageCount = 0;

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: Record<string, string>; query?: Record<string, unknown> } }) => {
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/models" || path === "/api/v1/skills" || path === "/api/v1/chat/sessions") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions/{sessionID}") {
      const sid = opts?.params?.path?.sessionID ?? "sess_a";
      return ok({ id: sid, name: sid, running: false });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}/messages") {
      const sid = opts?.params?.path?.sessionID ?? "sess_a";
      const q = opts?.params?.query ?? {};
      if (q.keyword) {
        if (sid === "sess_a") {
          if (q.before === "k_p2") {
            return ok({
              items: [{ id: "m_p22", sessionID: "sess_a", type: "text", isSelf: true, content: "needle deep page 22", time: "2026-12-01T01:00:00Z" }],
              pagination: { has_more_before: false },
            });
          }
          return ok({
            items: [{ id: "m_k1", sessionID: "sess_a", type: "text", isSelf: true, content: "needle page 1", time: "2026-12-20T01:00:00Z" }],
            pagination: { has_more_before: true, before_cursor: "k_p2" },
          });
        }
        return ok({ items: [], pagination: {} });
      }
      if (sid === "sess_a") {
        const before = typeof q.before === "string" ? q.before : "";
        const pageNum = before ? Number(before.replace("p", "")) : 0;
        loadedPageCount = Math.max(loadedPageCount, pageNum);
        if (pageNum === 22) {
          return ok({
            items: [{ id: "m_p22", sessionID: "sess_a", type: "text", isSelf: true, content: "needle deep page 22", time: "2026-12-01T01:00:00Z" }],
            pagination: { has_more_before: false },
          });
        }
        return ok({
          items: [{ id: `m_${pageNum}`, sessionID: "sess_a", type: "text", isSelf: true, content: `row ${pageNum}`, time: `2026-12-20T00:${String(59 - pageNum).padStart(2, "0")}:00Z` }],
          pagination: { has_more_before: pageNum < 22, before_cursor: `p${pageNum + 1}` },
        });
      }
      return ok({ items: [{ id: "m_b1", sessionID: "sess_b", type: "text", isSelf: true, content: "session B body", time: "2026-12-20T09:00:00Z" }], pagination: {} });
    }
    if (path.endsWith("/questions") || path.endsWith("/approvals")) return ok({ items: [] });
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  Element.prototype.scrollIntoView = vi.fn();
  const { queryClient } = setup("/assistant/sess_a", history);
  try {
    await screen.findByText("row 0");
    fireEvent.keyDown(window, { key: "f", metaKey: true });
    const searchInput = await screen.findByRole("searchbox", { name: assistantText.searchInConversation });
    fireEvent.change(searchInput, { target: { value: "needle" } });
    fireEvent.submit(searchInput.closest("form")!);

    expect(await screen.findByText("1+ 条结果")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: assistantText.loadMore }));
    const deepHit = await screen.findByRole("button", { name: /needle deep page 22/ });

    fireEvent.change(searchInput, { target: { value: "changed" } });
    expect(document.querySelector("[data-find-results]")).toBeNull();

    fireEvent.change(searchInput, { target: { value: "needle" } });
    fireEvent.submit(searchInput.closest("form")!);
    fireEvent.click(await screen.findByRole("button", { name: assistantText.loadMore }));
    fireEvent.click(await screen.findByRole("button", { name: /needle deep page 22/ }));
    expect(deepHit).toBeTruthy();
    await waitFor(() => expect(document.querySelector('[data-mid="m_p22"][data-located="true"]')).toBeTruthy());
    expect(loadedPageCount).toBe(22);

    await act(async () => history.push("/assistant/sess_b"));
    await screen.findByText("session B body");
    fireEvent.keyDown(window, { key: "f", metaKey: true });
    const searchInputB = await screen.findByRole<HTMLInputElement>("searchbox", { name: assistantText.searchInConversation });
    expect(searchInputB.value).toBe("");
    expect(document.querySelector("[data-find-results]")).toBeNull();
  } finally {
    queryClient.clear();
  }
});

it("keeps manual rename draft intact when session.updated arrives mid-edit (M11)", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/models" || path === "/api/v1/skills" || path === "/api/v1/chat/sessions") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ id: "sess_rn", name: "初始标题", running: false });
    if (path.endsWith("/messages") || path.endsWith("/questions") || path.endsWith("/approvals")) return ok({ items: [], pagination: {} });
    throw Error(`Unexpected GET ${path}`);
  }) as never);
  const put = vi.spyOn(client, "PUT").mockResolvedValue(ok({ id: "sess_rn", name: "手工标题", running: false }) as never);

  const { queryClient } = setup("/assistant/sess_rn");
  try {
    const titleBtn = await screen.findByRole("button", { name: "初始标题" });
    fireEvent.click(titleBtn);
    const input = await screen.findByRole<HTMLInputElement>("textbox", { name: assistantText.renameConversation });
    fireEvent.change(input, { target: { value: "手工标题" } });

    await act(async () => {
      listeners.forEach((fn) =>
        fn({
          id: "ev-ai-title",
          source: "/chat/sessions/sess_rn",
          type: "chat.session.updated",
          data: { sessionID: "sess_rn", name: "AI 生成标题" },
        }),
      );
    });

    expect(input.value).toBe("手工标题");
    fireEvent.keyDown(input, { key: "Enter" });
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith("/api/v1/chat/sessions/{sessionID}", {
        params: { path: { sessionID: "sess_rn" } },
        body: { name: "手工标题" },
      }),
    );
  } finally {
    queryClient.clear();
  }
});

it("highlights deep-linked 21st Bot session without duplicates in mixed timeline, hides disabled Bot new-chat action, and reacts to bot.updated while sidebar is collapsed (M12)", async () => {
  let botEnabled = true;
  const botSessionsPage1 = Array.from({ length: 20 }, (_, i) => ({
    id: `sess_bot_${i + 1}`,
    botID: "bot_deep",
    name: `会话 ${i + 1}`,
    content: `msg ${i + 1}`,
  }));
  const session21 = { id: "sess_bot_21", botID: "bot_deep", name: "第 21 条老会话", content: "old msg" };

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { query?: Record<string, unknown> } }) => {
    if (path === "/api/v1/bots") return ok({ items: [{ id: "bot_deep", slug: "deep", name: "深链助手", avatar: "preset:owl/sky", enabled: botEnabled }] });
    if (path === "/api/v1/bots/{botID}") return ok({ id: "bot_deep", slug: "deep", name: "深链助手", avatar: "preset:owl/sky", enabled: botEnabled });
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions") {
      const q = opts?.params?.query ?? {};
      if (q.after === "cur_20") return ok({ items: [session21], pagination: { has_more_after: false } });
      return ok({ items: botSessionsPage1, pagination: { has_more_after: true, after_cursor: "cur_20" } });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok(session21);
    if (path.endsWith("/messages") || path.endsWith("/questions") || path.endsWith("/approvals")) return ok({ items: [], pagination: {} });
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  const { queryClient } = setup("/assistant/sess_bot_21");
  try {
    const deepLink = await screen.findByRole("link", { name: /第 21 条老会话/ });
    expect(deepLink.parentElement?.className).toContain("sidebar-active");

    const aside = document.querySelector<HTMLElement>("aside")!;
    fireEvent.click(await within(aside).findByRole("button", { name: assistantText.loadMore }));
    await waitFor(() => expect(within(aside).getAllByRole("link", { name: /第 21 条老会话/ })).toHaveLength(1));

    fireEvent.keyDown(window, { key: "\\", code: "Backslash", ctrlKey: true, shiftKey: true });
    await waitFor(() => expect(document.querySelector("aside")).toBeNull());

    botEnabled = false;
    await act(async () => {
      listeners.forEach((fn) =>
        fn({
          id: "ev-bot-disable",
          source: "/bots/bot_deep",
          type: "bot.updated",
          data: { botID: "bot_deep", enabled: false },
        }),
      );
    });

    await screen.findByText(assistantText.botDisabledStatus);
    const header = screen.getByRole("region", { name: shellText("ShellPageHeader") });
    expect(within(header).queryByRole("link", { name: formatMessage(assistantText.newChatWithBot, { name: "深链助手" }) })).toBeNull();
  } finally {
    queryClient.clear();
  }
});

it("fires zero /submessages GETs while a POST SSE stream is active before the first block arrives (M2)", async () => {
  const submessageGets: string[] = [];
  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: Record<string, string> } }) => {
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/models" || path === "/api/v1/skills" || path === "/api/v1/chat/sessions") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ id: "sess_sse", name: "SSE", running: false });
    if (path === "/api/v1/chat/sessions/{sessionID}/messages") return ok({ items: [], pagination: {} });
    if (path.endsWith("/submessages")) {
      submessageGets.push(opts?.params?.path?.messageID ?? "");
      return ok({ items: [], pagination: {} });
    }
    if (path.endsWith("/questions") || path.endsWith("/approvals")) return ok({ items: [] });
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  let sendFrame!: (frame: Record<string, unknown>) => void;
  let finishStream!: () => void;
  vi.spyOn(client, "POST").mockImplementation((async (_path: string, opts: { signal: AbortSignal }) => {
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        sendFrame = (frame) => controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(frame)}\n\n`));
        finishStream = () => {
          sendFrame({ type: "done" });
          controller.close();
        };
        opts.signal.addEventListener("abort", () => controller.error(opts.signal.reason));
      },
    });
    return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
  }) as never);

  const { queryClient } = setup("/assistant/sess_sse");
  try {
    const editor = await screen.findByRole("textbox", { name: assistantText.message });
    await act(async () => {
      const p = editor.querySelector("p") ?? editor;
      p.textContent = "ping";
      const sel = window.getSelection();
      if (sel && p.firstChild) {
        const range = document.createRange();
        range.setStart(p.firstChild, 4);
        range.collapse(true);
        sel.removeAllRanges();
        sel.addRange(range);
        document.dispatchEvent(new Event("selectionchange"));
      }
      await Promise.resolve();
      await Promise.resolve();
    });
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(sendFrame).toBeDefined());

    await act(async () => {
      sendFrame({ type: "sent", messages: [{ id: "u_sse", sessionID: "sess_sse", type: "text", isSelf: true, content: "ping", time: "2026-12-20T10:00:00Z" }] });
      sendFrame({ type: "message", messageID: "t_sse", message: { id: "t_sse", sessionID: "sess_sse", type: "text", isSelf: false, status: "running", content: "", replyTo: "u_sse", time: "2026-12-20T10:00:00.001Z" } });
    });

    await screen.findByRole("button", { name: new RegExp(assistantText.working) });
    expect(submessageGets).toEqual([]);

    await act(async () => {
      sendFrame({ type: "submessage.delta", messageID: "t_sse", submessageID: "r_sse", blockType: "reasoning", delta: "思考中" });
    });
    expect(await screen.findByText("思考中")).toBeTruthy();
    expect(submessageGets).toEqual([]);
  } finally {
    await act(async () => finishStream?.());
    queryClient.clear();
  }
});

it("treats httptool web writes as unknown, builtin search as read-only, disables Raw JSON copy until all pages finish, and handles clipboard errors (M6)", async () => {
  let resolvePage2!: () => void;
  const page2Gate = new Promise<void>((resolve) => {
    resolvePage2 = resolve;
  });

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: { messageID?: string }; query?: { after?: string } } }) => {
    if (path !== "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages") throw Error(path);
    const mid = opts?.params?.path?.messageID;
    const after = opts?.params?.query?.after;
    if (mid === "t_web") {
      return ok({
        items: [{ id: "w1", position: 0, type: "tool", status: "succeeded", data: { name: "fs_notify", kind: "web", output: '{"notified":true}' } }],
        pagination: { has_more_after: false },
      });
    }
    if (mid === "t_search") {
      if (!after) {
        return ok({
          items: [
            { id: "s1", position: 0, type: "tool", status: "succeeded", data: { name: "search", kind: "other", output: '{"items":[]}' } },
          ],
          pagination: { has_more_after: true, after_cursor: "p2" },
        });
      }
      await page2Gate;
      return ok({
        items: [
          { id: "s2", position: 1, type: "tool", status: "succeeded", data: { name: "execute", output: JSON.stringify({ receiptID: "r_ro", writeAttempted: false, output: 1 }) } },
        ],
        pagination: { has_more_after: false },
      });
    }
    return ok({ items: [], pagination: {} });
  }) as never);

  const rows: Row[] = [
    {
      type: "turn",
      id: "t_web",
      message: { id: "t_web", sessionID: "s_m6b", type: "text", status: "succeeded", content: "notified", isSelf: false },
      turn: { durationMs: 500, changedFileCount: 0 },
      steers: [],
    },
    {
      type: "turn",
      id: "t_search",
      message: { id: "t_search", sessionID: "s_m6b", type: "text", status: "succeeded", content: "found", isSelf: false },
      turn: { durationMs: 500, changedFileCount: 0 },
      steers: [],
    },
  ];
  const settled = extractSettledTurns(rows);
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const writeText = vi.fn().mockRejectedValueOnce(new Error("NotAllowedError")).mockResolvedValueOnce(undefined);
  Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
  const toastError = vi.spyOn(toast, "error").mockImplementation(() => "err-id");

  render(
    <QueryClientProvider client={qc}>
      <ChatRunDetailsPeek open sessionID="s_m6b" turns={settled} onClose={() => {}} />
    </QueryClientProvider>,
  );

  const peek = await screen.findByRole("complementary", { name: assistantText.executionDetails });
  fireEvent.click(within(peek).getByRole("tab", { name: assistantText.tabRaw }));
  const copyBtn = within(peek).getByRole<HTMLButtonElement>("button", { name: assistantText.copyJson });
  expect(copyBtn.disabled).toBe(true);

  await act(async () => resolvePage2());
  await waitFor(() => expect(copyBtn.disabled).toBe(false));

  fireEvent.click(copyBtn);
  await waitFor(() => expect(toastError).toHaveBeenCalledWith(shared.copyFailed));

  fireEvent.click(copyBtn);
  await waitFor(() => expect(writeText).toHaveBeenCalledTimes(2));
  expect(writeText.mock.calls[1][0]).toContain('"id": "s1"');
  expect(writeText.mock.calls[1][0]).toContain('"id": "s2"');

  fireEvent.click(within(peek).getByRole("tab", { name: assistantText.tabReceipt }));
  expect(await within(peek).findByText(assistantText.noWritesInTurn)).toBeTruthy();

  fireEvent.click(within(peek).getByRole("button", { name: assistantText.previousTurn }));
  expect(await within(peek).findByText(assistantText.writeStatusUnknown)).toBeTruthy();
  expect(within(peek).queryByText(assistantText.noWritesInTurn)).toBeNull();
});

it("keeps find results closed if in-flight loadMore settles after selection and resets searching state immediately on Clear (M8)", async () => {
  let resolveSlowFirst!: () => void;
  let resolveSlowMore!: () => void;
  const slowFirst = new Promise<void>((resolve) => {
    resolveSlowFirst = resolve;
  });
  const slowMore = new Promise<void>((resolve) => {
    resolveSlowMore = resolve;
  });

  vi.spyOn(client, "GET").mockImplementation((async (_path: string, opts?: { params?: { query?: { keyword?: string; before?: string } } }) => {
    const q = opts?.params?.query ?? {};
    if (q.keyword === "slow") {
      await slowFirst;
      return ok({ items: [{ id: "m_slow", sessionID: "s_f", type: "text", isSelf: true, content: "slow hit" }], pagination: {} });
    }
    if (q.keyword === "second") {
      if (q.before === "cur_2") {
        await slowMore;
        return ok({ items: [{ id: "m_2", sessionID: "s_f", type: "text", isSelf: true, content: "second hit 2" }], pagination: { has_more_before: false } });
      }
      return ok({
        items: [{ id: "m_1", sessionID: "s_f", type: "text", isSelf: true, content: "second hit 1" }],
        pagination: { has_more_before: true, before_cursor: "cur_2" },
      });
    }
    return ok({ items: [], pagination: {} });
  }) as never);

  const onSelectHit = vi.fn();
  render(<AssistantFindBar sessionID="s_f" open onSelectHit={onSelectHit} onClose={() => {}} />);

  const input = screen.getByRole<HTMLInputElement>("searchbox", { name: assistantText.searchInConversation });
  const submitBtn = screen.getByRole<HTMLButtonElement>("button", { name: assistantText.search });

  fireEvent.change(input, { target: { value: "slow" } });
  fireEvent.submit(input.closest("form")!);
  expect(submitBtn.disabled).toBe(true);

  fireEvent.click(screen.getByRole("button", { name: assistantText.clear }));
  await act(async () => resolveSlowFirst());

  fireEvent.change(input, { target: { value: "second" } });
  expect(submitBtn.disabled).toBe(false);
  fireEvent.submit(input.closest("form")!);

  const hit1 = await screen.findByRole("button", { name: /second hit 1/ });
  fireEvent.click(screen.getByRole("button", { name: assistantText.loadMore }));
  fireEvent.click(hit1);
  expect(onSelectHit).toHaveBeenCalledWith(expect.objectContaining({ id: "m_1" }));
  expect(document.querySelector("[data-find-results]")).toBeNull();

  await act(async () => resolveSlowMore());
  expect(document.querySelector("[data-find-results]")).toBeNull();
});

it("allows expanding and collapsing trace steps in ChatRunDetailsPeek with formatted JSON and copy buttons", async () => {
  const writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });

  vi.spyOn(client, "GET").mockResolvedValue(
    ok({
      items: [
        {
          id: "sub_trace_1",
          position: 0,
          type: "tool",
          status: "succeeded",
          data: {
            name: "bot.save",
            title: "bot.save",
            kind: "edit",
            durationMs: 1200,
            arguments: { op: "update", botID: "bot_1" },
            output: '{"id":"bot_1","name":"小戴问题助手"}',
          },
        },
      ],
      pagination: { has_more_after: false },
    }),
  );

  const settled = extractSettledTurns([
    { type: "user", id: "u_t", message: { id: "u_t", sessionID: "s_t", type: "text", content: "更新 bot", isSelf: true } },
    {
      type: "turn",
      id: "m_t",
      message: { id: "m_t", sessionID: "s_t", replyTo: "u_t", type: "text", status: "succeeded", content: "完成", isSelf: false },
      turn: { durationMs: 1200, changedFileCount: 0 },
      steers: [],
    },
  ]);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={query}>
      <ChatRunDetailsPeek open sessionID="s_t" turns={settled} onClose={() => {}} />
    </QueryClientProvider>,
  );

  const peek = screen.getByRole("complementary", { name: assistantText.executionDetails });
  const stepToggle = await within(peek).findByRole("button", { name: /bot\.save/ });
  expect(stepToggle.getAttribute("aria-expanded")).toBe("false");
  expect(peek.querySelector("pre")).toBeNull();

  fireEvent.click(stepToggle);
  expect(stepToggle.getAttribute("aria-expanded")).toBe("true");
  const pres = peek.querySelectorAll("pre");
  expect(pres).toHaveLength(2);
  expect(pres[0].textContent).toBe('{\n  "op": "update",\n  "botID": "bot_1"\n}');
  expect(pres[1].textContent).toBe('{\n  "id": "bot_1",\n  "name": "小戴问题助手"\n}');

  const copyButtons = within(peek).getAllByRole("button", { name: shared.copy });
  expect(copyButtons).toHaveLength(2);
  fireEvent.click(copyButtons[0]);
  await waitFor(() => expect(writeText).toHaveBeenCalledWith('{\n  "op": "update",\n  "botID": "bot_1"\n}'));

  fireEvent.click(stepToggle);
  expect(stepToggle.getAttribute("aria-expanded")).toBe("false");
  expect(peek.querySelector("pre")).toBeNull();
});

it("M1: promotes existing session on newer message.created, refreshes mixed timeline on unknown session, and refreshes Bot recent 5 list when off-list Bot session activates", async () => {
  const bots = [{ id: "bot_a", slug: "sales", name: "销售顾问", avatar: "preset:fox/sky", enabled: true }];
  let mixedItems: ChatSessionItem[] = [
    { id: "sess_top", name: "最新会话", content: "top", lastMessageTime: "2026-12-20T10:00:00Z" },
    { id: "sess_older", botID: "bot_a", name: "旧 Bot 会话", content: "old", lastMessageTime: "2026-12-20T08:00:00Z" },
  ];
  let recentItems: ChatSessionItem[] = [
    { id: "sess_recent_1", botID: "bot_a", name: "近期一", content: "r1", lastMessageTime: "2026-12-20T09:00:00Z" },
  ];
  let recentCalls = 0;

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { query?: Record<string, unknown> } }) => {
    if (path === "/api/v1/bots") return ok({ items: bots });
    if (path === "/api/v1/bots/{botID}") return ok(bots[0]);
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions") {
      const q = opts?.params?.query ?? {};
      if (q.botID === "bot_a") {
        recentCalls += 1;
        return ok({ items: recentItems, pagination: {} });
      }
      return ok({ items: mixedItems, pagination: {} });
    }
    if (path.endsWith("/messages") || path.endsWith("/questions") || path.endsWith("/approvals")) return ok({ items: [], pagination: {} });
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  const { queryClient } = setup("/assistant?botID=bot_a");
  try {
    const aside = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("aside");
      expect(el).not.toBeNull();
      return el!;
    });
    await within(aside).findByRole("link", { name: /最新会话/ });
    await within(aside).findByRole("link", { name: /旧 Bot 会话/ });
    await waitFor(() => expect(document.querySelector("[data-bot-recent-sessions]")?.textContent).toContain("近期一"));

    const initialOrder = Array.from(aside.querySelectorAll<HTMLElement>("[data-chat-session-row]")).map((el) =>
      el.getAttribute("data-chat-session-row"),
    );
    expect(initialOrder).toEqual(["sess_top", "sess_older"]);

    recentItems = [
      { id: "sess_older", botID: "bot_a", name: "旧 Bot 会话", content: "刚刚激活", lastMessageTime: "2026-12-20T12:00:00Z" },
      ...recentItems,
    ];
    const recentCallsBefore = recentCalls;
    await act(async () => {
      listeners.forEach((fn) =>
        fn({
          id: "ev-promote",
          source: "/chat/sessions/sess_older",
          type: "message.created",
          data: {
            id: "m_promote",
            sessionID: "sess_older",
            type: "text",
            isSelf: true,
            content: "刚刚激活",
            time: "2026-12-20T12:00:00Z",
          },
        }),
      );
    });

    await waitFor(() => {
      const nextOrder = Array.from(aside.querySelectorAll<HTMLElement>("[data-chat-session-row]")).map((el) =>
        el.getAttribute("data-chat-session-row"),
      );
      expect(nextOrder).toEqual(["sess_older", "sess_top"]);
    });
    await waitFor(() => expect(recentCalls).toBeGreaterThan(recentCallsBefore));
    await waitFor(() => expect(document.querySelector("[data-bot-recent-sessions]")?.textContent).toContain("旧 Bot 会话"));

    mixedItems = [
      { id: "sess_other_window", name: "另一窗口新建", content: "hi", lastMessageTime: "2026-12-20T13:00:00Z" },
      ...mixedItems,
    ];
    await act(async () => {
      listeners.forEach((fn) =>
        fn({
          id: "ev-new-sess",
          source: "/chat/sessions/sess_other_window",
          type: "message.created",
          data: {
            id: "m_other",
            sessionID: "sess_other_window",
            type: "text",
            isSelf: true,
            content: "hi",
            time: "2026-12-20T13:00:00Z",
          },
        }),
      );
    });
    expect(await within(aside).findByRole("link", { name: /另一窗口新建/ })).toBeTruthy();
  } finally {
    queryClient.clear();
  }
});

it("M2: cancels in-flight initial Bot recent query on DELETE so a late pre-delete response cannot resurrect the deleted session", async () => {
  const bots = [{ id: "bot_a", slug: "sales", name: "销售顾问", avatar: "preset:fox/sky", enabled: true }];
  const deletedSession: ChatSessionItem = {
    id: "sess_del",
    botID: "bot_a",
    name: "待删会话",
    content: "bye",
    lastMessageTime: "2026-12-20T10:00:00Z",
  };
  const keptSession: ChatSessionItem = {
    id: "sess_keep",
    botID: "bot_a",
    name: "保留会话",
    content: "stay",
    lastMessageTime: "2026-12-20T09:00:00Z",
  };
  let deletedOnServer = false;
  let recentCallCount = 0;
  let resolveStaleRecent!: (value: unknown) => void;
  const staleRecentPromise = new Promise((resolve) => {
    resolveStaleRecent = resolve;
  });

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { query?: Record<string, unknown> } }) => {
    if (path === "/api/v1/bots") return ok({ items: bots });
    if (path === "/api/v1/bots/{botID}") return ok(bots[0]);
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions") {
      const q = opts?.params?.query ?? {};
      if (q.botID === "bot_a") {
        recentCallCount += 1;
        if (recentCallCount === 1) {
          return (await staleRecentPromise) as never;
        }
        return ok({ items: deletedOnServer ? [keptSession] : [deletedSession, keptSession], pagination: {} });
      }
      return ok({ items: deletedOnServer ? [keptSession] : [deletedSession, keptSession], pagination: {} });
    }
    return ok({ items: [], pagination: {} });
  }) as never);

  vi.spyOn(client, "DELETE").mockImplementation((async () => {
    deletedOnServer = true;
    return ok({});
  }) as never);

  const { queryClient } = setup("/assistant?botID=bot_a");
  try {
    const aside = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("aside");
      expect(el).not.toBeNull();
      return el!;
    });
    const delRow = await waitFor(() => {
      const el = aside.querySelector<HTMLElement>('[data-chat-session-row="sess_del"]');
      expect(el).not.toBeNull();
      return el!;
    });
    await waitFor(() => expect(recentCallCount).toBe(1));

    const actionsBtn = within(delRow).getByRole("button", { name: assistantText.sessionActions });
    fireEvent.pointerDown(actionsBtn, { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(await screen.findByRole("menuitem", { name: assistantText.delete }));
    fireEvent.click(await screen.findByRole("button", { name: assistantText.deleteConversationAction }));

    await waitFor(() => expect(aside.querySelector('[data-chat-session-row="sess_del"]')).toBeNull());
    await waitFor(() => expect(recentCallCount).toBeGreaterThanOrEqual(2));

    await act(async () => {
      resolveStaleRecent(ok({ items: [deletedSession, keptSession], pagination: {} }));
      await Promise.resolve();
    });

    const recentSection = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-bot-recent-sessions]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(recentSection.textContent).toContain("保留会话");
    expect(recentSection.textContent).not.toContain("待删会话");
  } finally {
    queryClient.clear();
  }
});

it("M1 follow-up: refreshes mixedSessions when message.created hits a 101st session cached only in search results", async () => {
  const first100: ChatSessionItem[] = Array.from({ length: 100 }, (_, i) => ({
    id: `sess_${i + 1}`,
    name: `会话 ${i + 1}`,
    content: `msg ${i + 1}`,
    lastMessageTime: `2026-12-20T09:${String(Math.floor(i / 60)).padStart(2, "0")}:${String(i % 60).padStart(2, "0")}Z`,
  }));
  const session101: ChatSessionItem = {
    id: "x101",
    name: "第 101 条归档会话",
    content: "old 101",
    lastMessageTime: "2026-12-18T08:00:00Z",
  };
  let promoted101 = false;
  let mixedCalls = 0;

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { query?: Record<string, unknown> } }) => {
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions") {
      const q = opts?.params?.query ?? {};
      if (q.keyword) return ok({ items: [session101], pagination: {} });
      mixedCalls += 1;
      const items = promoted101
        ? [{ ...session101, content: "刚收到新消息", lastMessageTime: "2026-12-20T14:00:00Z" }, ...first100]
        : first100;
      return ok({ items, pagination: { has_more_after: true, after_cursor: "cur_100" } });
    }
    return ok({ items: [], pagination: {} });
  }) as never);

  const { queryClient } = setup("/assistant");
  try {
    const aside = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("aside");
      expect(el).not.toBeNull();
      return el!;
    });
    await waitFor(() => expect(aside.querySelector('[data-chat-session-row="sess_1"]')).not.toBeNull());
    expect(aside.querySelector('[data-chat-session-row="x101"]')).toBeNull();

    queryClient.setQueryData(chatKeys.searchSessions("101"), {
      pages: [{ items: [session101], pagination: { has_more_after: false } }],
      pageParams: [undefined],
    });

    const mixedCallsBefore = mixedCalls;
    promoted101 = true;
    await act(async () => {
      listeners.forEach((fn) =>
        fn({
          id: "ev-x101",
          source: "/chat/sessions/x101",
          type: "message.created",
          data: {
            id: "m_101",
            sessionID: "x101",
            type: "text",
            isSelf: true,
            content: "刚收到新消息",
            time: "2026-12-20T14:00:00Z",
          },
        }),
      );
    });

    await waitFor(() => expect(mixedCalls).toBeGreaterThan(mixedCallsBefore));
    expect(await within(aside).findByRole("link", { name: /第 101 条归档会话/ })).toBeTruthy();
  } finally {
    queryClient.clear();
  }
});

it("defaults Chat subnav collapsed when localStorage is empty and remembers expanded state across remount", async () => {
  localStorage.removeItem("morning-chat-history-open");
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions") return ok({ items: [], pagination: {} });
    return ok({ items: [], pagination: {} });
  }) as never);

  const first = setup("/assistant");
  try {
    await screen.findByRole("textbox", { name: assistantText.message });
    expect(document.querySelector("aside")).toBeNull();

    fireEvent.keyDown(window, { key: "\\", code: "Backslash", ctrlKey: true, shiftKey: true });
    await waitFor(() => expect(document.querySelector("aside")).not.toBeNull());
    expect(localStorage.getItem("morning-chat-history-open")).toBe("true");
  } finally {
    first.queryClient.clear();
    cleanup();
  }

  const second = setup("/assistant");
  try {
    await waitFor(() => expect(document.querySelector("aside")).not.toBeNull());
  } finally {
    second.queryClient.clear();
  }
});
