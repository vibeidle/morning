// @vitest-environment jsdom
import { shared } from "@/locales/shared";
import { shellText } from "@/locales/library";
import { automationsText } from "@/locales/automations";
import { errorsChinese } from "@/locales/errors";
import { workbenchText } from "@/locales/workbench";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, afterEach, expect, it, vi } from "vitest";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { chatSearch } from "@/lib/chat-link";
import { toast } from "sonner";
import { client } from "@/lib/api";
import { setPromptEditorText } from "@/test/prompt-editor";
import AutomationDetailPage from "./automation-detail";
import AutomationEditPage from "./automation-edit";
import AutomationNewPage from "./automation-new";
import AutomationsPage from "./automations";

beforeEach(() => chooseLocale("zh-Hans"));

// The shell scrolls to top after mounting and Radix measures popovers; jsdom implements neither.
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
const page = (items: unknown[]) => ok({ items, pagination: {} });

/** automation mirrors the fields the detail page reads; the API types remain the contract. */
function automation(overrides: Record<string, unknown> = {}) {
  return {
    id: "tsk_1",
    name: "每日整理",
    action: {kind: "tool", tool:"local.fixture.run", input:{}, arguments: {}},
    senders: {allow: [], deny: []},
    trigger: "message",
    enabled: true,
    permissionMode: "standard",
    sessionRules: [],
    messageFilters: [],
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
    subject: "local_admin",
    scheduleError: "",
    everySeconds: 0,
    cron: "",
    events: [],
    ...overrides,
  };
}

/** mockApi answers the automation, its runs and the pickers. */
function mockApi({ task = automation() } = {}) {
  return vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/automations") return page([task]);
    if (path === "/api/v1/automations/{automationID}") return ok(task);
    if (path === "/api/v1/runs") return page([]);
    if (path === "/api/v1/channels") return page([{ id: "ch_1", type: "mock", name: "示例账号", online: true }]);
    return page([]);
  }) as never);
}

