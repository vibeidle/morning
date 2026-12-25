// @vitest-environment jsdom
import * as DialogPrimitive from "@radix-ui/react-dialog";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { toast } from "sonner";
import { HeaderLocation, PageHeaderFrame } from "@/components/layout/page";
import { TooltipProvider } from "@/components/ui/menu";
import { ApiError, client, type OutboxTask } from "@/lib/api";
import { botAvatarTone } from "@/lib/bots";
import { events } from "@/lib/events";
import { chooseLocale } from "@/locales/locale-state";
import OutboxDetailPage from "@/pages/outbox-detail";
import OutboxNewPage from "@/pages/outbox-new";
import OutboxPage from "@/pages/outbox";
import { isValidElement, StrictMode, useState } from "react";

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
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

function toastTexts(spy: { mock: { calls: unknown[][] } }): string[] {
  return spy.mock.calls.map(([arg]) =>
    typeof arg === "string"
      ? arg
      : isValidElement<{ describe?: () => string }>(arg) && typeof arg.props.describe === "function"
        ? arg.props.describe()
        : String(arg),
  );
}

function makeTask(overrides: Partial<OutboxTask> & { id: string }): OutboxTask {
  return {
    name: overrides.name ?? `任务 ${overrides.id}`,
    status: overrides.status ?? "draft",
    requested: overrides.requested ?? "draft",
    holdReason: overrides.holdReason,
    authorKind: overrides.authorKind ?? "run",
    botID: overrides.botID ?? "bot_1",
    botName: overrides.botName ?? "客户成功助手",
    revision: overrides.revision ?? 1,
    totalCount: overrides.totalCount ?? 1,
    doneCount: overrides.doneCount ?? 0,
    failedCount: overrides.failedCount ?? 0,
    canceledCount: overrides.canceledCount ?? 0,
    contentPreview: overrides.contentPreview ?? "你好，这是预览内容",
    createdAt: overrides.createdAt ?? "2026-12-20T06:00:00Z",
    updatedAt: overrides.updatedAt ?? "2026-12-20T06:05:00Z",
    targets: overrides.targets ?? [
      {
        position: 0,
        channelID: "ch_fs",
        channelName: "飞书",
        channelType: "feishu",
        channelOnline: true,
        sessionID: "sess_1",
        sessionName: "华东客户群",
        status: overrides.status === "done" ? "done" : overrides.status === "failed" ? "failed" : "pending",
      },
    ],
    candidates: overrides.candidates ?? [
      {
        position: 0,
        authorKind: "run",
        candidateDigest: `dig_${overrides.id}_0`,
        editVersion: 1,
        contents: [{ type: "text", content: `正文 ${overrides.id}` }],
      },
    ],
    ...overrides,
  };
}

function renderOutboxApp(initialUrl = "/outbox", options?: { strictMode?: boolean }) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { kind: "admin", admin: true });

  function Shell() {
    const [host, setHost] = useState<HTMLDivElement | null>(null);
    return (
      <DialogPrimitive.Root>
        <div className="flex h-[900px] w-[1440px] flex-col">
          <PageHeaderFrame setHost={setHost} />
          <div className="min-h-0 flex-1 overflow-hidden">
            <HeaderLocation.Provider value={host}>
              <Outlet />
            </HeaderLocation.Provider>
          </div>
        </div>
      </DialogPrimitive.Root>
    );
  }

  const rootRoute = createRootRoute({ component: Shell });
  const appRoute = createRoute({ getParentRoute: () => rootRoute, id: "app", component: Outlet });
  const attentionRoute = createRoute({ getParentRoute: () => appRoute, path: "/attention", component: () => <div>Attention</div> });
  const botsRoute = createRoute({ getParentRoute: () => appRoute, path: "/bots", component: () => <div>Bots</div> });
  const automationsRoute = createRoute({ getParentRoute: () => appRoute, path: "/automations", component: () => <div>Automations</div> });
  const runsRoute = createRoute({ getParentRoute: () => appRoute, path: "/runs", component: () => <div>Runs</div> });
  const runDetailRoute = createRoute({ getParentRoute: () => appRoute, path: "/runs/$runID", component: () => <div>RunDetail</div> });
  const outboxRoute = createRoute({
    getParentRoute: () => appRoute,
    path: "/outbox",
    validateSearch: (s: Record<string, unknown>) => ({
      status: typeof s.status === "string" ? s.status : undefined,
      channelID: typeof s.channelID === "string" ? s.channelID : undefined,
      botID: typeof s.botID === "string" ? s.botID : undefined,
      authorKind: typeof s.authorKind === "string" ? s.authorKind : undefined,
      requested: s.requested === "send" || s.requested === "draft" ? s.requested : undefined,
      q: typeof s.q === "string" ? s.q : undefined,
    }),
    component: OutboxPage,
  });
  const outboxNewRoute = createRoute({
    getParentRoute: () => appRoute,
    path: "/outbox/new",
    validateSearch: (s: Record<string, unknown>) => ({
      channelID: typeof s.channelID === "string" ? s.channelID : undefined,
      sessionID: typeof s.sessionID === "string" ? s.sessionID : undefined,
    }),
    component: OutboxNewPage,
  });
  const outboxDetailRoute = createRoute({
    getParentRoute: () => appRoute,
    path: "/outbox/$outboxID",
    validateSearch: (s: Record<string, unknown>) => ({
      status: typeof s.status === "string" ? s.status : undefined,
      channelID: typeof s.channelID === "string" ? s.channelID : undefined,
      botID: typeof s.botID === "string" ? s.botID : undefined,
      authorKind: typeof s.authorKind === "string" ? s.authorKind : undefined,
      requested: s.requested === "send" || s.requested === "draft" ? s.requested : undefined,
      q: typeof s.q === "string" ? s.q : undefined,
    }),
    component: OutboxDetailPage,
  });

  const router = createRouter({
    routeTree: rootRoute.addChildren([
      appRoute.addChildren([
        attentionRoute,
        outboxRoute,
        outboxNewRoute,
        outboxDetailRoute,
        botsRoute,
        automationsRoute,
        runsRoute,
        runDetailRoute,
      ]),
    ]),
    history: createMemoryHistory({ initialEntries: [initialUrl] }),
  });

  const tree = (
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RouterProvider router={router} />
      </TooltipProvider>
    </QueryClientProvider>
  );
  const view = render(options?.strictMode ? <StrictMode>{tree}</StrictMode> : tree);

  return { view, router, queryClient };
}

