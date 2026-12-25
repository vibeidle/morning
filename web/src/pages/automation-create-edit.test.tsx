// @vitest-environment jsdom
import * as DialogPrimitive from "@radix-ui/react-dialog";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { HeaderLocation, PageHeaderFrame } from "@/components/layout/page";
import { TooltipProvider } from "@/components/ui/menu";
import { ApiError, client, type Automation } from "@/lib/api";
import { automationKeys } from "@/lib/automations";
import { events } from "@/lib/events";
import { chooseLocale } from "@/locales/locale-state";
import AutomationEditPage from "@/pages/automation-edit";
import AutomationNewPage from "@/pages/automation-new";
import { setPromptEditorText } from "@/test/prompt-editor";

vi.hoisted(() => {
  window.scrollTo = (() => {}) as typeof window.scrollTo;
  window.matchMedia = ((query: string) => ({
    matches: true,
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
  Element.prototype.scrollIntoView = (() => {}) as typeof Element.prototype.scrollIntoView;
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

function makeAutomation(overrides: Partial<Automation> = {}): Automation {
  return {
    id: "tsk_w3_1",
    name: "值班巡检",
    botID: "bot_ops",
    trigger: "interval",
    everySeconds: 1800,
    cron: "",
    events: [],
    enabled: false,
    permissionMode: "full_access",
    recentMessages: 0,
    sessionRules: [],
    messageFilters: [],
    senders: { allow: [], deny: [] },
    action: { kind: "agent", prompt: "巡检所有渠道状态并记录异常。" },
    subject: "local_admin",
    scheduleError: "",
    argumentPaths: {},
    createdAt: "2026-12-20T00:00:00Z",
    updatedAt: "2026-12-20T00:00:00Z",
    ...overrides,
  };
}

function renderRuleApp(initialUrl = "/automations/new") {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { id: "u1", username: "admin", admin: true });

  function Shell() {
    const [host, setHost] = useState<HTMLDivElement | null>(null);
    return (
      <DialogPrimitive.Root>
        <div className="flex h-[900px] w-[1440px] flex-col">
          <PageHeaderFrame setHost={setHost} />
          <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
            <HeaderLocation.Provider value={host}>
              <Outlet />
            </HeaderLocation.Provider>
          </div>
        </div>
      </DialogPrimitive.Root>
    );
  }

  const root = createRootRoute({ component: Shell });
  const app = createRoute({ getParentRoute: () => root, id: "app", component: Outlet });
  const automationsRoute = createRoute({ getParentRoute: () => app, path: "/automations", component: () => <div>AutomationsList</div> });
  const automationNewRoute = createRoute({
    getParentRoute: () => app,
    path: "/automations/new",
    validateSearch: (s: Record<string, unknown>) => ({
      botID: typeof s.botID === "string" ? s.botID : undefined,
      template: typeof s.template === "string" ? s.template : undefined,
    }),
    component: AutomationNewPage,
  });
  const automationDetailRoute = createRoute({
    getParentRoute: () => app,
    path: "/automations/$automationID",
    component: () => <div>AutomationDetailView</div>,
  });
  const automationEditRoute = createRoute({
    getParentRoute: () => app,
    path: "/automations/$automationID/edit",
    component: AutomationEditPage,
  });
  const attentionRoute = createRoute({ getParentRoute: () => app, path: "/attention", component: () => <div>Attention</div> });
  const outboxRoute = createRoute({ getParentRoute: () => app, path: "/outbox", component: () => <div>Outbox</div> });
  const botsRoute = createRoute({ getParentRoute: () => app, path: "/bots", component: () => <div>Bots</div> });
  const runsRoute = createRoute({ getParentRoute: () => app, path: "/runs", component: () => <div>Runs</div> });

  const router = createRouter({
    routeTree: root.addChildren([
      app.addChildren([
        automationsRoute,
        automationNewRoute,
        automationDetailRoute,
        automationEditRoute,
        attentionRoute,
        outboxRoute,
        botsRoute,
        runsRoute,
      ]),
    ]),
    history: createMemoryHistory({ initialEntries: [initialUrl] }),
  });

  const view = render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RouterProvider router={router} />
      </TooltipProvider>
    </QueryClientProvider>,
  );

  return { view, router, queryClient };
}

function mockApis(savedTask?: Automation) {
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  return vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
    if (path === "/api/v1/bots") {
      return ok({
        items: [
          { id: "bot_ops", slug: "ops", name: "值班运维", avatar: "amber", enabled: true, soulPath: "/bots/ops/SOUL", automationCount: 1, createdAt: "", updatedAt: "" },
          { id: "bot_cs", slug: "cs", name: "客户支持", avatar: "sky", enabled: true, soulPath: "/bots/cs/SOUL", automationCount: 0, createdAt: "", updatedAt: "" },
        ],
      });
    }
    if (path === "/api/v1/automations") return ok({ items: savedTask ? [savedTask] : [], pagination: {} });
    if (path === "/api/v1/automations/{automationID}") return ok(savedTask ?? makeAutomation());
    if (path === "/api/v1/channels") {
      return ok({ items: [{ id: "ch_fs", name: "飞书", type: "feishu", online: true }], pagination: {} });
    }
    if (path === "/api/v1/models") return ok({ items: [{ info: { id: "fast", name: "Fast" } }] });
    if (path === "/api/v1/skills") return ok({ items: [] });
    if (path === "/api/v1/plugins") return ok({ items: [] });
    return ok({ items: [], pagination: {} });
  }) as never);
}