/** setup mounts the page behind the /app/automations/$automationID route id used by getRouteApi. */
function setup(initial = "/automations/tsk_1", query = new QueryClient({ defaultOptions: { queries: { retry: false } } })) {
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app" });
  const detail = createRoute({ getParentRoute: () => app, path: "/automations/$automationID", component: AutomationDetailPage });
  const edit = createRoute({ getParentRoute: () => app, path: "/automations/$automationID/edit", component: AutomationEditPage });
  const create = createRoute({
    getParentRoute: () => app,
    path: "/automations/new",
    validateSearch: (s: Record<string, unknown>) => ({
      botID: typeof s.botID === "string" && s.botID ? s.botID : undefined,
      template: typeof s.template === "string" && s.template ? s.template : undefined,
    }),
    component: AutomationNewPage,
  });
  const list = createRoute({
    getParentRoute: () => app,
    path: "/automations",
    validateSearch: (s: Record<string, unknown>) => ({
      filter: typeof s.filter === "string" && s.filter ? s.filter : undefined,
      botID: typeof s.botID === "string" && s.botID ? s.botID : undefined,
      permissionMode: typeof s.permissionMode === "string" && s.permissionMode ? s.permissionMode : undefined,
      q: typeof s.q === "string" && s.q ? s.q : undefined,
    }),
    component: initial === "/automations" || initial.startsWith("/automations?") ? AutomationsPage : () => <div>自动化列表</div>,
  });
  const run = createRoute({ getParentRoute: () => app, path: "/runs/$runID", component: () => <div>运行详情</div> });
  const assistant = createRoute({
    getParentRoute: () => app,
    path: "/assistant",
    validateSearch: (s: Record<string, unknown>) => ({ prompt: typeof s.prompt === "string" ? s.prompt : undefined }),
    component: function AssistantStub() {
      const search = assistant.useSearch();
      return <div data-testid="assistant-prompt">{search.prompt}</div>;
    },
  });
  const chatSession = createRoute({ getParentRoute: () => app, path: "/chat/$channelID/$sessionID", validateSearch: chatSearch, component: () => <div>会话</div> });
  const tree = root.addChildren([app.addChildren([create, detail, edit, list, run, assistant, chatSession])]);
  const router = createRouter({ routeTree: tree, history: createMemoryHistory({ initialEntries: [initial] }) });
  render(
    <QueryClientProvider client={query}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return router;
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it("names weekly, hourly and manual schedules in their automation rows", async () => {
  const items = [
    automation({ id: "weekly", name: "每周一整理客户回访", trigger: "cron", cron: "0 9 * * 1" }),
    automation({ id: "hourly", name: "每小时检查新线索", trigger: "interval", everySeconds: 3600 }),
    automation({ id: "manual", name: "季度复盘", trigger: "manual" }),
  ];
  vi.spyOn(client, "GET").mockResolvedValue(page(items));
  setup("/automations");
  for (const [name, schedule] of [["每周一整理客户回访", "每周一 09:00"], ["每小时检查新线索", "每小时"], ["季度复盘", "手动"]]) {
    const row = (await screen.findByText(name)).closest("[data-automation-row]")!;
    expect(row.textContent).toContain(schedule);
  }
});

it("M12: names the event trigger in the list and copies each configured event from the detail condition row", async () => {
  const events = ["slack.database.changed", "message.created"];
  mockApi({ task: automation({ name: "监听群变更", trigger: "event", events }) });
  const writeText = vi.fn().mockResolvedValue(undefined);
  vi.stubGlobal("navigator", Object.assign(Object.create(navigator), { clipboard: { writeText } }));
  try {
    setup("/automations");
    const titleEl = await screen.findByText("监听群变更");
    const row = titleEl.closest("[data-automation-row]")!;
    expect(row.textContent).toContain(shared.triggerEvent);
    expect(row.textContent).not.toContain(events[0]);
    fireEvent.click(titleEl);
    const eventsContainer = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-automation-events]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(screen.queryByText(shared.techInfo)).toBeNull();
    for (const event of events) {
      const value = within(eventsContainer).getByText(event, { selector: "code" });
      fireEvent.click(within(value.parentElement!).getByRole("button", { name: new RegExp(shared.copy) }));
    }
    expect(writeText.mock.calls).toEqual(events.map(event => [event]));
  } finally {
    vi.unstubAllGlobals();
  }
});

it("keeps unambiguous function labels when a saved automation's plugin is no longer installed", async () => {
  const tasks = [
    automation({ id: "weekly", name: "生成周报", action: { kind: "tool", tool: "demo.write" } }),
    automation({ id: "monthly", name: "生成月报", action: { kind: "tool", tool: "demo.reports.write" } }),
  ];
  vi.spyOn(client, "GET").mockImplementation(async path => page(path === "/api/v1/automations" ? tasks : []));
  setup("/automations");
  const simple = (await screen.findByText("生成周报")).closest("[data-automation-row]")!;
  const dotted = screen.getByText("生成月报").closest("[data-automation-row]")!;
  expect(simple.textContent).toContain(shared.pluginFunction("demo", "write"));
  expect(dotted.textContent).toContain("demo.reports.write");
});

it("keeps an edited automation through a refresh on /automations/$id/edit, guards dirty leave, and initializes the next item's draft", async () => {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  const next = automation({ id: "tsk_2", name: "Second schedule" });
  query.setQueryData(["me"], { kind: "apikey", channelPermissions: [] });
  query.setQueryData(["automation", next.id], next);
  mockApi();
  const router = setup("/automations/tsk_1", query);
  fireEvent.keyDown(await screen.findByRole("button", { name: shellText("ShellPageActions") }), { key: "ArrowDown" });
  fireEvent.click(await screen.findByRole("menuitem", { name: automationsText.edit }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/automations/tsk_1/edit"));
  const field = await screen.findByRole<HTMLInputElement>("textbox", { name: new RegExp(`^${automationsText.name}`) });
  fireEvent.change(field, { target: { value: "Unsaved name" } });
  await act(async () => { query.setQueryData(["automation", "tsk_1"], automation({ name: "Background name" })); });
  expect(field.value).toBe("Unsaved name");

  void router.navigate({ to: "/automations/$automationID/edit", params: { automationID: next.id } });
  const dialog = await screen.findByRole("alertdialog");
  fireEvent.click(within(dialog).getByRole("button", { name: "放弃并离开" }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/automations/tsk_2/edit"));
  expect((await screen.findByRole<HTMLInputElement>("textbox", { name: new RegExp(`^${automationsText.name}`) })).value).toBe("Second schedule");
});

it("keeps a refused automation delete on the named object", async () => {
  mockApi();
  const remove = vi.spyOn(client, "DELETE").mockResolvedValue({ response: new Response(null, { status: 404 }), error: { code: "common.not_found", message: "Automation not found" } });
  setup();
  fireEvent.keyDown(await screen.findByRole("button", { name: shellText("ShellPageActions") }), { key: "ArrowDown" });
  fireEvent.click(await screen.findByRole("menuitem", { name: workbenchText.actionDeleteRule }));
  const dialog = within(await screen.findByRole("alertdialog", { name: formatMessage(automationsText.deleteAutomation, { name: "每日整理" }) }));
  await act(async () => { fireEvent.click(dialog.getByRole("button", { name: automationsText.delete })); });
  expect(dialog.queryByRole("alert")?.textContent).toBe("Automation not found");
  fireEvent.click(dialog.getByRole("button", { name: automationsText.cancel }));
  expect(remove).toHaveBeenCalledTimes(1);
});

it("D-48: supports inline editing of name, agent prompt, and permission tier with differential PUT and no TechInfo or session table", async () => {
  const agentRule = automation({
    id: "tsk_inline_1",
    name: "客服自动跟进",
    trigger: "message",
    permissionMode: "standard",
    debounceSeconds: 10,
    action: {
      kind: "agent",
      prompt: "原始指令",
      model: "gpt-custom",
      reasoning: "high",
      maxSteps: 16,
    },
  });
  mockApi({ task: agentRule });
  const putCalls: Array<Record<string, unknown>> = [];
  vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
    putCalls.push(init?.body ?? {});
    const body = init?.body ?? {};
    return ok({
      ...agentRule,
      ...body,
      action: body.action ? { ...agentRule.action, ...(body.action as Record<string, unknown>) } : agentRule.action,
    });
  }) as never);

  setup("/automations/tsk_inline_1");

  const nameInput = (await screen.findByLabelText("规则名称")) as HTMLInputElement;
  expect(nameInput.value).toBe("客服自动跟进");
  expect(screen.queryByText(shared.techInfo)).toBeNull();
  expect(screen.queryByText("在 Chat 中修改")).toBeNull();
  expect(screen.queryByText("会话状态")).toBeNull();
  expect(document.body.textContent).toContain("防抖 10 秒");

  fireEvent.change(nameInput, { target: { value: "客服 VIP 跟进" } });
  const promptArea = await screen.findByLabelText("执行指令");
  await setPromptEditorText(promptArea, "更新后的指令");
  fireEvent.click(screen.getByRole("radio", { name: /完全访问/ }));

  expect(screen.getByRole("button", { name: "放弃更改" })).toBeTruthy();
  fireEvent.keyDown(window, { key: "s", metaKey: true });

  await waitFor(() => expect(putCalls).toHaveLength(1));
  expect(putCalls[0]).toEqual({
    name: "客服 VIP 跟进",
    permissionMode: "full_access",
    action: {
      kind: "agent",
      prompt: "更新后的指令",
      model: "gpt-custom",
      reasoning: "high",
      maxSteps: 16,
    },
  });
  expect(putCalls[0].action).not.toHaveProperty("skillIDs");
});



it("surfaces a deleted accepted target and does not report a started Run", async () => {
  mockApi({ task: automation({ trigger: "manual" }) });
  const error = vi.spyOn(toast,"error");
  const success = vi.spyOn(toast,"success");
  const post = vi.spyOn(client,"POST").mockResolvedValue({error:{code:"automation.target_missing",message:"target_missing: accepted target was deleted",data:{reason:"target_missing"}},response:new Response(null,{status:404})} as never);
  setup();
  fireEvent.click(await screen.findByRole("button",{name:automationsText.runNow}));
  await waitFor(()=>expect(error).toHaveBeenCalledWith(errorsChinese["automation.target_missing"]));
  expect(success).not.toHaveBeenCalled();
  expect(post).toHaveBeenCalledOnce();
});

it("hides Run Now button on message and event automations in detail and list views and offers Trial instead", async () => {
  mockApi({ task: automation({ id: "tsk_msg", trigger: "message" }) });
  setup("/automations/tsk_msg");
  await screen.findByText("每日整理");
  expect(screen.queryByRole("button", { name: automationsText.runNow })).toBeNull();
  expect(screen.getByRole("button", { name: "试跑" })).toBeTruthy();
  cleanup();

  mockApi({ task: automation({ id: "tsk_evt", trigger: "event" }) });
  setup("/automations/tsk_evt");
  await screen.findByText("每日整理");
  expect(screen.queryByRole("button", { name: automationsText.runNow })).toBeNull();
  expect(screen.getByRole("button", { name: "试跑" })).toBeTruthy();
  cleanup();

  const items = [
    automation({ id: "tsk_msg_row", name: "消息规则", trigger: "message" }),
    automation({ id: "tsk_evt_row", name: "事件规则", trigger: "event" }),
    automation({ id: "tsk_cron_row", name: "定时规则", trigger: "cron", cron: "0 9 * * *" }),
  ];
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/automations") return page(items);
    return page([]);
  }) as never);
  setup("/automations");

  const msgRow = (await screen.findByText("消息规则")).closest("[data-automation-row]") as HTMLElement;
  const evtRow = screen.getByText("事件规则").closest("[data-automation-row]") as HTMLElement;
  const cronRow = screen.getByText("定时规则").closest("[data-automation-row]") as HTMLElement;
  expect(within(msgRow).queryByRole("button", { name: /立即运行/ })).toBeNull();
  expect(within(msgRow).getByRole("button", { name: /试跑/ })).toBeTruthy();
  expect(within(evtRow).queryByRole("button", { name: /立即运行/ })).toBeNull();
  expect(within(evtRow).getByRole("button", { name: /试跑/ })).toBeTruthy();
  expect(within(cronRow).getByRole("button", { name: /立即运行/ })).toBeTruthy();
});