describe("Outbox workbench v2 (SPEC §4.2, §5.3, §5.4, §5.5.1, §5.5.2)", () => {
  beforeEach(() => {
    chooseLocale("zh-Hans");
    sessionStorage.clear();
    localStorage.clear();
    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("anti-starvation: 500 done + 2 draft + 1 failed queries groups independently, uses limit=1 when collapsed, and hides done rows on first screen", async () => {
    const draft1 = makeTask({ id: "ob_d1", name: "续费报价草稿 1", status: "draft", holdReason: "policy_draft" });
    const draft2 = makeTask({ id: "ob_d2", name: "续费报价草稿 2", status: "draft", holdReason: "approval_required" });
    const fail1 = makeTask({ id: "ob_f1", name: "停机通知", status: "failed", failedCount: 1 });
    const done1 = makeTask({ id: "ob_done1", name: "历史已发送 500", status: "done", doneCount: 1 });

    const outboxCalls: Array<Record<string, unknown>> = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 2, outbox: 2, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [{ id: "bot_1", slug: "cs", name: "客户成功助手", enabled: true, soulPath: "/bots/cs/SOUL", createdAt: "", updatedAt: "" }] });
      if (path === "/api/v1/channels") return ok({ items: [{ id: "ch_fs", type: "feishu", name: "飞书", online: true }], pagination: {} });
      if (path === "/api/v1/outbox") {
        const q = init?.params?.query ?? {};
        outboxCalls.push(q);
        if (q.status === "draft") return ok({ items: [draft2, draft1], total: 2, pagination: {} });
        if (q.status === "failed,partial") return ok({ items: [fail1], total: 1, pagination: {} });
        if (q.status === "scheduled,pending,running") return ok({ items: [], total: 0, pagination: {} });
        if (q.status === "done") return ok({ items: q.limit === 1 ? [done1] : [done1], total: 500, pagination: { has_more_before: true, before_cursor: "cur_done" } });
        if (q.status === "canceled") return ok({ items: [], total: 0, pagination: {} });
      }
      return ok({ items: [], total: 0, pagination: {} });
    }) as never);

    renderOutboxApp("/outbox");

    expect(await screen.findByText("续费报价草稿 1")).toBeTruthy();
    expect(screen.getByText("续费报价草稿 2")).toBeTruthy();
    expect(screen.getByText("停机通知")).toBeTruthy();

    const doneBar = await screen.findByRole("button", { name: /已发送.*500 条，点击展开/ });
    expect(doneBar.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByText("历史已发送 500")).toBeNull();

    const doneCountCall = outboxCalls.find((c) => c.status === "done");
    expect(doneCountCall?.limit).toBe(1);

    fireEvent.click(doneBar);
    expect(await screen.findByText("历史已发送 500")).toBeTruthy();
    expect(doneBar.getAttribute("aria-expanded")).toBe("true");
    const doneRow = document.querySelector<HTMLElement>('[data-outbox-row="ob_done1"]')!;
    expect(within(doneRow).queryByText("已发送")).toBeNull();
    expect(outboxCalls.some((c) => c.status === "done" && c.limit === 50 && c.before === "END")).toBe(true);
  });

  it("auto-expands collapsed groups when selecting 已发送 in rail or entering search query q, and supports Bot vs Me sender filters", async () => {
    const done1 = makeTask({ id: "ob_done1", name: "周报已发", status: "done", doneCount: 1, authorKind: "principal", botID: "", botName: "" });
    const outboxCalls: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [{ id: "bot_1", slug: "cs", name: "客户成功助手", enabled: true, soulPath: "/bots/cs/SOUL", createdAt: "", updatedAt: "" }] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") {
        const q = init?.params?.query ?? {};
        outboxCalls.push(q);
        if (q.status === "done") return ok({ items: [done1], total: 1, pagination: {} });
        return ok({ items: [], total: 0, pagination: {} });
      }
      return ok({ items: [], total: 0, pagination: {} });
    }) as never);

    renderOutboxApp("/outbox");
    await screen.findByRole("button", { name: /已发送.*1 条，点击展开/ });
    expect(screen.queryByText("周报已发")).toBeNull();

    const rail = document.querySelector<HTMLElement>("[data-automation-filters]")!;
    fireEvent.click(within(rail).getByRole("button", { name: /已发送/ }));
    expect(await screen.findByText("周报已发")).toBeTruthy();

    fireEvent.click(within(rail).getByRole("button", { name: /全部/ }));
    await waitFor(() => expect(screen.queryByText("周报已发")).toBeNull());

    const searchInput = screen.getByPlaceholderText("搜索主题、说明或 Bot");
    fireEvent.change(searchInput, { target: { value: "周报" } });
    expect(await screen.findByText("周报已发")).toBeTruthy();

    fireEvent.click(within(rail).getByRole("button", { name: /我（手动发信）/ }));
    await waitFor(() => {
      expect(outboxCalls.some((c) => c.authorKind === "principal" && !c.botID)).toBe(true);
    });

    fireEvent.click(within(rail).getByRole("button", { name: /客户成功助手/ }));
    await waitFor(() => {
      expect(outboxCalls.some((c) => c.botID === "bot_1" && !c.authorKind)).toBe(true);
    });
  });

  it("detail page: renders 3-row envelope, unique original-message capsule (no fabricated count, context?before=4&after=0, offline fallback), approve auto-advance with NO undo", async () => {
    const draft1 = makeTask({
      id: "ob_d1",
      name: "客户续费报价",
      status: "draft",
      holdReason: "policy_draft",
      trigger: { channelID: "ch_fs", sessionID: "sess_1", messageID: "msg_target" },
      triggerSnapshot: { senderName: "张总", preview: "明年报价什么时候出？", time: "2026-12-20T06:03:00Z" },
      candidates: [
        { position: 0, authorKind: "run", candidateDigest: "dig_0", editVersion: 1, contents: [{ type: "text", content: "报价方案一" }] },
      ],
    });
    const draft2 = makeTask({ id: "ob_d2", name: "第二条草稿", status: "draft", holdReason: "approval_required" });

    let contextFailOnce = true;
    const contextCalls: Array<{ before?: number; after?: number }> = [];
    const approveCalls: Array<Record<string, unknown>> = [];
    const toastSuccess = vi.spyOn(toast, "success");

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string>; query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 2, outbox: 2, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") {
        if (init?.params?.query?.status === "draft") {
          return ok({ items: [draft2, draft1], total: 2, pagination: {} });
        }
        return ok({ items: [], total: 0, pagination: {} });
      }
      if (path === "/api/v1/outbox/{outboxID}") {
        return ok(init?.params?.path?.outboxID === "ob_d2" ? draft2 : draft1);
      }
      if (path === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context") {
        contextCalls.push({
          before: init?.params?.query?.before as number | undefined,
          after: init?.params?.query?.after as number | undefined,
        });
        if (contextFailOnce) {
          contextFailOnce = false;
          throw new ApiError(503, "channel_offline", "渠道离线");
        }
        return ok({
          items: [
            { id: "m1", senderName: "李娜", content: "预算月底锁", time: "2026-12-20T05:58:00Z", type: "text", channelID: "ch_fs", sessionID: "sess_1" },
            { id: "m2", senderName: "周峰", content: "今天出报价", time: "2026-12-20T06:00:00Z", type: "text", channelID: "ch_fs", sessionID: "sess_1" },
            { id: "msg_target", senderName: "张总", content: "明年报价什么时候出？", time: "2026-12-20T06:03:00Z", type: "text", channelID: "ch_fs", sessionID: "sess_1" },
          ],
          target: { id: "msg_target", senderName: "张总", content: "明年报价什么时候出？", time: "2026-12-20T06:03:00Z", type: "text", channelID: "ch_fs", sessionID: "sess_1" },
        });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { body?: Record<string, unknown> }) => {
      if (path === "/api/v1/outbox/{outboxID}/approve") {
        approveCalls.push(init?.body ?? {});
        return ok({ ...draft1, status: "pending" });
      }
      return ok({});
    }) as never);

    const { router } = renderOutboxApp("/outbox/ob_d1");

    expect(await screen.findByText("规则为标准权限，发送前需要你确认")).toBeTruthy();
    expect(document.querySelector("[data-outbox-candidate-switcher]")).toBeNull();
    expect(document.querySelector("[data-open-evidence-peek]")).toBeNull();
    expect(await screen.findByText("1 / 2")).toBeTruthy();
    expect(screen.getByRole("button", { name: /待确认/ }).textContent).toContain("2");

    const capsule = screen.getByRole("button", { name: /查看原消息 · 张总/ });
    expect(capsule.textContent).not.toMatch(/上文/);
    expect(capsule.getAttribute("aria-expanded")).toBe("false");

    fireEvent.click(capsule);
    expect(await screen.findByText("明年报价什么时候出？")).toBeTruthy();
    expect(contextCalls[0]).toEqual({ before: 4, after: 0 });
    const retryBtn = screen.getByRole("button", { name: /重试/ });

    fireEvent.click(retryBtn);
    expect(await screen.findByText(/收起原消息 · 上文 2 条/)).toBeTruthy();
    expect(screen.getByText("被回复的消息")).toBeTruthy();
    expect(screen.getByText("预算月底锁")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /确认发送/ }));
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/outbox/ob_d2");
    });
    expect(approveCalls[0]).toMatchObject({
      expectedRevision: 1,
      candidateIndex: 0,
      candidateDigest: "dig_0",
      excludedTargetIDs: [],
    });
    expect(typeof approveCalls[0].requestID).toBe("string");
    expect(toastTexts(toastSuccess)).toContain("已提交 · 排队中");
    expect(screen.queryByRole("button", { name: /撤销/ })).toBeNull();
  });

  it("detail page: candidate CAS edit + 409 conflict preserves local text, disables approve, and NEVER auto-advances", async () => {
    const draft1 = makeTask({
      id: "ob_d1",
      status: "draft",
      candidates: [
        { position: 0, authorKind: "run", candidateDigest: "dig_0", editVersion: 1, contents: [{ type: "text", content: "初始文案" }] },
      ],
    });
    const draft2 = makeTask({ id: "ob_d2", status: "draft" });

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 2, outbox: 2, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") {
        if (init?.params?.query?.status === "draft") return ok({ items: [draft2, draft1], total: 2, pagination: {} });
        return ok({ items: [], total: 0, pagination: {} });
      }
      if (path === "/api/v1/outbox/{outboxID}") return ok(draft1);
      return ok({ items: [], pagination: {} });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/outbox/{outboxID}/candidates") {
        return ok({
          position: 1,
          authorKind: "principal",
          candidateDigest: "dig_1",
          editVersion: 1,
          contents: [{ type: "text", content: "初始文案" }],
        });
      }
      return ok({});
    }) as never);

    vi.spyOn(client, "PUT").mockImplementation((async () => {
      throw new ApiError(409, "conflict", "candidate digest mismatch");
    }) as never);

    const { router } = renderOutboxApp("/outbox/ob_d1");

    const editBtn = await screen.findByRole("button", { name: "编辑消息" });
    fireEvent.click(editBtn);

    const textarea = await screen.findByDisplayValue("初始文案");
    fireEvent.change(textarea, { target: { value: "我的本地修改" } });

    const doneBtn = screen.getByRole("button", { name: "完成" });
    await act(async () => {
      fireEvent.click(doneBtn);
    });

    expect(await screen.findByText(/内容已被更新/)).toBeTruthy();
    expect((screen.getByDisplayValue("我的本地修改") as HTMLTextAreaElement).value).toBe("我的本地修改");
    expect((screen.getByRole("button", { name: /确认发送/ }) as HTMLButtonElement).disabled).toBe(true);
    expect(router.state.location.pathname).toBe("/outbox/ob_d1");
  });

  it("detail page: failed task exposes 重试失败目标 (no per-target retry), outcomeUnknown exposes resolve panel, and out-of-list deep link hides stepper", async () => {
    const failedTask = makeTask({
      id: "ob_fail_deep",
      name: "停机通知",
      status: "partial",
      totalCount: 2,
      doneCount: 1,
      failedCount: 1,
      targets: [
        { position: 0, channelID: "ch_fs", channelName: "飞书", sessionID: "s1", sessionName: "研发群", status: "done", messageIDs: ["m1"] },
        { position: 1, channelID: "ch_dc", channelName: "Discord", sessionID: "s2", sessionName: "代理商群", status: "failed", error: "channel_offline" },
      ],
    });
    const retrySpy = vi.fn().mockResolvedValue(ok({}));

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") return ok({ items: [], total: 0, pagination: {} });
      if (path === "/api/v1/outbox/{outboxID}") return ok(failedTask);
      return ok({ items: [], pagination: {} });
    }) as never);
    vi.spyOn(client, "POST").mockImplementation(retrySpy as never);

    renderOutboxApp("/outbox/ob_fail_deep");

    expect(await screen.findByText("已不在当前列表中")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "上一条" })).toBeNull();

    const retryHeaderBtn = screen.getByRole("button", { name: /重试失败目标/ });
    const deliverySection = screen.getByRole("region", { name: "送达明细" });
    expect(within(deliverySection).queryByRole("button", { name: /重试/ })).toBeNull();

    fireEvent.click(retryHeaderBtn);
    fireEvent.click(screen.getByRole("button", { name: "确认重试" }));
    await waitFor(() => {
      expect(retrySpy).toHaveBeenCalledWith(
        "/api/v1/outbox/{outboxID}/retry",
        expect.objectContaining({ params: { path: { outboxID: "ob_fail_deep" } } }),
      );
    });
  });

  it("detail page: discard shows canceled-group toast (no undo) and returns to list when group becomes empty", async () => {
    const onlyDraft = makeTask({ id: "ob_only", name: "唯一草稿", status: "draft", revision: 3 });
    const toastSuccess = vi.spyOn(toast, "success");
    const cancelSpy = vi.fn().mockResolvedValue(ok({ ...onlyDraft, status: "canceled" }));

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 1, outbox: 1, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") {
        if (init?.params?.query?.status === "draft") return ok({ items: [onlyDraft], total: 1, pagination: {} });
        return ok({ items: [], total: 0, pagination: {} });
      }
      if (path === "/api/v1/outbox/{outboxID}") return ok(onlyDraft);
      return ok({ items: [], pagination: {} });
    }) as never);
    vi.spyOn(client, "POST").mockImplementation(cancelSpy as never);

    const { router } = renderOutboxApp("/outbox/ob_only");
    expect(await screen.findByText("1 / 1")).toBeTruthy();

    const discardBtn = screen.getByRole("button", { name: "舍弃" });
    expect(discardBtn.textContent).not.toContain("⌫");
    fireEvent.keyDown(window, { key: "Backspace" });
    expect(screen.queryByRole("alertdialog")).toBeNull();

    fireEvent.click(discardBtn);
    fireEvent.click(screen.getByRole("button", { name: "确认舍弃" }));
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/outbox");
    });
    expect(cancelSpy).toHaveBeenCalledWith(
      "/api/v1/outbox/{outboxID}/discard",
      expect.objectContaining({
        params: { path: { outboxID: "ob_only" } },
      }),
    );
    expect(toastTexts(toastSuccess)).toContain("已舍弃，可在「已取消」中查看");
    expect(screen.queryByRole("button", { name: /撤销/ })).toBeNull();
  });

  it("M2: isolates OutboxDetailController per outboxID so a late POST from task A never contaminates task B", async () => {
    const taskA = makeTask({
      id: "ob_a",
      name: "草稿 A",
      status: "draft",
      candidates: [
        { position: 0, authorKind: "run", candidateDigest: "dig_a_0", editVersion: 1, contents: [{ type: "text", content: "A 的原始正文" }] },
      ],
    });
    const taskB = makeTask({
      id: "ob_b",
      name: "草稿 B",
      status: "draft",
      candidates: [
        { position: 0, authorKind: "run", candidateDigest: "dig_b_0", editVersion: 1, contents: [{ type: "text", content: "B 的原始正文" }] },
      ],
    });

    let releaseTaskAPost!: () => void;
    const taskAPostBarrier = new Promise<void>((resolve) => {
      releaseTaskAPost = resolve;
    });
    const putCalls: Array<{ path: string; outboxID?: string; body?: Record<string, unknown> }> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string>; query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 2, outbox: 2, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") {
        if (init?.params?.query?.status === "draft") return ok({ items: [taskB, taskA], total: 2, pagination: {} });
        return ok({ items: [], total: 0, pagination: {} });
      }
      if (path === "/api/v1/outbox/{outboxID}") {
        return ok(init?.params?.path?.outboxID === "ob_b" ? taskB : taskA);
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string> } }) => {
      if (path === "/api/v1/outbox/{outboxID}/candidates" && init?.params?.path?.outboxID === "ob_a") {
        await taskAPostBarrier;
        return ok({
          position: 1,
          authorKind: "principal",
          candidateDigest: "dig_a_working",
          editVersion: 1,
          contents: [{ type: "text", content: "A 的工作稿" }],
        });
      }
      if (path === "/api/v1/outbox/{outboxID}/candidates" && init?.params?.path?.outboxID === "ob_b") {
        return ok({
          position: 1,
          authorKind: "principal",
          candidateDigest: "dig_b_working",
          editVersion: 1,
          contents: [{ type: "text", content: "B 的原始正文" }],
        });
      }
      return ok({});
    }) as never);

    vi.spyOn(client, "PUT").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string> }; body?: Record<string, unknown> }) => {
      putCalls.push({ path, outboxID: init?.params?.path?.outboxID, body: init?.body });
      return ok({
        position: 1,
        authorKind: "principal",
        candidateDigest: "dig_b_saved",
        editVersion: 2,
        contents: init?.body?.contents ?? [],
      });
    }) as never);

    const { router } = renderOutboxApp("/outbox/ob_a");
    expect(await screen.findByText("A 的原始正文")).toBeTruthy();
    expect(await screen.findByText("1 / 2")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "编辑消息" }));
    fireEvent.click(screen.getByRole("button", { name: "下一条" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/outbox/ob_b"));
    expect(await screen.findByText("B 的原始正文")).toBeTruthy();

    releaseTaskAPost();
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(screen.queryByText("A 的工作稿")).toBeNull();
    expect(screen.getByText("B 的原始正文")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "编辑消息" }));
    const editorB = (await screen.findByLabelText(/文本内容/)) as HTMLTextAreaElement;
    expect(editorB.value).toBe("B 的原始正文");
    fireEvent.change(editorB, { target: { value: "B 的新正文" } });
    fireEvent.click(screen.getByRole("button", { name: "完成" }));

    await waitFor(() => expect(putCalls.length).toBeGreaterThan(0));
    expect(putCalls.every((c) => c.outboxID === "ob_b")).toBe(true);
    expect(putCalls[0].body?.expectedCandidateDigest).toBe("dig_b_working");
  });

  it("M4: locks DetailStepper and J/K during 409 conflict, preserves conflict while typing, and unlocks after adopting remote", async () => {
    const draft1 = makeTask({
      id: "ob_c1",
      name: "冲突草稿 1",
      status: "draft",
      candidates: [
        { position: 0, authorKind: "run", candidateDigest: "dig_c1_0", editVersion: 1, contents: [{ type: "text", content: "初始内容" }] },
      ],
    });
    const draft2 = makeTask({ id: "ob_c2", name: "冲突草稿 2", status: "draft" });
    let remoteUpdated = false;

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string>; query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 2, outbox: 2, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") {
        if (init?.params?.query?.status === "draft") return ok({ items: [draft2, draft1], total: 2, pagination: {} });
        return ok({ items: [], total: 0, pagination: {} });
      }
      if (path === "/api/v1/outbox/{outboxID}") {
        if (init?.params?.path?.outboxID === "ob_c2") return ok(draft2);
        return ok(
          remoteUpdated
            ? {
                ...draft1,
                candidates: [
                  draft1.candidates![0],
                  { position: 1, authorKind: "principal", candidateDigest: "dig_c1_remote_v2", editVersion: 2, contents: [{ type: "text", content: "远端最新内容" }] },
                ],
              }
            : draft1,
        );
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/outbox/{outboxID}/candidates") {
        return ok({ position: 1, authorKind: "principal", candidateDigest: "dig_c1_v1", editVersion: 1, contents: [{ type: "text", content: "初始内容" }] });
      }
      return ok({});
    }) as never);

    vi.spyOn(client, "PUT").mockImplementation((async () => {
      remoteUpdated = true;
      throw new ApiError(409, "conflict", "candidate digest mismatch");
    }) as never);

    const { router } = renderOutboxApp("/outbox/ob_c1");
    fireEvent.click(await screen.findByRole("button", { name: "编辑消息" }));

    const textarea = (await screen.findByLabelText(/文本内容/)) as HTMLTextAreaElement;
    fireEvent.change(textarea, { target: { value: "本地修改 1" } });
    fireEvent.click(screen.getByRole("button", { name: "完成" }));

    expect(await screen.findByText(/内容已被更新（409 Conflict）/)).toBeTruthy();

    fireEvent.change(textarea, { target: { value: "本地修改 2 继续打字" } });
    expect(screen.getByText(/内容已被更新（409 Conflict）/)).toBeTruthy();
    expect(textarea.value).toBe("本地修改 2 继续打字");

    const nextBtn = screen.getByRole("button", { name: "下一条" }) as HTMLButtonElement;
    expect(nextBtn.disabled).toBe(true);
    fireEvent.click(nextBtn);
    fireEvent.keyDown(window, { key: "j" });
    expect(router.state.location.pathname).toBe("/outbox/ob_c1");
    expect((screen.getByRole("button", { name: /确认发送/ }) as HTMLButtonElement).disabled).toBe(true);

    fireEvent.click(screen.getByRole("button", { name: "刷新最新状态" }));
    fireEvent.click(await screen.findByRole("button", { name: "采用远端最新" }));

    await waitFor(() => expect(screen.queryByText(/内容已被更新（409 Conflict）/)).toBeNull());
    expect((screen.getByRole("button", { name: "下一条" }) as HTMLButtonElement).disabled).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "下一条" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/outbox/ob_c2"));
  });

  it("M6: honors explicit list status filter when task changes status and remembers done expansion on Esc back", async () => {
    const doneTask = makeTask({ id: "ob_done_mem", name: "已完成发件", status: "done", doneCount: 1, totalCount: 1 });
    const otherDone = makeTask({ id: "ob_done_other", name: "另一条已完成", status: "done", doneCount: 1, totalCount: 1 });

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") {
        if (init?.params?.query?.status === "done") return ok({ items: [otherDone, doneTask], total: 2, pagination: {} });
        return ok({ items: [], total: 0, pagination: {} });
      }
      if (path === "/api/v1/outbox/{outboxID}") return ok(doneTask);
      return ok({ items: [], pagination: {} });
    }) as never);

    renderOutboxApp("/outbox/ob_done_mem?status=scheduled,pending,running");
    expect(await screen.findByText("已不在当前列表中")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "上一条" })).toBeNull();

    cleanup();
    window.sessionStorage.clear();

    const { router } = renderOutboxApp("/outbox/ob_done_mem");
    expect(await screen.findByText("1 / 2")).toBeTruthy();
    fireEvent.keyDown(window, { key: "Escape" });
    await waitFor(() => expect(router.state.location.pathname).toBe("/outbox"));
    const doneBar = await screen.findByRole("button", { name: /已发送（2 条）/ });
    expect(doneBar.getAttribute("aria-expanded")).toBe("true");
  });

  it("M7: renders hook-rewritten finalContents, messageIDs, and copies actual sent content on single-target delivered task", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });

    const deliveredTask = makeTask({
      id: "ob_m7_done",
      name: "钩子改写发件",
      status: "done",
      doneCount: 1,
      totalCount: 1,
      authorChoice: 0,
      selectedCandidate: 1,
      candidates: [
        { position: 0, authorKind: "run", candidateDigest: "d0", editVersion: 1, contents: [{ type: "text", content: "初始候选 0" }] },
        { position: 1, authorKind: "principal", candidateDigest: "d1", editVersion: 1, contents: [{ type: "text", content: "人工改选候选 1" }] },
      ],
      targets: [
        {
          position: 0,
          channelID: "ch_fs",
          channelName: "飞书",
          channelType: "feishu",
          sessionID: "sess_1",
          sessionName: "客户群",
          status: "done",
          messageIDs: ["msg_final_99"],
          finalContents: [{ type: "text", content: "【合规签名】人工改选候选 1" }],
        },
      ],
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") return ok({ items: [], total: 0, pagination: {} });
      if (path === "/api/v1/outbox/{outboxID}") return ok(deliveredTask);
      return ok({ items: [], pagination: {} });
    }) as never);

    renderOutboxApp("/outbox/ob_m7_done");

    expect(await screen.findByText("【合规签名】人工改选候选 1")).toBeTruthy();
    expect(screen.getByText("已由发送钩子改写")).toBeTruthy();
    expect(screen.queryByText("msg_final_99")).toBeNull();
    expect(screen.queryByText("初始候选 0")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "复制全部消息" }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith("【合规签名】人工改选候选 1"));
  });

  it("M8: shows scheduledAt alongside holdReason on draft envelope and bases approve toast strictly on server resp.status", async () => {
    const toastSuccess = vi.spyOn(toast, "success");
    const scheduledDraft = makeTask({
      id: "ob_m8_1",
      name: "带计划时间的草稿",
      status: "draft",
      holdReason: "approval_required",
      scheduledAt: "2099-05-01T10:00:00Z",
    });
    let serverApproveStatus: "scheduled" | "pending" = "scheduled";

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 1, outbox: 1, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") {
        if (init?.params?.query?.status === "draft") return ok({ items: [scheduledDraft], total: 1, pagination: {} });
        return ok({ items: [], total: 0, pagination: {} });
      }
      if (path === "/api/v1/outbox/{outboxID}") return ok(scheduledDraft);
      return ok({ items: [], pagination: {} });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/outbox/{outboxID}/approve") {
        return ok({ ...scheduledDraft, status: serverApproveStatus });
      }
      return ok({});
    }) as never);

    renderOutboxApp("/outbox/ob_m8_1");
    const envelope = (await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-outbox-envelope]");
      expect(el).not.toBeNull();
      return el!;
    }));
    expect(envelope.textContent).toContain("需要你确认");
    expect(envelope.textContent).toContain("计划于");

    fireEvent.click(screen.getByRole("button", { name: /确认发送/ }));
    await waitFor(() => expect(toastTexts(toastSuccess)).toContain("已排期"));

    cleanup();
    toastSuccess.mockClear();
    serverApproveStatus = "pending";

    renderOutboxApp("/outbox/ob_m8_1");
    fireEvent.click(await screen.findByRole("button", { name: /确认发送/ }));
    await waitFor(() => expect(toastTexts(toastSuccess)).toContain("已提交 · 排队中"));
    expect(toastTexts(toastSuccess)).not.toContain("已排期");
  });

  it("M12: renders group-level error and retry for failed Outbox group even when done group has 500 records", async () => {
    let failDraftGroup = true;
    const recoveredDraft = makeTask({ id: "ob_rec_d1", name: "重试恢复的草稿", status: "draft" });
    const doneSample = makeTask({ id: "ob_done_500", name: "已发样例", status: "done", doneCount: 1, totalCount: 1 });

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") {
        const status = init?.params?.query?.status;
        if (status === "draft") {
          if (failDraftGroup) throw new ApiError(503, "unavailable", "Draft group temporarily unavailable");
          return ok({ items: [recoveredDraft], total: 1, pagination: {} });
        }
        if (status === "done") {
          return ok({ items: [doneSample], total: 500, pagination: { has_more_before: true, before_cursor: "c500" } });
        }
        return ok({ items: [], total: 0, pagination: {} });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    renderOutboxApp("/outbox");

    expect(await screen.findByRole("button", { name: /已发送（500 条，点击展开）/ })).toBeTruthy();
    const draftErr = await waitFor(() => {
      const el = document.querySelector<HTMLElement>('[data-outbox-group-error="draft"]');
      expect(el).not.toBeNull();
      return el!;
    });
    const retryBtn = within(draftErr).getByRole("button", { name: /重试/ });
    failDraftGroup = false;
    fireEvent.click(retryBtn);
    expect(await screen.findByText("重试恢复的草稿")).toBeTruthy();
  });

  it("M15: blocks task retry when ONLY outcomeUnknown=true (messageIDs=[]) and verifies mark_resolved", async () => {
    const unknownOnlyTask = makeTask({
      id: "ob_m15_unk_only",
      name: "仅结果未知外发",
      status: "failed",
      failedCount: 1,
      totalCount: 1,
      selectedCandidate: 0,
      candidates: [
        {
          position: 0,
          authorKind: "run",
          candidateDigest: "dig_u_only",
          editVersion: 1,
          contents: [{ type: "text", content: "待核对内容" }],
        },
      ],
      targets: [
        {
          position: 0,
          channelID: "ch_fs",
          channelName: "飞书",
          sessionID: "sess_1",
          sessionName: "客户群",
          status: "failed",
          outcomeUnknown: true,
          messageIDs: [],
        },
      ],
    });
    const resolveCalls: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") return ok({ items: [], total: 0, pagination: {} });
      if (path === "/api/v1/outbox/{outboxID}") return ok(unknownOnlyTask);
      return ok({ items: [], pagination: {} });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { body?: Record<string, unknown> }) => {
      if (path === "/api/v1/outbox/{outboxID}/resolve") {
        resolveCalls.push(init?.body ?? {});
        return ok({ task: { ...unknownOnlyTask, resolveAction: "mark_resolved" } });
      }
      return ok({});
    }) as never);

    renderOutboxApp("/outbox/ob_m15_unk_only");

    expect(await screen.findByText(/发送结果未知或已部分送达，禁止整单自动重试/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /重试失败目标/ })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: /已人工核对完成（核销）/ }));
    await waitFor(() => expect(resolveCalls.length).toBe(1));
    expect(resolveCalls[0]).toMatchObject({ action: "mark_resolved" });
  });

  it("M15: blocks task retry when ONLY messageIDs is non-empty (outcomeUnknown=false) and verifies create_remaining_draft sorted indexes", async () => {
    const partialMsgIDsTask = makeTask({
      id: "ob_m15_msgids_only",
      name: "部分气泡已送达外发",
      status: "failed",
      failedCount: 1,
      totalCount: 1,
      selectedCandidate: 0,
      candidates: [
        {
          position: 0,
          authorKind: "run",
          candidateDigest: "dig_m_only",
          editVersion: 1,
          contents: [
            { type: "text", content: "第一条内容" },
            { type: "text", content: "第二条内容" },
            { type: "text", content: "第三条内容" },
          ],
        },
      ],
      targets: [
        {
          position: 0,
          channelID: "ch_fs",
          channelName: "飞书",
          sessionID: "sess_1",
          sessionName: "客户群",
          status: "failed",
          outcomeUnknown: false,
          messageIDs: ["msg_sent_1"],
        },
      ],
    });
    const resolveCalls: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") return ok({ items: [], total: 0, pagination: {} });
      if (path === "/api/v1/outbox/{outboxID}") return ok(partialMsgIDsTask);
      return ok({ items: [], pagination: {} });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { body?: Record<string, unknown> }) => {
      if (path === "/api/v1/outbox/{outboxID}/resolve") {
        resolveCalls.push(init?.body ?? {});
        return ok({ task: { ...partialMsgIDsTask, resolveAction: "create_remaining_draft" }, draft: makeTask({ id: "ob_new_rem", name: "剩余草稿" }) });
      }
      return ok({});
    }) as never);

    const { router } = renderOutboxApp("/outbox/ob_m15_msgids_only");

    expect(await screen.findByText(/发送结果未知或已部分送达，禁止整单自动重试/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /重试失败目标/ })).toBeNull();

    fireEvent.change(screen.getByLabelText("核销备注（可选）"), { target: { value: "已核对第一条已送达" } });
    fireEvent.click(screen.getByRole("checkbox", { name: "选择第 3 条内容" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "选择第 2 条内容" }));
    fireEvent.click(screen.getByRole("button", { name: /勾选未送达内容项并创建新草稿/ }));

    await waitFor(() => expect(resolveCalls.length).toBe(1));
    expect(resolveCalls[0]).toMatchObject({
      action: "create_remaining_draft",
      selectedContentIndexes: [1, 2],
      note: "已核对第一条已送达",
    });
    await waitFor(() => expect(router.state.location.pathname).toBe("/outbox/ob_new_rem"));
  });

  it("M15: verifies draft edit CAS expectedCandidateDigest, excludedTargetIDs, and Cmd+Enter approve shortcut", async () => {
    const multiTargetDraft = makeTask({
      id: "ob_m15_edit",
      name: "多目标可编辑草稿",
      status: "draft",
      revision: 7,
      totalCount: 2,
      targets: [
        { position: 0, channelID: "ch_fs", channelName: "飞书", sessionID: "s1", sessionName: "华东群", status: "pending" },
        { position: 1, channelID: "ch_fs", channelName: "飞书", sessionID: "s2", sessionName: "华南群", status: "pending" },
      ],
      candidates: [
        { position: 0, authorKind: "run", candidateDigest: "dig_orig_0", editVersion: 1, contents: [{ type: "text", content: "原始文案" }] },
      ],
    });
    const putCalls: Array<Record<string, unknown>> = [];
    const approveCalls: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 1, outbox: 1, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") {
        if (init?.params?.query?.status === "draft") return ok({ items: [multiTargetDraft], total: 1, pagination: {} });
        return ok({ items: [], total: 0, pagination: {} });
      }
      if (path === "/api/v1/outbox/{outboxID}") return ok(multiTargetDraft);
      return ok({ items: [], pagination: {} });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { body?: Record<string, unknown> }) => {
      if (path === "/api/v1/outbox/{outboxID}/candidates") {
        return ok({ position: 1, authorKind: "principal", candidateDigest: "dig_work_v1", editVersion: 1, contents: [{ type: "text", content: "原始文案" }] });
      }
      if (path === "/api/v1/outbox/{outboxID}/approve") {
        approveCalls.push(init?.body ?? {});
        return ok({ ...multiTargetDraft, status: "pending" });
      }
      return ok({});
    }) as never);

    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      putCalls.push(init?.body ?? {});
      return ok({ position: 1, authorKind: "principal", candidateDigest: "dig_work_v2", editVersion: 2, contents: init?.body?.contents ?? [] });
    }) as never);

    renderOutboxApp("/outbox/ob_m15_edit");
    fireEvent.click(await screen.findByRole("button", { name: "编辑消息" }));

    const textarea = (await screen.findByLabelText(/文本内容/)) as HTMLTextAreaElement;
    fireEvent.change(textarea, { target: { value: "更新后的最终文案" } });
    fireEvent.click(screen.getByRole("button", { name: "完成" }));

    await waitFor(() => expect(putCalls.length).toBe(1));
    expect(putCalls[0]).toMatchObject({
      expectedCandidateDigest: "dig_work_v1",
      expectedEditVersion: 1,
    });

    const checkboxes = screen.getAllByRole("checkbox");
    fireEvent.click(checkboxes[1]);

    fireEvent.keyDown(window, { key: "Enter", metaKey: true });
    await waitFor(() => expect(approveCalls.length).toBe(1));
    expect(approveCalls[0]).toMatchObject({
      candidateIndex: 1,
      candidateDigest: "dig_work_v2",
      expectedRevision: 7,
      excludedTargetIDs: [1],
    });
  });

  it("M15: /outbox/new loads real channel tools, blocks read-only channel prefill with 0 POSTs, and posts exact name/targets/requested/scheduledAt", async () => {
    const toastSuccess = vi.spyOn(toast, "success");
    const postCalls: Array<{ path: string; body?: Record<string, unknown> }> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") {
        return ok({
          items: [
            { id: "ch_ro", name: "只读归档渠道", type: "slack", online: true },
            { id: "ch_wr", name: "飞书工作号", type: "feishu", online: true },
          ],
          pagination: {},
        });
      }
      if (path === "/api/v1/channels/{channelID}/tools") {
        const chID = init?.params?.path?.channelID;
        if (chID === "ch_ro") {
          return ok({ online: true, items: [{ name: "message.read" }] });
        }
        return ok({ online: true, items: [{ name: "message.read" }, { name: "message.send" }] });
      }
      if (path === "/api/v1/channels/{channelID}/sessions") {
        return ok({ items: [{ id: "sess_east", name: "华东群" }], pagination: {} });
      }
      if (path === "/api/v1/outbox") return ok({ items: [], total: 0, pagination: {} });
      if (path === "/api/v1/outbox/{outboxID}") {
        return ok(makeTask({ id: "ob_created_1", name: "季度同步通知", status: "scheduled" }));
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { body?: Record<string, unknown> }) => {
      postCalls.push({ path, body: init?.body });
      if (path === "/api/v1/outbox") {
        return ok(makeTask({ id: "ob_created_1", name: "季度同步通知", status: "scheduled" }));
      }
      return ok({});
    }) as never);

    renderOutboxApp("/outbox/new?channelID=ch_ro&sessionID=sess_east");
    const roSelect = (await screen.findByLabelText(/账号/)) as HTMLSelectElement;
    await waitFor(() => {
      const opt = Array.from(roSelect.options).find((o) => o.value === "ch_ro");
      expect(opt).toBeDefined();
      expect(opt?.disabled).toBe(true);
    });
    fireEvent.change(screen.getByLabelText("第 1 条消息内容"), { target: { value: "尝试发往只读渠道" } });
    fireEvent.click(screen.getByRole("button", { name: /立即发送/ }));
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(postCalls.length).toBe(0);

    cleanup();

    const { router } = renderOutboxApp("/outbox/new?channelID=ch_wr&sessionID=sess_east");
    const channelSelect = (await screen.findByLabelText(/账号/)) as HTMLSelectElement;
    await waitFor(() => {
      const roOption = Array.from(channelSelect.options).find((o) => o.value === "ch_ro");
      expect(roOption).toBeDefined();
      expect(roOption?.disabled).toBe(true);
      const wrOption = Array.from(channelSelect.options).find((o) => o.value === "ch_wr");
      expect(wrOption).toBeDefined();
      expect(wrOption?.disabled).toBe(false);
    });

    const localSchedule = "2099-06-01T15:00";
    fireEvent.change(screen.getByLabelText(/主题/), { target: { value: "季度同步通知" } });
    fireEvent.change(screen.getByLabelText("第 1 条消息内容"), { target: { value: "本周五下午三点召开季度复盘。" } });
    fireEvent.click(screen.getByRole("radio", { name: "定时发送" }));
    fireEvent.change(screen.getByLabelText(/定时时间/), { target: { value: localSchedule } });

    fireEvent.click(screen.getByRole("button", { name: /定时发送/ }));

    await waitFor(() => expect(postCalls.length).toBe(1));
    expect(postCalls[0].path).toBe("/api/v1/outbox");
    expect(postCalls[0].body).toMatchObject({
      name: "季度同步通知",
      requested: "send",
      targets: [{ channelID: "ch_wr", sessionID: "sess_east" }],
      candidates: [{ contents: [{ type: "text", content: "本周五下午三点召开季度复盘。" }] }],
      scheduledAt: "2099-06-01T07:00:00.000Z",
    });
    const done = await screen.findByRole("region", { name: "发信已提交" });
    expect(done.textContent).toContain("已排期");
    fireEvent.click(within(done).getByRole("button", { name: "查看发信" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/outbox/ob_created_1"));
    expect(toastTexts(toastSuccess)).toContain("群发已安排");
  });

  it("M2-R2: completes serial A1(d1,v1)->A2(d2,v2) auto-save chain on unmount both before and after second debounce while isolating B", async () => {
    const taskA = makeTask({
      id: "ob_seq_a",
      name: "串行草稿 A",
      status: "draft",
      candidates: [{ position: 0, authorKind: "run", candidateDigest: "d0", editVersion: 1, contents: [{ type: "text", content: "A0" }] }],
    });
    const taskB = makeTask({
      id: "ob_seq_b",
      name: "串行草稿 B",
      status: "draft",
      candidates: [{ position: 0, authorKind: "run", candidateDigest: "db0", editVersion: 1, contents: [{ type: "text", content: "B0" }] }],
    });

    for (const timing of ["before-debounce", "after-debounce"] as const) {
      let releaseA1!: () => void;
      const a1Barrier = new Promise<void>((resolve) => {
        releaseA1 = resolve;
      });
      const putCalls: Array<{ outboxID?: string; content: string; digest?: unknown; version?: unknown }> = [];

      vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string>; query?: Record<string, unknown> } }) => {
        if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 2, outbox: 2, action: 0, question: 0, attention: 0 } });
        if (path === "/api/v1/bots") return ok({ items: [] });
        if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
        if (path === "/api/v1/outbox") {
          if (init?.params?.query?.status === "draft") return ok({ items: [taskB, taskA], total: 2, pagination: {} });
          return ok({ items: [], total: 0, pagination: {} });
        }
        if (path === "/api/v1/outbox/{outboxID}") return ok(init?.params?.path?.outboxID === "ob_seq_b" ? taskB : taskA);
        return ok({ items: [], pagination: {} });
      }) as never);

      vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
        if (path === "/api/v1/outbox/{outboxID}/candidates") {
          return ok({ position: 1, authorKind: "principal", candidateDigest: "d1", editVersion: 1, contents: [{ type: "text", content: "A0" }] });
        }
        return ok({});
      }) as never);

      vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init?: { params?: { path?: Record<string, string> }; body?: { contents?: Array<{ content?: string }>; expectedCandidateDigest?: string; expectedEditVersion?: number } }) => {
        const text = init?.body?.contents?.[0]?.content ?? "";
        putCalls.push({
          outboxID: init?.params?.path?.outboxID,
          content: text,
          digest: init?.body?.expectedCandidateDigest,
          version: init?.body?.expectedEditVersion,
        });
        if (text === "A1") {
          await a1Barrier;
          return ok({ position: 1, authorKind: "principal", candidateDigest: "d2", editVersion: 2, contents: [{ type: "text", content: "A1" }] });
        }
        return ok({ position: 1, authorKind: "principal", candidateDigest: "d3", editVersion: 3, contents: [{ type: "text", content: text }] });
      }) as never);

      const { router } = renderOutboxApp("/outbox/ob_seq_a");
      expect(await screen.findByText("1 / 2")).toBeTruthy();

      fireEvent.click(screen.getByRole("button", { name: "编辑消息" }));
      const editor = (await screen.findByLabelText(/文本内容/)) as HTMLTextAreaElement;

      fireEvent.change(editor, { target: { value: "A1" } });
      await waitFor(() => expect(putCalls.length).toBe(1), { timeout: 2000 });
      expect(putCalls[0]).toEqual({ outboxID: "ob_seq_a", content: "A1", digest: "d1", version: 1 });

      if (timing === "after-debounce") {
        vi.useFakeTimers({ shouldAdvanceTime: true });
        try {
          fireEvent.change(editor, { target: { value: "A2" } });
          await vi.advanceTimersByTimeAsync(850);
        } finally {
          vi.useRealTimers();
        }
      } else {
        fireEvent.change(editor, { target: { value: "A2" } });
      }

      fireEvent.click(screen.getByRole("button", { name: "下一条" }));
      await waitFor(() => expect(router.state.location.pathname).toBe("/outbox/ob_seq_b"));
      expect(await screen.findByText("B0")).toBeTruthy();

      releaseA1();
      await waitFor(() => expect(putCalls.length).toBe(2), { timeout: 2000 });
      expect(putCalls[1]).toEqual({ outboxID: "ob_seq_a", content: "A2", digest: "d2", version: 2 });
      expect(screen.getByText("B0")).toBeTruthy();
      expect(screen.queryByText("A2")).toBeNull();

      cleanup();
      vi.restoreAllMocks();
      vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
      vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    }
  });

  it("M4-R2: keeps conflict, remote preview, local edits, and stepper/approve locked while overwrite PUT is pending or fails with 503", async () => {
    const draft1 = makeTask({
      id: "ob_m4_ov1",
      name: "覆盖冲突草稿 1",
      status: "draft",
      candidates: [{ position: 0, authorKind: "run", candidateDigest: "dig_0", editVersion: 1, contents: [{ type: "text", content: "初始内容" }] }],
    });
    const draft2 = makeTask({ id: "ob_m4_ov2", name: "覆盖冲突草稿 2", status: "draft" });
    let remoteReady = false;
    let putCount = 0;
    let releaseOverwrite!: () => void;
    const overwriteBarrier = new Promise<void>((resolve) => {
      releaseOverwrite = resolve;
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string>; query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 2, outbox: 2, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") {
        if (init?.params?.query?.status === "draft") return ok({ items: [draft2, draft1], total: 2, pagination: {} });
        return ok({ items: [], total: 0, pagination: {} });
      }
      if (path === "/api/v1/outbox/{outboxID}") {
        if (init?.params?.path?.outboxID === "ob_m4_ov2") return ok(draft2);
        return ok(
          remoteReady
            ? {
                ...draft1,
                candidates: [
                  draft1.candidates![0],
                  { position: 1, authorKind: "principal", candidateDigest: "dig_remote_v2", editVersion: 2, contents: [{ type: "text", content: "远端最新文案" }] },
                ],
              }
            : draft1,
        );
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/outbox/{outboxID}/candidates") {
        return ok({ position: 1, authorKind: "principal", candidateDigest: "dig_v1", editVersion: 1, contents: [{ type: "text", content: "初始内容" }] });
      }
      return ok({});
    }) as never);

    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init?: { body?: { contents?: unknown[] } }) => {
      putCount += 1;
      if (putCount === 1) {
        remoteReady = true;
        throw new ApiError(409, "candidate conflict");
      }
      if (putCount === 2) {
        await overwriteBarrier;
        throw new ApiError(503, "Service temporarily unavailable");
      }
      return ok({ position: 1, authorKind: "principal", candidateDigest: "dig_v3", editVersion: 3, contents: init?.body?.contents ?? [] });
    }) as never);

    const { router } = renderOutboxApp("/outbox/ob_m4_ov1");
    expect(await screen.findByText("1 / 2")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "编辑消息" }));
    const textarea = (await screen.findByLabelText(/文本内容/)) as HTMLTextAreaElement;
    fireEvent.change(textarea, { target: { value: "我的本地重要内容" } });
    fireEvent.click(screen.getByRole("button", { name: "完成" }));

    expect(await screen.findByText(/内容已被更新（409 Conflict）/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "刷新最新状态" }));
    const overwriteBtn = await screen.findByRole("button", { name: /以远端最新为基准，覆盖为我的本地内容/ });

    fireEvent.click(overwriteBtn);
    await waitFor(() => expect(putCount).toBe(2));
    expect(screen.getByText(/内容已被更新（409 Conflict）/)).toBeTruthy();
    expect(screen.getByText("远端最新文案")).toBeTruthy();
    expect(textarea.disabled).toBe(true);
    expect((screen.getByRole("button", { name: "添加一条消息" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "完成" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "下一条" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: /确认发送/ }) as HTMLButtonElement).disabled).toBe(true);

    releaseOverwrite();
    expect(await screen.findByText(/Service temporarily unavailable/)).toBeTruthy();
    expect(screen.getByText(/内容已被更新（409 Conflict）/)).toBeTruthy();
    expect(screen.getByText("远端最新文案")).toBeTruthy();
    expect(textarea.disabled).toBe(false);
    expect(textarea.value).toBe("我的本地重要内容");
    expect((screen.getByRole("button", { name: "下一条" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: /确认发送/ }) as HTMLButtonElement).disabled).toBe(true);

    fireEvent.click(screen.getByRole("button", { name: /以远端最新为基准，覆盖为我的本地内容/ }));
    await waitFor(() => expect(screen.queryByText(/内容已被更新（409 Conflict）/)).toBeNull());
    expect((screen.getByRole("button", { name: "下一条" }) as HTMLButtonElement).disabled).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "下一条" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/outbox/ob_m4_ov2"));
  });

  it("M6-R2: locks initial source group when opened from All so running->done transition hides stepper instead of jumping into collapsed done group", async () => {
    let taskStatus: "running" | "done" = "running";
    const liveTask = () =>
      makeTask({
        id: "ob_m6_live",
        name: "在途发件",
        status: taskStatus,
        doneCount: taskStatus === "done" ? 1 : 0,
        totalCount: 1,
      });
    const oldDone = makeTask({ id: "ob_m6_old_done", name: "旧的已发送", status: "done", doneCount: 1, totalCount: 1 });

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") {
        const st = init?.params?.query?.status;
        if (st === "scheduled,pending,running") {
          return ok(taskStatus === "running" ? { items: [liveTask()], total: 1, pagination: {} } : { items: [], total: 0, pagination: {} });
        }
        if (st === "done") {
          return ok({ items: taskStatus === "done" ? [oldDone, liveTask()] : [oldDone], total: taskStatus === "done" ? 2 : 1, pagination: {} });
        }
        return ok({ items: [], total: 0, pagination: {} });
      }
      if (path === "/api/v1/outbox/{outboxID}") return ok(liveTask());
      return ok({ items: [], pagination: {} });
    }) as never);

    const { router, queryClient } = renderOutboxApp("/outbox/ob_m6_live");
    expect(await screen.findByText("1 / 1")).toBeTruthy();

    taskStatus = "done";
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["outbox"] });
    });

    expect(await screen.findByText("已不在当前列表中")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "下一条" })).toBeNull();
    expect(screen.queryByText("1 / 2")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "返回列表" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/outbox"));
    expect((router.state.location.search as { status?: string }).status).toBeUndefined();
  });

  it("uses container-responsive 4-column compact table layout without fixed 680px overflow", async () => {
    const item = makeTask({ id: "ob_compact", name: "紧凑视口发件", status: "draft" });
    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") {
        if (init?.params?.query?.status === "draft") return ok({ items: [item], total: 1, pagination: {} });
        return ok({ items: [], total: 0, pagination: {} });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    renderOutboxApp("/outbox");
    const row = await screen.findByRole("button", { name: /紧凑视口发件/ });
    const scroll = document.querySelector<HTMLElement>("[data-outbox-table-scroll]")!;
    expect(scroll.className).toContain("@container/table");
    expect(scroll.innerHTML).not.toContain("min-w-[680px]");
    expect(row.className).toContain("grid-cols-[36px_minmax(108px,156px)_minmax(0,1fr)_104px]");
    expect(row.className).toContain("@[720px]/table:grid-cols-[36px_216px_minmax(0,1fr)_148px_120px]");

    const senderHeader = screen.getByRole("columnheader", { name: "发送方" });
    expect(senderHeader.className).toContain("hidden");
    expect(senderHeader.className).toContain("@[720px]/table:block");
  });

  it("M5: uses shared BotAvatar across outbox rail, list row, envelope, and message canvas while preserving manual sender badge", async () => {
    const botDraft = makeTask({
      id: "ob_bot_avatar",
      name: "Bot 审批发件",
      status: "draft",
      authorKind: "run",
      botID: "bot_1",
      botName: "客户成功助手",
    });
    const manualScheduled = makeTask({
      id: "ob_manual_avatar",
      name: "手动定时发件",
      status: "scheduled",
      authorKind: "principal",
      botID: "",
      botName: "",
    });
    const expectedToneTokens = botAvatarTone("客户成功助手").split(/\s+/).filter(Boolean);

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string>; query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 1, outbox: 1, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") {
        return ok({
          items: [{ id: "bot_1", slug: "cs", name: "客户成功助手", enabled: true, soulPath: "/bots/cs/SOUL", createdAt: "", updatedAt: "" }],
        });
      }
      if (path === "/api/v1/channels") return ok({ items: [{ id: "ch_fs", type: "feishu", name: "飞书", online: true }], pagination: {} });
      if (path === "/api/v1/outbox") {
        const st = init?.params?.query?.status;
        if (st === "draft") return ok({ items: [botDraft], total: 1, pagination: {} });
        if (st === "scheduled,pending,running") return ok({ items: [manualScheduled], total: 1, pagination: {} });
        return ok({ items: [], total: 0, pagination: {} });
      }
      if (path === "/api/v1/outbox/{outboxID}") return ok(botDraft);
      return ok({ items: [], pagination: {} });
    }) as never);

    const { router } = renderOutboxApp("/outbox");
    expect(await screen.findByText("Bot 审批发件")).toBeTruthy();
    expect(screen.getByText("手动定时发件")).toBeTruthy();

    const railAvatar = document.querySelector<HTMLElement>('[data-automation-subnav] [data-bot-avatar="客户成功助手"]');
    const rowAvatar = document.querySelector<HTMLElement>('[data-outbox-row="ob_bot_avatar"] [data-bot-avatar="客户成功助手"]');
    const manualRowBotAvatar = document.querySelector<HTMLElement>('[data-outbox-row="ob_manual_avatar"] [data-bot-avatar]');
    expect(railAvatar).not.toBeNull();
    expect(rowAvatar).not.toBeNull();
    expect(manualRowBotAvatar).toBeNull();
    for (const el of [railAvatar!, rowAvatar!]) {
      expect(el.getAttribute("aria-hidden")).toBe("true");
      for (const token of expectedToneTokens) {
        expect(el.classList.contains(token)).toBe(true);
      }
    }

    fireEvent.click(document.querySelector<HTMLElement>('[data-outbox-row="ob_bot_avatar"]')!);
    await waitFor(() => expect(router.state.location.pathname).toBe("/outbox/ob_bot_avatar"));

    const envelopeAvatar = await waitFor(() => {
      const el = document.querySelector<HTMLElement>('[data-outbox-envelope] [data-bot-avatar="客户成功助手"]');
      expect(el).not.toBeNull();
      return el!;
    });
    const canvasAvatar = document.querySelector<HTMLElement>('[data-outbox-canvas] [data-bot-avatar="客户成功助手"]');
    expect(canvasAvatar).not.toBeNull();
    for (const el of [envelopeAvatar, canvasAvatar!]) {
      expect(el.getAttribute("aria-hidden")).toBe("true");
      for (const token of expectedToneTokens) {
        expect(el.classList.contains(token)).toBe(true);
      }
    }
  });

  it("D-50: omits TechInfo, monospace message IDs, data-outbox-drawer, and done-state Forward link on Outbox detail", async () => {
    const doneTask = makeTask({
      id: "ob_done_clean",
      name: "已完成发件",
      status: "done",
      doneCount: 1,
      targets: [
        {
          position: 0,
          channelID: "ch_fs",
          channelName: "飞书",
          channelType: "feishu",
          sessionID: "sess_1",
          sessionName: "研发群",
          status: "done",
          messageIDs: ["msg_secret_999"],
        },
      ],
    });
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox/{outboxID}") return ok(doneTask);
      return ok({ items: [], total: 0, pagination: {} });
    }) as never);

    renderOutboxApp("/outbox/ob_done_clean");
    await screen.findByRole("heading", { name: "已完成发件" });
    expect(document.querySelector("[data-outbox-detail]")).not.toBeNull();
    expect(document.querySelector("[data-outbox-drawer]")).toBeNull();
    expect(screen.queryByText("技术信息")).toBeNull();
    expect(screen.queryByText("msg_secret_999")).toBeNull();
    expect(screen.getByRole("button", { name: "复制全部消息" })).toBeTruthy();
    expect(screen.queryByRole("link", { name: "新建发信" })).toBeNull();
  });

  it("edits draft visibly and flushes single PUT on unmount under React 19 StrictMode", async () => {
    const draft = makeTask({
      id: "ob_strict_page",
      name: "StrictMode 草稿",
      status: "draft",
      candidates: [
        { position: 0, authorKind: "run", candidateDigest: "dig_sm_0", editVersion: 1, contents: [{ type: "text", content: "初始内容" }] },
      ],
    });
    const putCalls: Array<{ text: string; digest?: unknown; version?: unknown }> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 1, outbox: 1, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") {
        if (init?.params?.query?.status === "draft") return ok({ items: [draft], total: 1, pagination: {} });
        return ok({ items: [], total: 0, pagination: {} });
      }
      if (path === "/api/v1/outbox/{outboxID}") return ok(draft);
      return ok({ items: [], total: 0, pagination: {} });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/outbox/{outboxID}/candidates") {
        return ok({ position: 1, authorKind: "principal", candidateDigest: "dig_sm_v1", editVersion: 1, contents: [{ type: "text", content: "初始内容" }] });
      }
      return ok({});
    }) as never);

    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init?: { body?: { contents?: Array<{ content?: string }>; expectedCandidateDigest?: string; expectedEditVersion?: number } }) => {
      putCalls.push({
        text: init?.body?.contents?.[0]?.content ?? "",
        digest: init?.body?.expectedCandidateDigest,
        version: init?.body?.expectedEditVersion,
      });
      return ok({ position: 1, authorKind: "principal", candidateDigest: "dig_sm_v2", editVersion: 2, contents: init?.body?.contents ?? [] });
    }) as never);

    const { view, queryClient } = renderOutboxApp("/outbox/ob_strict_page", { strictMode: true });
    const invalidateSpy = vi.spyOn(queryClient, "invalidateQueries");

    fireEvent.click(await screen.findByRole("button", { name: "编辑消息" }));
    const textarea = (await screen.findByLabelText(/文本内容/)) as HTMLTextAreaElement;
    fireEvent.change(textarea, { target: { value: "StrictMode 页面编辑" } });
    expect(textarea.value).toBe("StrictMode 页面编辑");
    expect(putCalls).toHaveLength(0);

    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      invalidateSpy.mockClear();
      await act(async () => {
        view.unmount();
        await Promise.resolve();
        await Promise.resolve();
      });
      await vi.advanceTimersByTimeAsync(850);
    } finally {
      vi.useRealTimers();
    }

    expect(putCalls).toEqual([{ text: "StrictMode 页面编辑", digest: "dig_sm_v1", version: 1 }]);
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ["outbox"] });
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ["attention"] });
  });

  it("A->B->A return while pre-approve PUT is in flight completes PUT for new A without firing stale old approve or navigating away", async () => {
    const taskA = makeTask({
      id: "ob_a_return",
      name: "返航草稿 A",
      status: "draft",
      candidates: [
        { position: 0, authorKind: "run", candidateDigest: "d0", editVersion: 1, contents: [{ type: "text", content: "A0 正文" }] },
      ],
    });
    const taskB = makeTask({
      id: "ob_b_return",
      name: "返航草稿 B",
      status: "draft",
      candidates: [
        { position: 0, authorKind: "run", candidateDigest: "db0", editVersion: 1, contents: [{ type: "text", content: "B0 正文" }] },
      ],
    });

    let releasePut!: () => void;
    const putBarrier = new Promise<void>((resolve) => {
      releasePut = resolve;
    });
    const putCalls: Array<{ text: string; digest?: unknown; version?: unknown }> = [];
    const approveCalls: Array<Record<string, unknown>> = [];
    const toastSuccess = vi.spyOn(toast, "success");

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string>; query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 2, outbox: 2, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox") {
        if (init?.params?.query?.status === "draft") return ok({ items: [taskB, taskA], total: 2, pagination: {} });
        return ok({ items: [], total: 0, pagination: {} });
      }
      if (path === "/api/v1/outbox/{outboxID}") {
        return ok(init?.params?.path?.outboxID === "ob_b_return" ? taskB : taskA);
      }
      return ok({ items: [], total: 0, pagination: {} });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { body?: Record<string, unknown> }) => {
      if (path === "/api/v1/outbox/{outboxID}/candidates") {
        return ok({ position: 1, authorKind: "principal", candidateDigest: "d1", editVersion: 1, contents: [{ type: "text", content: "A0 正文" }] });
      }
      if (path === "/api/v1/outbox/{outboxID}/approve") {
        approveCalls.push(init?.body ?? {});
        return ok({ ...taskA, status: "pending" });
      }
      return ok({});
    }) as never);

    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init?: { body?: { contents?: Array<{ content?: string }>; expectedCandidateDigest?: string; expectedEditVersion?: number } }) => {
      const text = init?.body?.contents?.[0]?.content ?? "";
      putCalls.push({
        text,
        digest: init?.body?.expectedCandidateDigest,
        version: init?.body?.expectedEditVersion,
      });
      if (text === "A1 正文") {
        await putBarrier;
        return ok({ position: 1, authorKind: "principal", candidateDigest: "d2", editVersion: 2, contents: [{ type: "text", content: "A1 正文" }] });
      }
      return ok({ position: 1, authorKind: "principal", candidateDigest: "d3", editVersion: 3, contents: [{ type: "text", content: text }] });
    }) as never);

    const { router } = renderOutboxApp("/outbox/ob_a_return", { strictMode: true });
    expect(await screen.findByText("A0 正文")).toBeTruthy();
    expect(await screen.findByText("1 / 2")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "编辑消息" }));
    const editorA = (await screen.findByLabelText(/文本内容/)) as HTMLTextAreaElement;
    fireEvent.change(editorA, { target: { value: "A1 正文" } });

    fireEvent.keyDown(window, { key: "Enter", metaKey: true });
    await waitFor(() => expect(putCalls).toHaveLength(1));
    expect(putCalls[0]).toEqual({ text: "A1 正文", digest: "d1", version: 1 });
    expect(approveCalls).toHaveLength(0);

    fireEvent.click(screen.getByRole("button", { name: "下一条" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/outbox/ob_b_return"));
    expect(await screen.findByText("B0 正文")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "上一条" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/outbox/ob_a_return"));
    expect(approveCalls).toHaveLength(0);

    releasePut();
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(approveCalls).toHaveLength(0);
    expect(router.state.location.pathname).toBe("/outbox/ob_a_return");
    expect(toastTexts(toastSuccess)).toHaveLength(0);

    const editorReturned = (await screen.findByLabelText(/文本内容/)) as HTMLTextAreaElement;
    expect(editorReturned.value).toBe("A1 正文");
    fireEvent.keyDown(window, { key: "Enter", metaKey: true });
    await waitFor(() => expect(approveCalls).toHaveLength(1));
    expect(approveCalls[0]).toMatchObject({
      candidateIndex: 1,
      candidateDigest: "d2",
      expectedRevision: 1,
      excludedTargetIDs: [],
    });
  });
});