describe("W3 /automations/new & /automations/$id/edit 4-step guided flow", () => {
  beforeEach(() => {
    chooseLocale("zh-Hans");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("defaults to standard tier, updates allow/block matrix live, renders exactly one full_access warning, submits interval+disabled+botID, and invalidates botKeys", async () => {
    mockApis();
    const postCalls: Array<{ path: string; body?: Record<string, unknown> }> = [];
    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { body?: Record<string, unknown> }) => {
      postCalls.push({ path, body: init?.body });
      return ok(makeAutomation({ id: "tsk_created_1" }));
    }) as never);

    const { router, queryClient } = renderRuleApp("/automations/new?botID=bot_ops");
    const invalidateSpy = vi.spyOn(queryClient, "invalidateQueries");

    await screen.findByRole("heading", { name: "新建规则" });

    await waitFor(() => {
      expect((screen.getByLabelText("归属 Bot") as HTMLSelectElement).value).toBe("bot_ops");
    });

    const standardRadio = screen.getByRole("radio", { name: /标准/ });
    expect(standardRadio.getAttribute("aria-checked")).toBe("true");
    expect(screen.getByText(/读取与分析；写入资料库；起草消息/)).toBeTruthy();
    expect(screen.getByText(/发送消息：转为草稿等你确认/)).toBeTruthy();

    fireEvent.click(screen.getByRole("radio", { name: /只读/ }));
    expect(screen.getByText(/读取消息、资料库与人与群/)).toBeTruthy();
    expect(screen.getByText(/写入资料库与分析工具/)).toBeTruthy();

    fireEvent.click(screen.getByRole("radio", { name: /完全访问/ }));
    const warnings = screen.getAllByText(/风险较高：规则可以不经确认直接对外发送消息/);
    expect(warnings).toHaveLength(1);

    fireEvent.click(screen.getByRole("radio", { name: /间隔/ }));
    expect(screen.queryByText(/时段限制/)).toBeNull();

    fireEvent.change(screen.getByLabelText(/名称/), { target: { value: "半小时巡检" } });
    const promptEditor = await screen.findByLabelText(/Agent 提示词/);
    await setPromptEditorText(promptEditor, "检查各渠道连接状态并记录异常。");
    expect(screen.queryByLabelText(/关联技能|Skills/)).toBeNull();

    const enableCheckbox = screen.getByRole("checkbox", { name: "创建后立即启用" });
    expect(enableCheckbox.getAttribute("aria-checked")).toBe("true");
    expect(enableCheckbox.closest("[data-field]")).toBeNull();
    const enableLabel = enableCheckbox.closest("label");
    expect(enableLabel).not.toBeNull();
    expect(enableLabel?.className).toContain("inline-flex");
    expect(enableLabel?.className).toContain("items-center");
    const formScroll = document.querySelector("[data-automation-main-scroll]") as HTMLElement;
    const outerGrid = formScroll.firstElementChild as HTMLElement;
    expect(outerGrid.className).toContain("box-content");
    expect(outerGrid.className).toContain("max-w-[1224px]");
    expect(outerGrid.className).not.toContain("w-full");
    expect((outerGrid.firstElementChild as HTMLElement).className).toContain("max-w-(--doc-width)");
    fireEvent.click(enableCheckbox);
    expect(enableCheckbox.getAttribute("aria-checked")).toBe("false");

    const summaryPanel = screen.getByLabelText("规则摘要");
    expect(summaryPanel.textContent).toContain("半小时巡检");
    expect(summaryPanel.textContent).toContain("每 30 分钟");
    expect(summaryPanel.textContent).toContain("完全访问");

    fireEvent.click(screen.getByRole("button", { name: /创建规则/ }));

    await waitFor(() => expect(postCalls).toHaveLength(1));
    expect(postCalls[0].path).toBe("/api/v1/automations");
    expect(postCalls[0].body).toMatchObject({
      name: "半小时巡检",
      botID: "bot_ops",
      trigger: "interval",
      everySeconds: 1800,
      enabled: false,
      permissionMode: "full_access",
      action: { kind: "agent", prompt: "检查各渠道连接状态并记录异常。" },
    });
    expect(postCalls[0].body?.action).not.toHaveProperty("skillIDs");
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ["bots"] });
    await waitFor(() => expect(router.state.location.pathname).toBe("/automations/tsk_created_1"));
  });

  it("edit mode prefills all fields, submits ONLY changed fields (preserving unchanged interval/enabled/permissionMode), and attaches 409 dedupKey conflict to the Field inside Advanced", async () => {
    const existing = makeAutomation();
    mockApis(existing);
    const putCalls: Array<{ body?: Record<string, unknown> }> = [];
    let shouldConflict = false;
    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      putCalls.push({ body: init?.body });
      if (shouldConflict) {
        throw new ApiError(409, "An Automation with this dedupKey already exists");
      }
      return ok({ ...existing, ...(init?.body ?? {}) });
    }) as never);

    const { router, queryClient } = renderRuleApp("/automations/tsk_w3_1/edit");
    const invalidateSpy = vi.spyOn(queryClient, "invalidateQueries");

    const nameInput = (await screen.findByLabelText(/名称/)) as HTMLInputElement;
    expect(nameInput.value).toBe("值班巡检");
    expect(screen.queryByRole("checkbox", { name: "创建后立即启用" })).toBeNull();

    fireEvent.change(nameInput, { target: { value: "值班巡检（改名）" } });
    fireEvent.click(screen.getByRole("button", { name: /保存/ }));

    await waitFor(() => expect(putCalls).toHaveLength(1));
    expect(putCalls[0].body).toEqual({ name: "值班巡检（改名）" });
    expect(putCalls[0].body).not.toHaveProperty("everySeconds");
    expect(putCalls[0].body).not.toHaveProperty("enabled");
    expect(putCalls[0].body).not.toHaveProperty("permissionMode");
    expect(putCalls[0].body).not.toHaveProperty("trigger");
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ["bots"] });
    await waitFor(() => expect(router.state.location.pathname).toBe("/automations/tsk_w3_1"));

    cleanup();
    mockApis(existing);
    shouldConflict = true;
    renderRuleApp("/automations/tsk_w3_1/edit");
    await screen.findByLabelText(/名称/);

    const advSummary = screen.getByText("高级设置");
    const details = advSummary.closest("details")!;
    fireEvent.click(advSummary);
    fireEvent.change(screen.getByLabelText(/去重键/), { target: { value: "dup-key-1" } });
    fireEvent.click(advSummary);
    expect(details.open).toBe(false);

    fireEvent.click(screen.getByRole("button", { name: /保存/ }));
    expect(await screen.findByText(/该去重键（dedupKey）已被其他规则使用/)).toBeTruthy();
    await waitFor(() => expect(details.open).toBe(true));
    await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText(/去重键/)));
  });

  it("guards dirty leave on /automations/new, switches triggers clearing old fields, and renders cleanly in English", async () => {
    mockApis();
    const { router } = renderRuleApp("/automations/new");
    await screen.findByRole("heading", { name: "新建规则" });

    fireEvent.change(screen.getByLabelText(/名称/), { target: { value: "未保存规则" } });
    void router.navigate({ to: "/outbox" });
    const dialog = await screen.findByRole("alertdialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "取消" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect((screen.getByLabelText(/名称/) as HTMLInputElement).value).toBe("未保存规则");

    cleanup();
    chooseLocale("en");
    mockApis();
    const enView = renderRuleApp("/automations/new");
    await screen.findByRole("heading", { name: "New rule" });
    expect(enView.view.container.textContent).not.toMatch(/[\u4e00-\u9fff]/);
    expect(enView.view.container.textContent).not.toMatch(/\b(left|right|above|below)\b/i);
    expect(screen.getByLabelText("Rule summary").textContent).toContain("Trial");
    fireEvent.click(screen.getByRole("radio", { name: /Cron schedule/i }));
    expect(screen.getByLabelText("Rule summary").textContent).toContain("Run now");
    expect(screen.getByLabelText("Rule summary").textContent).not.toContain("Trial");
    fireEvent.click(screen.getByRole("radio", { name: /Manual/i }));
    expect(screen.getByLabelText("Rule summary").textContent).toContain("Run now");
    expect(enView.view.container.textContent).not.toContain("Trial");
  });

  it("M16: fills all 6 trigger types and clears prior trigger fields across switches on create and edit", async () => {
    const postCalls: Array<{ body?: Record<string, unknown> }> = [];
    mockApis();
    vi.spyOn(client, "POST").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      postCalls.push({ body: init?.body });
      return ok(makeAutomation({ id: "tsk_six_way" }));
    }) as never);

    renderRuleApp("/automations/new");
    await screen.findByRole("heading", { name: "新建规则" });
    fireEvent.change(screen.getByLabelText(/名称/), { target: { value: "六向切换验证" } });
    await setPromptEditorText(await screen.findByLabelText(/Agent 提示词/), "核对清理结果");

    fireEvent.click(screen.getByRole("button", { name: "添加账号" }));
    const sixWaySelect = (await screen.findByLabelText("账号")) as HTMLSelectElement;
    await screen.findByRole("option", { name: /飞书/ });
    fireEvent.change(sixWaySelect, { target: { value: "ch_fs" } });
    expect(sixWaySelect.value).toBe("ch_fs");
    fireEvent.change(screen.getByLabelText(/防抖等待/), { target: { value: "15" } });

    fireEvent.click(screen.getByRole("radio", { name: /定时 Cron/ }));
    fireEvent.change(screen.getByLabelText(/时间规则/), { target: { value: "15 10 * * 1-5" } });

    fireEvent.click(screen.getByRole("radio", { name: /间隔/ }));
    fireEvent.change(screen.getByRole("spinbutton", { name: /运行间隔/ }), { target: { value: "20" } });

    fireEvent.click(screen.getByRole("radio", { name: /一次性/ }));
    fireEvent.change(screen.getByLabelText(/运行时间/), { target: { value: "2099-08-01T10:00" } });

    fireEvent.click(screen.getByRole("radio", { name: /通道事件/ }));
    const eventInput = screen.getByLabelText(/事件名称/);
    fireEvent.change(eventInput, { target: { value: "channel.offline" } });
    fireEvent.keyDown(eventInput, { key: "Enter" });

    fireEvent.click(screen.getByRole("radio", { name: /手动/ }));
    fireEvent.click(screen.getByRole("button", { name: /创建规则/ }));

    await waitFor(() => expect(postCalls).toHaveLength(1));
    expect(postCalls[0].body).toMatchObject({
      name: "六向切换验证",
      trigger: "manual",
      sessionRules: [],
    });
    expect(postCalls[0].body).not.toHaveProperty("at");
    expect(postCalls[0].body).not.toHaveProperty("cron");
    expect(postCalls[0].body).not.toHaveProperty("everySeconds");
    expect(postCalls[0].body).not.toHaveProperty("events");
    expect(postCalls[0].body).not.toHaveProperty("messageFilters");
    expect(postCalls[0].body).not.toHaveProperty("debounceSeconds");

    cleanup();
    const onceTask = makeAutomation({
      id: "tsk_once_to_cron",
      trigger: "once",
      at: "2099-05-01T10:00:00Z",
      everySeconds: 0,
    });
    mockApis(onceTask);
    const putCalls: Array<{ body?: Record<string, unknown> }> = [];
    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      putCalls.push({ body: init?.body });
      return ok({ ...onceTask, ...(init?.body ?? {}) });
    }) as never);

    renderRuleApp("/automations/tsk_once_to_cron/edit");
    await screen.findByLabelText(/名称/);
    fireEvent.click(screen.getByRole("radio", { name: /定时 Cron/ }));
    fireEvent.change(screen.getByLabelText(/时间规则/), { target: { value: "0 8 * * *" } });
    fireEvent.click(screen.getByRole("button", { name: /保存/ }));

    await waitFor(() => expect(putCalls).toHaveLength(1));
    expect(putCalls[0].body).toEqual({
      trigger: "cron",
      at: "0001-01-01T00:00:00Z",
      cron: "0 8 * * *",
    });
    expect(putCalls[0].body).not.toHaveProperty("everySeconds");
  });

  it("M1/M2: pins edit diff baseline across same-ID detail refetch and blocks empty PUT when unchanged or reverted", async () => {
    let remoteTask = makeAutomation({
      id: "tsk_m1",
      name: "原巡检",
      enabled: true,
      permissionMode: "full_access",
      trigger: "interval",
      everySeconds: 1800,
    });
    let detailFetches = 0;
    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/automations") return ok({ items: [remoteTask], pagination: {} });
      if (path === "/api/v1/automations/{automationID}") {
        detailFetches += 1;
        return ok(remoteTask);
      }
      if (path === "/api/v1/skills") return ok({ items: [] });
      if (path === "/api/v1/models") return ok({ providers: [] });
      return ok({ items: [] });
    }) as never);

    const putCalls: Array<{ body?: Record<string, unknown> }> = [];
    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      putCalls.push({ body: init?.body });
      return ok({ ...remoteTask, ...(init?.body ?? {}) });
    }) as never);

    const { queryClient } = renderRuleApp("/automations/tsk_m1/edit");
    const nameInput = (await screen.findByLabelText(/名称/)) as HTMLInputElement;
    const saveBtn = screen.getByRole("button", { name: /保存/ }) as HTMLButtonElement;
    expect(detailFetches).toBe(1);
    expect(saveBtn.disabled).toBe(true);

    fireEvent.change(nameInput, { target: { value: "临时修改" } });
    expect(saveBtn.disabled).toBe(false);
    fireEvent.change(nameInput, { target: { value: "原巡检" } });
    expect(saveBtn.disabled).toBe(true);
    fireEvent.click(saveBtn);
    expect(putCalls).toHaveLength(0);

    remoteTask = {
      ...remoteTask,
      enabled: false,
      permissionMode: "standard",
      everySeconds: 3600,
    };
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: automationKeys.detail("tsk_m1") });
    });
    expect(detailFetches).toBe(2);
    expect(queryClient.getQueryData<Automation>(automationKeys.detail("tsk_m1"))).toMatchObject({
      enabled: false,
      permissionMode: "standard",
      everySeconds: 3600,
    });

    fireEvent.change(nameInput, { target: { value: "renamed" } });
    fireEvent.click(saveBtn);

    await waitFor(() => expect(putCalls).toHaveLength(1));
    expect(putCalls[0].body).toEqual({ name: "renamed" });
  });

  it("M4/M8/M16: clears hidden sessions on scenario switch, defaults mentionSelf=true when switching into message, omits unused fields on edit trigger switch, matches preview guidance to real detail buttons, preserves once/cron on rename, and guards edit dirty leave", async () => {
    const postCalls: Array<{ body?: Record<string, unknown> }> = [];
    mockApis();
    vi.spyOn(client, "POST").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      postCalls.push({ body: init?.body });
      return ok(makeAutomation({ id: "tsk_m4_new" }));
    }) as never);

    renderRuleApp("/automations/new");
    await screen.findByRole("heading", { name: "新建规则" });

    expect(screen.getByLabelText("规则摘要").textContent).toContain("试跑");
    fireEvent.click(screen.getByRole("radio", { name: /手动/ }));
    expect(screen.getByLabelText("规则摘要").textContent).toContain("立即运行");
    expect(screen.getByLabelText("规则摘要").textContent).not.toContain("试跑");
    expect(document.body.textContent).not.toContain("试跑");

    fireEvent.click(screen.getByRole("radio", { name: /收到消息/ }));
    fireEvent.click(screen.getByRole("button", { name: "添加账号" }));
    const chSelect = (await screen.findByLabelText("账号")) as HTMLSelectElement;
    await screen.findByRole("option", { name: /飞书/ });
    fireEvent.change(chSelect, { target: { value: "ch_fs" } });
    expect(chSelect.value).toBe("ch_fs");

    fireEvent.click(screen.getByRole("button", { name: /定时汇总/ }));
    const confirmDialog = await screen.findByRole("alertdialog", { name: "从常见场景开始" });
    fireEvent.click(within(confirmDialog).getByRole("button", { name: "替换草稿" }));
    expect(screen.getByLabelText("规则摘要").textContent).toContain("立即运行");

    fireEvent.click(screen.getByRole("button", { name: /创建规则/ }));
    await waitFor(() => expect(postCalls).toHaveLength(1));
    expect(postCalls[0].body?.trigger).toBe("cron");
    expect(postCalls[0].body?.sessionRules).toEqual([]);
    expect(postCalls[0].body).not.toHaveProperty("debounceSeconds");

    cleanup();
    const intervalRule = makeAutomation({
      id: "tsk_int_to_msg",
      trigger: "interval",
      everySeconds: 1800,
      messageFilters: [],
    });
    mockApis(intervalRule);
    const putCalls: Array<{ body?: Record<string, unknown> }> = [];
    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      putCalls.push({ body: init?.body });
      return ok({ ...intervalRule, ...(init?.body ?? {}) });
    }) as never);

    const editView = renderRuleApp("/automations/tsk_int_to_msg/edit");
    await screen.findByLabelText(/名称/);
    fireEvent.click(screen.getByRole("radio", { name: /收到消息/ }));
    expect(screen.getByRole("radio", { name: "仅被 @ 时" }).getAttribute("aria-checked")).toBe("true");

    void editView.router.navigate({ to: "/automations" });
    const leaveDlg = await screen.findByRole("alertdialog");
    fireEvent.click(within(leaveDlg).getByRole("button", { name: "取消" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());

    fireEvent.click(screen.getByRole("radio", { name: /手动/ }));
    fireEvent.click(screen.getByRole("button", { name: /保存/ }));
    await waitFor(() => expect(putCalls).toHaveLength(1));
    expect(putCalls[0].body).toEqual({ trigger: "manual", everySeconds: 0 });
    expect(putCalls[0].body).not.toHaveProperty("at");
    expect(putCalls[0].body).not.toHaveProperty("cron");

    cleanup();
    const onceRule = makeAutomation({
      id: "tsk_once_rename",
      trigger: "once",
      at: "2099-05-01T10:00:00Z",
      everySeconds: 0,
    });
    mockApis(onceRule);
    const oncePuts: Array<{ body?: Record<string, unknown> }> = [];
    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      oncePuts.push({ body: init?.body });
      return ok({ ...onceRule, ...(init?.body ?? {}) });
    }) as never);
    renderRuleApp("/automations/tsk_once_rename/edit");
    fireEvent.change(await screen.findByLabelText(/名称/), { target: { value: "一次性改名" } });
    fireEvent.click(screen.getByRole("button", { name: /保存/ }));
    await waitFor(() => expect(oncePuts).toHaveLength(1));
    expect(oncePuts[0].body).toEqual({ name: "一次性改名" });

    cleanup();
    const cronRule = makeAutomation({
      id: "tsk_cron_rename",
      trigger: "cron",
      cron: "30 18 * * 1-5",
      everySeconds: 0,
    });
    mockApis(cronRule);
    const cronPuts: Array<{ body?: Record<string, unknown> }> = [];
    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      cronPuts.push({ body: init?.body });
      return ok({ ...cronRule, ...(init?.body ?? {}) });
    }) as never);
    renderRuleApp("/automations/tsk_cron_rename/edit");
    fireEvent.change(await screen.findByLabelText(/名称/), { target: { value: "定时改名" } });
    fireEvent.click(screen.getByRole("button", { name: /保存/ }));
    await waitFor(() => expect(cronPuts).toHaveLength(1));
    expect(cronPuts[0].body).toEqual({ name: "定时改名" });
  });
});