it("Wave 3 D-09: strictly classifies trigger === once, keeps dedupKey searchable, separates completed once under inactive, and preserves Chat entry", async () => {
  const items = [
    automation({
      id: "tsk_script",
      name: "自动答疑脚本",
      action: { kind: "script", scriptPath: "/scripts/auto-reply" },
      trigger: "message",
      debounceSeconds: 5,
      dedupKey: "reply:ch_1:vip",
      sessionRules: [{ channelID: "ch_1", sessionIDs: [] }],
    }),
    automation({
      id: "tsk_agent",
      name: "智能日报整理",
      action: { kind: "agent", prompt: "整理今天的群聊重点" },
      trigger: "cron",
      cron: "0 18 * * *",
    }),
    automation({
      id: "tsk_once_active",
      name: "VIP 群冷场提醒",
      action: { kind: "script", code: "morning.log('follow up');" },
      trigger: "once",
      enabled: true,
      at: "2030-01-02T09:30:00Z",
      dedupKey: "followup:ch_1:vip",
    }),
    automation({
      id: "tsk_once_done",
      name: "已完成的一次性回访",
      action: { kind: "agent", prompt: "回访客户" },
      trigger: "once",
      enabled: false,
      at: "2026-01-02T09:30:00Z",
      onceConsumedAt: "2026-01-02T09:30:05Z",
    }),
    automation({
      id: "tsk_paused",
      name: "暂停的定时巡检",
      action: { kind: "agent", prompt: "巡检" },
      trigger: "cron",
      cron: "0 9 * * *",
      enabled: false,
    }),
  ];
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/automations") return page(items);
    if (path === "/api/v1/channels") return page([{ id: "ch_1", type: "mock", name: "Mattermost", online: true }]);
    return page([]);
  }) as never);

  setup("/automations");

  const scriptRow = (await screen.findByText("自动答疑脚本")).closest("[data-automation-row]") as HTMLElement;
  expect(scriptRow.textContent).toContain("/scripts/auto-reply");

  const header = screen.getByRole("region", { name: shellText("ShellPageHeader") });
  expect(header.querySelector('[role="tab"]')).toBeNull();
  expect(within(header).queryByRole("link", { name: /待确认/ })).toBeNull();
  expect(within(header).queryByRole("link", { name: /Bots/ })).toBeNull();
  const sidebar = document.querySelector("[data-automation-subnav]") as HTMLElement;
  expect(within(sidebar).getByRole("link", { name: /待确认/ })).toBeTruthy();
  expect(within(sidebar).getByRole("link", { name: /Bots/ })).toBeTruthy();
  expect(within(sidebar).getByRole("link", { name: /规则与定时/ })).toBeTruthy();
  expect(within(sidebar).getByRole("link", { name: /运行记录/ })).toBeTruthy();

  fireEvent.click(within(sidebar).getByRole("button", { name: /一次性待跟进/ }));
  expect(await screen.findByText("VIP 群冷场提醒")).toBeTruthy();
  expect(screen.queryByText("自动答疑脚本")).toBeNull();
  expect(screen.queryByText("已完成的一次性回访")).toBeNull();

  fireEvent.click(within(sidebar).getByRole("button", { name: /收到消息与事件/ }));
  expect(await screen.findByText("自动答疑脚本")).toBeTruthy();
  expect(screen.queryByText("VIP 群冷场提醒")).toBeNull();

  fireEvent.click(within(sidebar).getByRole("button", { name: /未生效/ }));
  const completedGroup = await waitFor(() => {
    const el = document.querySelector("[data-completed-once-group]") as HTMLElement | null;
    expect(el).not.toBeNull();
    return el!;
  });
  const otherGroup = document.querySelector("[data-other-inactive-group]") as HTMLElement;
  expect(within(completedGroup).getByText("已完成的一次性回访")).toBeTruthy();
  expect(within(otherGroup).getByText("暂停的定时巡检")).toBeTruthy();

  fireEvent.click(within(sidebar).getByRole("button", { name: /全部规则/ }));
  const searchInput = screen.getByPlaceholderText("搜索规则名称、提示词或 dedupKey");
  fireEvent.change(searchInput, { target: { value: "reply:ch_1:vip" } });
  await waitFor(() => {
    expect(screen.getByText("自动答疑脚本")).toBeTruthy();
    expect(screen.queryByText("智能日报整理")).toBeNull();
  });

  expect(within(header).queryByRole("button", { name: automationsText.configureWithChat })).toBeNull();
  expect(within(header).queryByRole("button", { name: automationsText.guidedNewTitle })).toBeNull();
  fireEvent.pointerDown(within(header).getByRole("button", { name: shellText("ShellPageActions") }), {
    button: 0,
    ctrlKey: false,
    pointerType: "mouse",
  });
  fireEvent.click(await screen.findByRole("menuitem", { name: automationsText.configureWithChat }));
  expect((await screen.findByTestId("assistant-prompt")).textContent).toBe(automationsText.configureWithChatPrompt);
});

it("Wave 3: runs zero-side-effect dry-run trial drawer for message automation and renders steps, tools, and proposed replies", async () => {
  mockApi({
    task: automation({
      id: "tsk_msg",
      name: "群聊自动答疑",
      trigger: "message",
      action: { kind: "agent", prompt: "礼貌回复客户问题" },
      sessionRules: [{ channelID: "ch_1", sessionIDs: ["room_vip"] }],
    }),
  });
  const postSpy = vi.spyOn(client, "POST").mockResolvedValue(
    ok({
      automationID: "tsk_msg",
      actionKind: "agent",
      matched: true,
      executed: true,
      summary: "已命中规则并生成 1 条拟议草稿（零业务副作用）",
      steps: [
        { step: "触发器与会话范围校验", passed: true, detail: "命中 ch_1 / room_vip" },
      ],
      proposedReplies: [
        {
          tool: "outbox.create",
          mode: "draft",
          holdReason: "规则策略要求先经人工确认",
          targets: [{ channelID: "ch_1", sessionID: "room_vip" }],
          contents: [{ content: "您好，已收到您的问题，预计今天下午反馈进展。" }],
        },
      ],
      proposedActions: [
        {
          tool: "library.write",
          args: { path: "/notes/followup.md" },
          argsDigest: "abc1234567890",
        },
      ],
    }) as never,
  );

  setup("/automations/tsk_msg");
  await screen.findByText("群聊自动答疑");
  fireEvent.click(screen.getByRole("button", { name: "试跑" }));

  const dialog = await screen.findByRole("dialog");
  expect(within(dialog).getByText(/零业务副作用/)).toBeTruthy();
  fireEvent.click(within(dialog).getByRole("button", { name: "开始试跑" }));

  await waitFor(() =>
    expect(postSpy).toHaveBeenCalledWith(
      "/api/v1/automations/{automationID}/trial",
      expect.objectContaining({
        params: { path: { automationID: "tsk_msg" } },
      }),
    ),
  );
  expect(await within(dialog).findByText("已命中规则")).toBeTruthy();
  expect(within(dialog).getByText("触发器与会话范围校验")).toBeTruthy();
  expect(within(dialog).getByText("您好，已收到您的问题，预计今天下午反馈进展。")).toBeTruthy();
  expect(within(dialog).getByText("library.write")).toBeTruthy();
});

it("shows script details and debounce note on single-column AutomationDetailPage without Edit in Chat or TechInfo", async () => {
  mockApi({
    task: automation({
      id: "tsk_script",
      name: "冷场跟进规则",
      action: { kind: "script", code: "morning.log('ping');" },
      trigger: "message",
      debounceSeconds: 10,
      dedupKey: "followup:ch_1:room",
    }),
  });

  setup("/automations/tsk_script");

  const scriptRegion = await screen.findByRole("region", { name: automationsText.scriptSourceInline });
  expect(scriptRegion.textContent).toContain("morning.log('ping');");
  expect(document.body.textContent).toContain("防抖 10 秒");
  expect(screen.queryByRole("button", { name: "在 Chat 中修改" })).toBeNull();
  expect(screen.queryByText(shared.techInfo)).toBeNull();
});

it("displays non-silent personAccountAdvisories banner and explicitly opts in a linked account via PUT", async () => {
  const uriA = "morning://channels/ch_dc/contacts/alice_dc";
  const uriB = "morning://channels/ch_tg/contacts/alice_tg";
  const initialTask = automation({
    senders: { allow: [uriA], deny: [] },
    personAccountAdvisories: [
      {
        personID: "per_alice",
        displayName: "Alice Zhang",
        list: "allow",
        missingAccounts: [
          {
            identityURI: uriB,
            channelID: "ch_tg",
            channelType: "telegram",
            sourceID: "alice_tg",
            name: "Alice Telegram",
          },
        ],
      },
    ],
  });
  mockApi({ task: initialTask });
  const putSpy = vi.spyOn(client, "PUT").mockResolvedValue(
    ok({
      ...initialTask,
      senders: { allow: [uriA, uriB], deny: [] },
      personAccountAdvisories: [],
    }) as never,
  );
  setup();

  expect(await screen.findByText(automationsText.personAdvisoryTitle)).toBeTruthy();
  expect(screen.getByText("Alice Telegram")).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: automationsText.addToTrigger }));

  await waitFor(() => {
    expect(putSpy).toHaveBeenCalledWith(
      "/api/v1/automations/{automationID}",
      {
        params: { path: { automationID: "tsk_1" } },
        body: { senders: { allow: [uriA, uriB], deny: [] } },
      },
    );
  });
  await waitFor(() => {
    expect(document.querySelector("[data-person-advisories]")).toBeNull();
  });
});

it("uses explicit block wording for deny-list personAccountAdvisories and updates senders.deny via PUT", async () => {
  const uriA = "morning://channels/ch_dc/contacts/spam_dc";
  const uriB = "morning://channels/ch_tg/contacts/spam_tg";
  const initialTask = automation({
    senders: { allow: [], deny: [uriA] },
    personAccountAdvisories: [
      {
        personID: "per_spam",
        displayName: "Spam Bot",
        list: "deny",
        missingAccounts: [
          {
            identityURI: uriB,
            channelID: "ch_tg",
            channelType: "telegram",
            sourceID: "spam_tg",
            name: "Spam Telegram",
          },
        ],
      },
    ],
  });
  mockApi({ task: initialTask });
  const putSpy = vi.spyOn(client, "PUT").mockResolvedValue(
    ok({
      ...initialTask,
      senders: { allow: [], deny: [uriA, uriB] },
      personAccountAdvisories: [],
    }) as never,
  );
  setup();

  expect(await screen.findByText("Spam Telegram")).toBeTruthy();
  expect(screen.queryByRole("button", { name: automationsText.addToTrigger })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: automationsText.alsoBlock }));

  await waitFor(() => {
    expect(putSpy).toHaveBeenCalledWith(
      "/api/v1/automations/{automationID}",
      {
        params: { path: { automationID: "tsk_1" } },
        body: { senders: { allow: [], deny: [uriA, uriB] } },
      },
    );
  });
});

it("M14 & M17: distinguishes manually paused once from consumed once, hides nextRunAt when disabled, and makes main library scrollable", async () => {
  const pausedOnce = automation({
    id: "tsk_paused_once",
    name: "手动暂停的一次性规则",
    trigger: "once",
    at: "2099-05-01T09:00:00Z",
    enabled: false,
    scheduleError: "",
  });
  const consumedOnce = automation({
    id: "tsk_done_once",
    name: "已执行的一次性规则",
    trigger: "once",
    at: "2026-12-01T09:00:00Z",
    onceConsumedAt: "2026-12-01T09:00:05Z",
    enabled: false,
    scheduleError: "",
  });
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/automations") return page([pausedOnce, consumedOnce]);
    if (path === "/api/v1/automations/{automationID}") return ok(pausedOnce);
    if (path === "/api/v1/automations/{automationID}/sessions") return ok({ items: [] });
    if (path === "/api/v1/runs") return page([]);
    if (path === "/api/v1/channels") return page([]);
    return page([]);
  }) as never);

  setup("/automations");
  await screen.findByText("手动暂停的一次性规则");

  const library = document.querySelector<HTMLElement>("[data-automation-library]");
  const mainScroll = document.querySelector<HTMLElement>("[data-automation-main-scroll]");
  expect(library?.className.includes("overflow-y-auto") || mainScroll?.className.includes("overflow-y-auto")).toBe(true);

  fireEvent.click(screen.getByRole("button", { name: /未生效/ }));
  const completedGroup = await waitFor(() => {
    const el = document.querySelector<HTMLElement>("[data-completed-once-group]");
    expect(el).not.toBeNull();
    return el!;
  });
  expect(within(completedGroup).getByText("已执行的一次性规则")).toBeTruthy();
  expect(within(completedGroup).queryByText("手动暂停的一次性规则")).toBeNull();

  const otherGroup = document.querySelector<HTMLElement>("[data-other-inactive-group]")!;
  const pausedRow = within(otherGroup).getByText("手动暂停的一次性规则").closest("[data-automation-row]")!;
  expect(pausedRow.textContent).not.toContain("下次运行");
});

it("M15 & M16 trial: discards late trial responses after switching rules and notes instance_bg accounting", async () => {
  const ruleA = automation({ id: "tsk_trial_a", name: "规则 A", trigger: "message", sessionRules: [{ channelID: "ch_1", sessionIDs: ["room_a"] }] });
  const ruleB = automation({ id: "tsk_trial_b", name: "规则 B", trigger: "message", sessionRules: [{ channelID: "ch_1", sessionIDs: ["room_b"] }] });

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/automations") return page([ruleA, ruleB]);
    if (path === "/api/v1/channels") return page([{ id: "ch_1", type: "mock", name: "示例账号", online: true }]);
    return page([]);
  }) as never);

  let resolveTrialA!: (v: unknown) => void;
  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/automations/{automationID}/trial") {
      return await new Promise((resolve) => {
        resolveTrialA = resolve;
      });
    }
    return ok({});
  }) as never);

  setup("/automations");
  const rowA = (await screen.findByText("规则 A")).closest("[data-automation-row]") as HTMLElement;
  fireEvent.click(within(rowA).getByRole("button", { name: /试跑/ }));

  const dialog = await screen.findByRole("dialog");
  expect(dialog.textContent).not.toContain("instance_bg");
  expect(dialog.textContent).not.toContain("生效工具交集");
  expect(dialog.textContent).toContain("零业务副作用");
  fireEvent.click(within(dialog).getByRole("button", { name: "开始试跑" }));
  await waitFor(() => expect(resolveTrialA).toBeTypeOf("function"));

  fireEvent.click(within(dialog).getAllByRole("button", { name: "关闭" })[0]);
  const rowB = screen.getByText("规则 B").closest("[data-automation-row]") as HTMLElement;
  fireEvent.click(within(rowB).getByRole("button", { name: /试跑/ }));

  const dialogB = await screen.findByRole("dialog");
  expect(dialogB.textContent).toContain("试跑：规则 B");

  await act(async () => {
    resolveTrialA(
      ok({
        automationID: "tsk_trial_a",
        actionKind: "agent",
        matched: true,
        executed: true,
        steps: [{ step: "rule_match", passed: true, detail: "A matched" }],
        summary: "这是规则 A 的迟到摘要",
        proposedReplies: [],
        proposedActions: [],
      }),
    );
  });

  await act(async () => {
    await Promise.resolve();
  });
  expect(dialogB.textContent).not.toContain("这是规则 A 的迟到摘要");
  expect(dialogB.textContent).not.toContain("已命中规则");
});

it("M15 R2: re-running trial for the same rule clears prior success result before second request fails", async () => {
  const ruleA = automation({
    id: "tsk_trial_retry",
    name: "同规则重试",
    trigger: "message",
    sessionRules: [{ channelID: "ch_1", sessionIDs: ["room_a"] }],
  });

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/automations") return page([ruleA]);
    if (path === "/api/v1/channels") return page([{ id: "ch_1", type: "mock", name: "示例账号", online: true }]);
    return page([]);
  }) as never);

  let attempt = 0;
  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/automations/{automationID}/trial") {
      attempt += 1;
      if (attempt === 1) {
        return ok({
          automationID: "tsk_trial_retry",
          actionKind: "agent",
          matched: true,
          executed: true,
          steps: [{ step: "rule_match", passed: true, detail: "matched" }],
          summary: "第一次的判定",
          proposedReplies: [],
          proposedActions: [],
        });
      }
      throw new Error("R2_SECOND_TRIAL_FAILED");
    }
    return ok({});
  }) as never);

  setup("/automations");
  const row = (await screen.findByText("同规则重试")).closest("[data-automation-row]") as HTMLElement;
  fireEvent.click(within(row).getByRole("button", { name: /试跑/ }));

  const dialog = await screen.findByRole("dialog");
  fireEvent.click(within(dialog).getByRole("button", { name: "开始试跑" }));
  await within(dialog).findByText("第一次的判定");
  expect(within(dialog).getByText("已命中规则")).toBeTruthy();

  fireEvent.click(within(dialog).getByRole("button", { name: "开始试跑" }));
  await within(dialog).findByText(/R2_SECOND_TRIAL_FAILED/);
  expect(within(dialog).queryByText("第一次的判定")).toBeNull();
  expect(within(dialog).queryByText("已命中规则")).toBeNull();
  expect(within(dialog).queryByText("已模拟执行")).toBeNull();
});

it("M14 R2: manually paused once rule past its at timestamp without onceConsumedAt never enters completed group", async () => {
  const pausedPastOnce = automation({
    id: "tsk_paused_past_once",
    name: "暂停后跨时点的一次性规则",
    trigger: "once",
    at: "2026-01-01T09:00:00Z",
    enabled: false,
    scheduleError: "",
  });
  const consumedOnce = automation({
    id: "tsk_real_done_once",
    name: "真实消费完成的一次性规则",
    trigger: "once",
    at: "2026-01-02T09:00:00Z",
    onceConsumedAt: "2026-01-02T09:00:02Z",
    enabled: false,
    scheduleError: "",
  });
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/automations") return page([pausedPastOnce, consumedOnce]);
    if (path === "/api/v1/automations/{automationID}") return ok(pausedPastOnce);
    if (path === "/api/v1/automations/{automationID}/sessions") return ok({ items: [] });
    if (path === "/api/v1/runs") return page([]);
    if (path === "/api/v1/channels") return page([]);
    return page([]);
  }) as never);

  setup("/automations");
  await screen.findByText("暂停后跨时点的一次性规则");

  fireEvent.click(screen.getByRole("button", { name: /未生效/ }));
  const completedGroup = await waitFor(() => {
    const el = document.querySelector<HTMLElement>("[data-completed-once-group]");
    expect(el).not.toBeNull();
    return el!;
  });
  expect(within(completedGroup).getByText("真实消费完成的一次性规则")).toBeTruthy();
  expect(within(completedGroup).queryByText("暂停后跨时点的一次性规则")).toBeNull();

  const otherGroup = document.querySelector<HTMLElement>("[data-other-inactive-group]")!;
  const pausedRow = within(otherGroup).getByText("暂停后跨时点的一次性规则").closest("[data-automation-row]")!;
  expect(pausedRow.textContent).not.toContain("已完成");
});

it("Sol-2: message and event detail offer Trial while cron offers Run now, and create preview matches", async () => {
  mockApi({ task: automation({ id: "tsk_sol2_msg", trigger: "message" }) });
  setup("/automations/tsk_sol2_msg");
  expect(await screen.findByRole("button", { name: "试跑" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: automationsText.runNow })).toBeNull();
  cleanup();

  mockApi({ task: automation({ id: "tsk_sol2_evt", trigger: "event" }) });
  setup("/automations/tsk_sol2_evt");
  expect(await screen.findByRole("button", { name: "试跑" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: automationsText.runNow })).toBeNull();
  cleanup();

  mockApi({ task: automation({ id: "tsk_sol2_cron", trigger: "cron", cron: "0 9 * * *" }) });
  setup("/automations/tsk_sol2_cron");
  expect(await screen.findByRole("button", { name: automationsText.runNow })).toBeTruthy();
  expect(screen.queryByRole("button", { name: "试跑" })).toBeNull();
  cleanup();

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/automations") return page([]);
    if (path === "/api/v1/channels") return page([]);
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/skills") return page([]);
    if (path === "/api/v1/models") return ok({ providers: [] });
    return page([]);
  }) as never);
  const router = setup("/automations");
  const createBtn = await screen.findByRole("button", { name: automationsText.guidedNewTitle });
  fireEvent.click(createBtn);
  await waitFor(() => expect(router.state.location.pathname).toBe("/automations/new"));

  fireEvent.click(await screen.findByRole("button", { name: /群聊自动回复/ }));
  expect(screen.getByLabelText("规则摘要").textContent).toContain("试跑");
  expect(screen.getByLabelText("规则摘要").textContent).not.toContain("立即运行");

  fireEvent.click(screen.getByRole("radio", { name: /通道事件/ }));
  expect(screen.getByLabelText("规则摘要").textContent).toContain("试跑");

  fireEvent.click(screen.getByRole("radio", { name: /定时 Cron/ }));
  expect(screen.getByLabelText("规则摘要").textContent).toContain("立即运行");
  expect(screen.getByLabelText("规则摘要").textContent).not.toContain("试跑");
});

it("W2: renders shared PermissionTierPicker in detail, shows lastRun in table, isolates inline Switch, and invalidates botKeys on rule toggle", async () => {
  const rule1 = automation({
    id: "tsk_w2_1",
    name: "高权限告警",
    trigger: "cron",
    cron: "0 9 * * *",
    permissionMode: "full_access",
    enabled: true,
    lastRun: { id: "run_last_1", status: "failed", startedAt: "2026-12-20T05:00:00Z" },
  });
  const rule2 = automation({
    id: "tsk_w2_2",
    name: "只读日报",
    trigger: "cron",
    cron: "0 18 * * *",
    permissionMode: "read_only",
    enabled: true,
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { id: "u1", admin: true });
  const invalidateSpy = vi.spyOn(query, "invalidateQueries");

  vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string> } }) => {
    if (path === "/api/v1/automations") return page([rule1, rule2]);
    if (path === "/api/v1/automations/{automationID}") {
      return ok(init?.params?.path?.automationID === "tsk_w2_2" ? rule2 : rule1);
    }
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
    return page([]);
  }) as never);
  vi.spyOn(client, "PUT").mockResolvedValue(ok({ ...rule1, enabled: false }) as never);

  const router = setup("/automations", query);

  const row1 = (await screen.findByText("高权限告警")).closest("[data-automation-row]") as HTMLElement;
  expect(row1.textContent).toContain("完全访问");

  fireEvent.click(within(row1).getByRole("switch", { name: "停用 高权限告警" }));
  await waitFor(() => {
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ["bots"] });
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ["automations"] });
  });
  expect(router.state.location.pathname).toBe("/automations");

  fireEvent.click(screen.getByText("高权限告警"));
  await waitFor(() => expect(router.state.location.pathname).toBe("/automations/tsk_w2_1"));

  const permMatrix = await waitFor(() => {
    const el = document.querySelector<HTMLElement>('[data-permission-matrix="full_access"]');
    expect(el).not.toBeNull();
    return el!;
  });
  expect(document.querySelector("[data-full-access-warning]")?.textContent).toContain("风险较高：规则可以不经确认直接对外发送消息。");
  expect(permMatrix.textContent).toContain("允许");
  expect(permMatrix.textContent).toContain("拦截 / 需确认");
  expect(await screen.findByText("1 / 2")).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: "下一条" }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/automations/tsk_w2_2"));
  const permMatrix2 = await waitFor(() => {
    const el = document.querySelector<HTMLElement>('[data-permission-matrix="read_only"]');
    expect(el).not.toBeNull();
    return el!;
  });
  expect(permMatrix2.textContent).toContain("读取消息、资料库与人与群；在模型里总结，结果写进运行摘要");
});

it("M10: renders accurate SourceScope for empty and multi-session sessionRules and distinguishes canceled lastRun from success", async () => {
  const allSessionsRule = automation({
    id: "tsk_m10_all",
    name: "全会话巡检",
    trigger: "cron",
    cron: "0 9 * * *",
    enabled: true,
    sessionRules: [{ channelID: "ch_slack", sessionIDs: [] }],
    lastRun: { id: "run_c1", status: "canceled", startedAt: "2026-12-20T05:00:00Z" },
  });
  const multiSessionRule = automation({
    id: "tsk_m10_multi",
    name: "三群联动",
    trigger: "cron",
    cron: "0 10 * * *",
    enabled: true,
    sessionRules: [{ channelID: "ch_slack", sessionIDs: ["s1", "s2", "s3"] }],
    lastRun: { id: "run_ok1", status: "succeeded", startedAt: "2026-12-20T05:10:00Z" },
  });

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/automations") return page([allSessionsRule, multiSessionRule]);
    if (path === "/api/v1/channels") return page([{ id: "ch_slack", name: "Slack 研发", type: "slack", online: true }]);
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
    return page([]);
  }) as never);

  setup("/automations");

  const rowAll = (await screen.findByText("全会话巡检")).closest("[data-automation-row]") as HTMLElement;
  expect(rowAll.textContent).toContain("Slack 研发");
  expect(rowAll.textContent).toContain("全部会话");
  expect(rowAll.textContent).not.toContain("1 个会话");
  const canceledCell = rowAll.querySelector('[data-last-run-status="canceled"]') as HTMLElement;
  expect(canceledCell).not.toBeNull();
  expect(canceledCell.textContent).toContain("已取消");
  expect(canceledCell.querySelector(".text-success")).toBeNull();

  const rowMulti = screen.getByText("三群联动").closest("[data-automation-row]") as HTMLElement;
  expect(rowMulti.textContent).toContain("Slack 研发");
  expect(rowMulti.textContent).not.toContain("1 个会话");
  expect(rowMulti.textContent).toMatch(/3|s1/);
});

it("M11: exposes LoadMore when local filter has 0 matches on page 1, and aligns inactive display, J/K, and detail stepper order", async () => {
  const page1Rule = automation({
    id: "tsk_p1_1",
    name: "定时巡检甲",
    trigger: "cron",
    cron: "0 9 * * *",
    enabled: true,
  });
  const page2Match = automation({
    id: "tsk_p2_101",
    name: "第一百零一条命中",
    trigger: "cron",
    cron: "0 10 * * *",
    enabled: true,
  });

  vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
    if (path === "/api/v1/automations") {
      if (init?.params?.query?.after === "cur_100") {
        return ok({ items: [page2Match], pagination: { has_more_after: false } });
      }
      return ok({ items: [page1Rule], pagination: { has_more_after: true, after_cursor: "cur_100" } });
    }
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
    return page([]);
  }) as never);

  setup("/automations?q=第一百零一");

  expect(await screen.findByText(automationsText.noMatchingRules)).toBeTruthy();
  const loadMoreBtn = await screen.findByRole("button", { name: /加载更多/ });
  fireEvent.click(loadMoreBtn);
  expect(await screen.findByText("第一百零一条命中")).toBeTruthy();

  cleanup();

  const onceDone = automation({
    id: "tsk_once_done",
    name: "已完成一次性",
    trigger: "once",
    runAt: "2026-12-10T09:00:00Z",
    onceConsumedAt: "2026-12-10T09:00:05Z",
    enabled: false,
    lastRun: { id: "r_once", status: "succeeded", startedAt: "2026-12-10T09:00:00Z" },
  });
  const pausedRule = automation({
    id: "tsk_paused",
    name: "手动停用规则",
    trigger: "cron",
    cron: "0 9 * * *",
    enabled: false,
  });

  vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string> } }) => {
    if (path === "/api/v1/automations") return page([onceDone, pausedRule]);
    if (path === "/api/v1/automations/{automationID}") {
      return ok(init?.params?.path?.automationID === "tsk_paused" ? pausedRule : onceDone);
    }
    if (path === "/api/v1/automations/{automationID}/sessions") return ok({ items: [] });
    if (path === "/api/v1/runs") return page([]);
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
    return page([]);
  }) as never);

  const router2 = setup("/automations?filter=inactive");
  await screen.findByText("手动停用规则");
  const rows = Array.from(document.querySelectorAll<HTMLElement>("[data-automation-row]")).map((el) =>
    el.getAttribute("data-automation-row"),
  );
  expect(rows).toEqual(["tsk_paused", "tsk_once_done"]);

  fireEvent.click(screen.getByText("手动停用规则"));
  await waitFor(() => expect(router2.state.location.pathname).toBe("/automations/tsk_paused"));
  expect(await screen.findByText("1 / 2")).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: "下一条" }));
  await waitFor(() => expect(router2.state.location.pathname).toBe("/automations/tsk_once_done"));
  expect(await screen.findByText("2 / 2")).toBeTruthy();
});

it("uses @container/table breakpoints on the rules table so compact viewports do not overflow", async () => {
  const rule = automation({ id: "tsk_compact", name: "紧凑规则行", trigger: "cron", cron: "0 9 * * *" });
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/automations") return page([rule]);
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
    return page([]);
  }) as never);

  setup("/automations");
  await screen.findByText("紧凑规则行");

  const scroll = document.querySelector<HTMLElement>("[data-automation-main-scroll]")!;
  expect(scroll.className).toContain("@container/table");
  const row = document.querySelector<HTMLElement>('[data-automation-row="tsk_compact"]')!;
  expect(row.className).toContain("@[740px]/table:grid-cols-");
  expect(row.className).not.toContain("lg:grid-cols-");
  const primary = row.querySelector<HTMLElement>("button:not([role='switch'])")!;
  expect(primary.className).toContain("@[740px]/table:col-span-5");
  expect(primary.className).not.toContain("lg:col-span-5");
});

it("M6: differential PUT sends strictly { name } when only name is changed without leaking permissionMode or action", async () => {
  const agentRule = automation({
    id: "tsk_diff_only_name",
    name: "原始名称",
    trigger: "cron",
    cron: "0 9 * * *",
    permissionMode: "standard",
    action: {
      kind: "agent",
      prompt: "保持不变的指令",
      model: "gpt-custom",
      reasoning: "high",
      maxSteps: 12,
    },
  });
  mockApi({ task: agentRule });
  const putCalls: Array<Record<string, unknown>> = [];
  vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
    const body = init?.body ?? {};
    putCalls.push(body);
    return ok({ ...agentRule, ...body });
  }) as never);

  setup("/automations/tsk_diff_only_name");
  const nameInput = (await screen.findByLabelText("规则名称")) as HTMLInputElement;
  fireEvent.change(nameInput, { target: { value: "仅改名称" } });
  fireEvent.click(screen.getByRole("button", { name: /保存/ }));

  await waitFor(() => expect(putCalls).toHaveLength(1));
  expect(putCalls[0]).toEqual({ name: "仅改名称" });
  expect(Object.keys(putCalls[0])).toEqual(["name"]);
});

it("M1: toggling rule A and stepping to rule B before A's PUT resolves never overwrites B's cache and preserves A's updated toggle", async () => {
  const ruleA = automation({ id: "tsk_a", name: "每周一整理客户回访", trigger: "cron", cron: "0 9 * * 1", enabled: true });
  const ruleB = automation({ id: "tsk_b", name: "每小时检查新线索", trigger: "cron", cron: "0 * * * *", enabled: true });
  let ruleACurrent = ruleA;

  vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: { automationID?: string } } }) => {
    if (path === "/api/v1/automations") return page([ruleACurrent, ruleB]);
    if (path === "/api/v1/automations/{automationID}") {
      const id = init?.params?.path?.automationID;
      return ok(id === "tsk_b" ? ruleB : ruleACurrent);
    }
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
    return page([]);
  }) as never);

  let resolveToggleA!: (value: unknown) => void;
  vi.spyOn(client, "PUT").mockImplementation((() =>
    new Promise((resolve) => {
      resolveToggleA = resolve;
    })) as never);

  const router = setup("/automations/tsk_a");
  const nameInputA = (await screen.findByLabelText("规则名称")) as HTMLInputElement;
  expect(nameInputA.value).toBe("每周一整理客户回访");

  fireEvent.click(screen.getByRole("switch"));
  fireEvent.click(screen.getByRole("button", { name: "下一条" }));

  await waitFor(() => expect(router.state.location.pathname).toBe("/automations/tsk_b"));
  await waitFor(() => expect((screen.getByLabelText("规则名称") as HTMLInputElement).value).toBe("每小时检查新线索"));

  ruleACurrent = { ...ruleA, enabled: false };
  await act(async () => {
    resolveToggleA(ok(ruleACurrent));
  });

  await waitFor(() => {
    expect(router.state.location.pathname).toBe("/automations/tsk_b");
    expect((screen.getByLabelText("规则名称") as HTMLInputElement).value).toBe("每小时检查新线索");
  });

  fireEvent.click(screen.getByRole("button", { name: "上一条" }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/automations/tsk_a"));
  await waitFor(() => expect((screen.getByLabelText("规则名称") as HTMLInputElement).value).toBe("每周一整理客户回访"));
  expect(screen.getByRole("switch").getAttribute("aria-checked")).toBe("false");
});

it("Wave1 #1: renders dedicated Filter row with folded 'Direct chats or mentions' badge and removes duplicate mention text from Condition row", async () => {
  const rule = automation({
    id: "tsk_filter_detail",
    name: "客户群退款分诊",
    trigger: "message",
    sessionRules: [{ channelID: "ch_1", sessionIDs: ["grp_1"], self: "exclude" }],
    debounceSeconds: 30,
    messageFilters: [
      { mentionSelf: true, contains: ["退款", "故障"], prefixes: ["/ask "], ignorePrefixes: ["#"] },
      { directOnly: true, contains: ["退款", "故障"], prefixes: ["/ask "], ignorePrefixes: ["#"] },
    ],
  });

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/automations") return page([rule]);
    if (path === "/api/v1/automations/{automationID}") return ok(rule);
    if (path === "/api/v1/channels") return page([{ id: "ch_1", type: "telegram", name: "acme_support_bot", online: true }]);
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
    return page([]);
  }) as never);

  setup("/automations/tsk_filter_detail");
  await screen.findByLabelText("规则名称");

  const filterSummary = document.querySelector("[data-automation-filters-summary]") as HTMLElement;
  expect(filterSummary).toBeTruthy();
  expect(filterSummary.textContent).toContain("私聊或 @我");
  expect(filterSummary.textContent).toContain("退款, 故障");
  expect(filterSummary.textContent).toContain("/ask␣");
  expect(filterSummary.textContent).toContain("#");
  const article = document.querySelector("[data-automation-detail-article]") as HTMLElement;
  expect(article.textContent).not.toContain("仅被 @ 时");
});
