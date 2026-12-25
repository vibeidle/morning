// @vitest-environment jsdom
import * as DialogPrimitive from "@radix-ui/react-dialog";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { isValidElement, useState } from "react";
import { toast } from "sonner";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { HeaderLocation, PageHeaderFrame } from "@/components/layout/page";
import { ApiError, client, type OutboxTask } from "@/lib/api";
import type { AttentionItem } from "@/lib/attention";
import { chooseLocale } from "@/locales/locale-state";
import AttentionDetailPage from "./attention-detail";
import AttentionPage from "./attention";

vi.hoisted(() => {
  window.scrollTo = (() => {}) as typeof window.scrollTo;
  window.matchMedia = ((query: string) => ({
    matches: query.includes("min-width") || query.includes("reduce"),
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

function str(v: unknown): string | undefined {
  return typeof v === "string" && v !== "" ? v : undefined;
}

const sampleOutbox: OutboxTask = {
  id: "ob_att_1",
  name: "续费报价草稿",
  status: "draft",
  requested: "draft",
  holdReason: "policy_draft",
  authorKind: "run",
  botID: "bot_1",
  botName: "客户成功助手",
  revision: 1,
  totalCount: 1,
  doneCount: 0,
  failedCount: 0,
  canceledCount: 0,
  contentPreview: "报价方案已整理好",
  createdAt: "2026-12-20T06:00:00Z",
  updatedAt: "2026-12-20T06:00:00Z",
  targets: [{ position: 0, channelID: "ch_fs", channelName: "飞书", sessionID: "s1", sessionName: "华东大客户群", status: "pending", channelOnline: true }],
  candidates: [{ position: 0, authorKind: "run", candidateDigest: "dig_att_1", editVersion: 1, contents: [{ type: "text", content: "报价方案已整理好" }] }],
} as OutboxTask;

const draftAttentionItem: AttentionItem = {
  id: "outbox:ob_att_1",
  bucket: "outbox",
  kind: "outbox_draft",
  title: "续费报价草稿",
  summary: "报价方案已整理好",
  status: "draft",
  botID: "bot_1",
  botName: "客户成功助手",
  createdAt: "2026-12-20T06:00:00Z",
  updatedAt: "2026-12-20T06:00:00Z",
  outbox: sampleOutbox,
};

const actionAttentionItem: AttentionItem = {
  id: "act_att_2",
  bucket: "action",
  kind: "pending_action",
  title: "更新客户规则配置",
  summary: "automation.save",
  status: "pending",
  botID: "bot_1",
  botName: "客户成功助手",
  createdAt: "2026-12-20T06:01:00Z",
  updatedAt: "2026-12-20T06:01:00Z",
  pendingAction: {
    id: "act_att_2",
    state: "pending",
    automationID: "auto_1",
    runID: "run_1",
    descriptorDigest: "desc_2",
    toolID: "automation.save",
    toolTitle: "更新客户规则配置",
    args: { name: "VIP 巡检" },
    argsDigest: "sha256_act_2",
    createdAt: "2026-12-20T06:01:00Z",
    updatedAt: "2026-12-20T06:01:00Z",
  },
} as AttentionItem;

function renderAttentionApp(initial = "/attention") {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { id: "u1", username: "admin", admin: true });

  function Shell() {
    const [host, setHost] = useState<HTMLDivElement | null>(null);
    return (
      <DialogPrimitive.Root>
        <HeaderLocation.Provider value={host}>
          <div className="flex h-[900px] w-[1440px] flex-col">
            <PageHeaderFrame setHost={setHost} />
            <div className="flex min-h-0 flex-1 flex-col">
              <Outlet />
            </div>
          </div>
        </HeaderLocation.Provider>
      </DialogPrimitive.Root>
    );
  }

  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app", component: Shell });
  const attSearch = (s: Record<string, unknown>) => ({
    bucket: str(s.bucket),
    botID: str(s.botID),
    q: str(s.q),
  });
  const attentionRoute = createRoute({ getParentRoute: () => app, path: "/attention", validateSearch: attSearch, component: AttentionPage });
  const attentionDetailRoute = createRoute({ getParentRoute: () => app, path: "/attention/$itemID", validateSearch: attSearch, component: AttentionDetailPage });
  const outboxRoute = createRoute({ getParentRoute: () => app, path: "/outbox", component: () => <div /> });
  const outboxDetailRoute = createRoute({ getParentRoute: () => app, path: "/outbox/$outboxID", component: () => <div /> });
  const botsRoute = createRoute({ getParentRoute: () => app, path: "/bots", component: () => <div /> });
  const automationsRoute = createRoute({ getParentRoute: () => app, path: "/automations", component: () => <div /> });
  const runsRoute = createRoute({ getParentRoute: () => app, path: "/runs", component: () => <div /> });

  const router = createRouter({
    routeTree: root.addChildren([
      app.addChildren([attentionRoute, attentionDetailRoute, outboxRoute, outboxDetailRoute, botsRoute, automationsRoute, runsRoute]),
    ]),
    history: createMemoryHistory({ initialEntries: [initial] }),
  });

  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return { router, queryClient };
}

beforeEach(() => {
  chooseLocale("zh-Hans");
  window.localStorage.clear();
  window.sessionStorage.clear();
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Attention workbench v2 (SPEC §5.3, §5.4, §5.5.5)", () => {
  it("renders full-width table, displays 500+ count badge and truncated banner when truncated, and navigates with J/K/Enter", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") {
        return ok({
          items: [draftAttentionItem, actionAttentionItem],
          counts: { all: 500, outbox: 300, action: 200, question: 0, attention: 0 },
          truncated: true,
        });
      }
      if (path === "/api/v1/bots") return ok({ items: [{ id: "bot_1", name: "客户成功助手", slug: "cs", enabled: true }] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox/{outboxID}") return ok(sampleOutbox);
      return ok({ items: [] });
    }) as never);

    const { router } = renderAttentionApp("/attention");

    const table = await screen.findByRole("table", { name: "待确认表格" });
    expect(within(table).getByText("续费报价草稿")).toBeTruthy();
    expect(within(table).getByText("更新客户规则配置")).toBeTruthy();
    expect(within(table).getByText("发信草稿")).toBeTruthy();
    expect(within(table).getByText("动作审批")).toBeTruthy();
    expect(screen.queryByText(/500\+ 项待处理/)).toBeNull();
    expect(document.querySelector("[data-attention-truncated]")?.textContent).toContain("500+");
    expect(screen.queryByRole("button", { name: "刷新" })).toBeNull();
    fireEvent.pointerDown(screen.getByRole("button", { name: "页面操作" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    expect(await screen.findByRole("menuitem", { name: "刷新" })).toBeTruthy();
    fireEvent.keyDown(window, { key: "Escape" });

    fireEvent.keyDown(window, { key: "j" });
    fireEvent.keyDown(window, { key: "Enter" });
    expect(router.state.location.pathname).toBe("/attention");

    fireEvent.click(within(table).getByText("更新客户规则配置"));
    await waitFor(() => expect(router.state.location.pathname).toBe("/attention/act_att_2"));

    expect(await screen.findByText("2 / 500")).toBeTruthy();
    fireEvent.keyDown(window, { key: "Escape" });
    await waitFor(() => expect(router.state.location.pathname).toBe("/attention"));
  });

  it("detail page: outbox draft reuses Outbox detail and returns to list when its group finishes; M8 advances within same group without crossing to question", async () => {
    const actionA: AttentionItem = {
      ...actionAttentionItem,
      id: "act_grp_a",
      title: "动作 A",
      pendingAction: { ...actionAttentionItem.pendingAction!, id: "act_grp_a", toolTitle: "动作 A" },
    };
    const question1: AttentionItem = {
      id: "q_grp_1",
      bucket: "question",
      kind: "chat_question",
      title: "待答复提问",
      status: "pending",
      createdAt: "2026-12-20T04:55:00Z",
      updatedAt: "2026-12-20T04:55:00Z",
      chatQuestion: {
        id: "q_grp_1",
        sessionID: "sess_q1",
        messageID: "msg_q1",
        status: "pending",
        canAnswer: true,
        canResume: false,
        questions: [{ id: "q1", type: "single", header: "确认", question: "继续吗？", options: [{ id: "o1", label: "是", description: "" }] }],
      },
    };
    const actionB: AttentionItem = {
      ...actionAttentionItem,
      id: "act_grp_b",
      title: "动作 B",
      pendingAction: { ...actionAttentionItem.pendingAction!, id: "act_grp_b", toolTitle: "动作 B" },
    };
    let listItems: AttentionItem[] = [draftAttentionItem, actionA, question1, actionB];
    const toastSuccess = vi.spyOn(toast, "success");

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") {
        return ok({
          items: listItems,
          counts: {
            all: listItems.length,
            outbox: listItems.filter((i) => i.bucket === "outbox").length,
            action: listItems.filter((i) => i.bucket === "action").length,
            question: listItems.filter((i) => i.bucket === "question").length,
            attention: 0,
          },
          truncated: false,
        });
      }
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/outbox/{outboxID}") return ok(sampleOutbox);
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { params?: { path?: { actionID?: string } } }) => {
      if (path === "/api/v1/outbox/{outboxID}/approve") {
        listItems = listItems.filter((i) => i.id !== "outbox:ob_att_1");
        return ok({ ...sampleOutbox, status: "pending" });
      }
      if (path === "/api/v1/pending-actions/{actionID}/decision") {
        const decidedID = init?.params?.path?.actionID;
        listItems = listItems.filter((i) => i.id !== decidedID);
        return ok({ ...actionAttentionItem.pendingAction, id: decidedID, state: "succeeded" });
      }
      return ok({});
    }) as never);

    const { router } = renderAttentionApp("/attention/outbox:ob_att_1");

    expect(await screen.findByText("规则为标准权限，发送前需要你确认")).toBeTruthy();
    expect(await screen.findByText("1 / 4")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /确认发送/ }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/attention"));
    expect(toastTexts(toastSuccess)).toContain("这一组都处理完了");

    toastSuccess.mockClear();
    const table = await screen.findByRole("table", { name: "待确认表格" });
    fireEvent.click(within(table).getByText("动作 A"));
    await waitFor(() => expect(router.state.location.pathname).toBe("/attention/act_grp_a"));
    expect(await screen.findByText("1 / 3")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /批准执行/ }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/attention/act_grp_b"));

    fireEvent.click(screen.getByRole("button", { name: /批准执行/ }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/attention"));
    expect(toastTexts(toastSuccess)).toContain("这一组都处理完了");
  });

  it("M9 & ExpiredOnce: dispatches actions by action.state (pending/uncertain/resolved/direct terminal) and renders ExpiredOnce header actions with automationAlert.automationID", async () => {
    const decisionCalls: Array<Record<string, unknown>> = [];
    const resolveCalls: Array<Record<string, unknown>> = [];
    const deleteCalls: string[] = [];

    const pendingWithEditable: AttentionItem = {
      id: "act_edit_1",
      bucket: "action",
      kind: "pending_action",
      title: "更新客户文档",
      status: "pending",
      botName: "客户成功助手",
      createdAt: "2026-12-20T05:00:00Z",
      updatedAt: "2026-12-20T05:00:00Z",
      pendingAction: {
        id: "act_edit_1",
        automationID: "auto_1",
        runID: "run_1",
        state: "pending",
        toolID: "doc.write",
        toolTitle: "写入文档",
        args: { path: "/customers/acme.md", content: "old body" },
        editableFields: [{ name: "content", title: "正文", type: "string", value: "old body" }],
        argsDigest: "d1",
        descriptorDigest: "desc_1",
        createdAt: "2026-12-20T05:00:00Z",
        updatedAt: "2026-12-20T05:00:00Z",
      },
    };
    const uncertainWithEditable: AttentionItem = {
      id: "act_unc_9",
      bucket: "attention",
      kind: "action_uncertain",
      title: "不确定写入",
      status: "uncertain",
      createdAt: "2026-12-20T05:01:00Z",
      updatedAt: "2026-12-20T05:01:00Z",
      pendingAction: {
        id: "act_unc_9",
        automationID: "auto_1",
        runID: "run_2",
        state: "uncertain",
        toolID: "doc.write",
        toolTitle: "写入文档",
        args: { path: "/customers/acme.md", content: "uncertain body" },
        editableFields: [{ name: "content", title: "正文", type: "string", value: "uncertain body" }],
        argsDigest: "d2",
        descriptorDigest: "desc_2",
        createdAt: "2026-12-20T05:01:00Z",
        updatedAt: "2026-12-20T05:01:00Z",
      },
    };
    const rejectedInResolved: AttentionItem = {
      id: "act_rej_7",
      bucket: "resolved",
      kind: "pending_action",
      title: "已拒绝写入",
      status: "rejected",
      createdAt: "2026-12-20T04:00:00Z",
      updatedAt: "2026-12-20T04:01:00Z",
      pendingAction: {
        id: "act_rej_7",
        automationID: "auto_1",
        runID: "run_3",
        state: "rejected",
        toolID: "doc.write",
        toolTitle: "写入文档",
        args: { path: "/customers/acme.md" },
        argsDigest: "d3",
        descriptorDigest: "desc_3",
        createdAt: "2026-12-20T04:00:00Z",
        updatedAt: "2026-12-20T04:01:00Z",
      },
    };
    const expiredOnceItem: AttentionItem = {
      id: "expired_once:task_exp_42",
      bucket: "attention",
      kind: "automation_expired_once",
      title: "一次性提醒已过期",
      summary: "Expired while Bot was disabled; no catch-up run was started",
      status: "expired",
      createdAt: "2026-12-18T07:00:00Z",
      updatedAt: "2026-12-18T07:00:00Z",
      automationAlert: {
        alertKind: "expired_once",
        automationID: "task_exp_42",
        name: "提醒法务回传 NDA",
        botName: "客户成功助手",
        trigger: "once",
        updatedAt: "2026-12-18T07:00:00Z",
      },
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string>; query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") {
        if (init?.params?.query?.bucket === "resolved") {
          return ok({ items: [rejectedInResolved], pagination: {} });
        }
        return ok({
          items: [pendingWithEditable, uncertainWithEditable, expiredOnceItem],
          counts: { all: 3, outbox: 0, action: 1, question: 0, attention: 2 },
        });
      }
      if (path === "/api/v1/pending-actions/{actionID}") {
        return ok(rejectedInResolved.pendingAction);
      }
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { body?: Record<string, unknown> }) => {
      if (path === "/api/v1/pending-actions/{actionID}/decision") {
        decisionCalls.push(init?.body ?? {});
        return ok({ ...pendingWithEditable.pendingAction, state: "succeeded" });
      }
      if (path === "/api/v1/pending-actions/{actionID}/resolve") {
        resolveCalls.push(init?.body ?? {});
        return ok({});
      }
      return ok({});
    }) as never);

    vi.spyOn(client, "DELETE").mockImplementation((async (path: string, init?: { params?: { path?: { automationID?: string } } }) => {
      if (path === "/api/v1/automations/{automationID}") {
        deleteCalls.push(init?.params?.path?.automationID ?? "");
      }
      return ok({});
    }) as never);

    const { router } = renderAttentionApp("/attention/act_edit_1");
    const contentField = (await screen.findByLabelText("正文")) as HTMLTextAreaElement;
    expect(document.querySelector("[data-attention-detail-article] pre")).toBeNull();
    expect(document.querySelector("[data-attention-detail-article] code")).toBeNull();
    fireEvent.change(contentField, { target: { value: "edited body" } });
    fireEvent.keyDown(contentField, { key: "Enter", metaKey: true, bubbles: true });
    await waitFor(() => expect(decisionCalls).toHaveLength(1));
    expect(decisionCalls[0].editedArgs).toEqual({ content: "edited body" });

    await router.navigate({ to: "/attention/$itemID", params: { itemID: "act_unc_9" } });
    expect(await screen.findByRole("button", { name: /处理并重建/ })).toBeTruthy();
    expect(screen.queryByLabelText("正文")).toBeNull();
    fireEvent.change(screen.getByLabelText("处理备注（可选）"), { target: { value: "已人工核对" } });
    fireEvent.click(screen.getByRole("button", { name: /处理并重建/ }));
    await waitFor(() => expect(resolveCalls).toHaveLength(1));
    expect(resolveCalls[0].action).toBe("resolve_and_recreate");
    expect(resolveCalls[0].note).toBe("已人工核对");
    expect("editedArgs" in resolveCalls[0]).toBe(false);

    await router.navigate({ to: "/attention/$itemID", params: { itemID: "act_rej_7" }, search: { bucket: "resolved" } });
    const resolvedBanner1 = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-attention-resolved-banner]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(within(resolvedBanner1).getByText("已拒绝")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /批准执行/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /拒绝/ })).toBeNull();

    await router.navigate({ to: "/attention/$itemID", params: { itemID: "act_rej_7" } });
    const resolvedBanner2 = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-attention-resolved-banner]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(within(resolvedBanner2).getByText("已拒绝")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /批准执行/ })).toBeNull();

    await router.navigate({ to: "/attention/$itemID", params: { itemID: "expired_once:task_exp_42" } });
    const rescheduleLink = (await screen.findByRole("link", { name: "改到新的时间" })) as HTMLAnchorElement;
    expect(rescheduleLink.getAttribute("href")).toBe("/automations/task_exp_42/edit");
    expect(screen.getByRole("heading", { level: 1, name: "一次性提醒已过期" })).toBeTruthy();
    const expiredBody = document.querySelector<HTMLElement>('[data-automation-alert-body="task_exp_42"]')!;
    expect(expiredBody.textContent).toContain("该一次性定时规则");
    expect(expiredBody.textContent).not.toContain("Expired while Bot was disabled");
    expect(screen.queryByRole("button", { name: "立即运行" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "删除规则" }));
    const confirmDialog = await screen.findByRole("alertdialog");
    fireEvent.click(within(confirmDialog).getByRole("button", { name: "删除" }));
    await waitFor(() => expect(deleteCalls).toEqual(["task_exp_42"]));
  });

  it("detail page: direct act_* deep link not in active list falls back to GET /pending-actions/{id} and hides stepper", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") {
        return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      }
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/pending-actions/{actionID}") {
        return ok({
          id: "act_resolved_9",
          state: "succeeded",
          toolID: "bot.update",
          toolTitle: "更新 Bot 配置",
          args: {},
          argsDigest: "d9",
          createdAt: "2026-12-20T05:00:00Z",
          updatedAt: "2026-12-20T05:01:00Z",
        });
      }
      return ok({ items: [] });
    }) as never);

    renderAttentionApp("/attention/act_resolved_9");

    expect(await screen.findByText("已不在当前列表中")).toBeTruthy();
    expect((await screen.findAllByText("更新 Bot 配置")).length).toBeGreaterThan(0);
    expect(screen.queryByRole("button", { name: "上一条" })).toBeNull();
  });

  it("M3: stays on current item, preserves note/error, and never toasts group-complete on 409/503 decision, resolve, or chat approval failures", async () => {
    const toastSuccess = vi.spyOn(toast, "success");
    const pendingAct: AttentionItem = {
      id: "act_fail_1",
      bucket: "action",
      kind: "pending_action",
      title: "修改规则",
      status: "pending",
      createdAt: "2026-12-20T05:00:00Z",
      updatedAt: "2026-12-20T05:00:00Z",
      pendingAction: {
        id: "act_fail_1",
        automationID: "auto_1",
        runID: "run_1",
        state: "pending",
        toolID: "automation.update",
        toolTitle: "修改规则",
        args: { id: "auto_1" },
        argsDigest: "d1",
        descriptorDigest: "desc_1",
        createdAt: "2026-12-20T05:00:00Z",
        updatedAt: "2026-12-20T05:00:00Z",
      },
    };
    const uncertainAct: AttentionItem = {
      id: "act_unc_2",
      bucket: "attention",
      kind: "action_uncertain",
      title: "外部写入核销",
      status: "uncertain",
      createdAt: "2026-12-20T05:01:00Z",
      updatedAt: "2026-12-20T05:01:00Z",
      pendingAction: {
        id: "act_unc_2",
        automationID: "auto_1",
        runID: "run_2",
        state: "uncertain",
        toolID: "workspace.write",
        toolTitle: "外部写入核销",
        args: {},
        argsDigest: "d2",
        descriptorDigest: "desc_2",
        createdAt: "2026-12-20T05:01:00Z",
        updatedAt: "2026-12-20T05:01:00Z",
      },
    };
    const chatApp: AttentionItem = {
      id: "chatapp_3",
      bucket: "action",
      kind: "chat_approval",
      title: "对话审批动作",
      status: "pending",
      createdAt: "2026-12-20T05:02:00Z",
      updatedAt: "2026-12-20T05:02:00Z",
      chatApproval: {
        id: "chatapp_3",
        sessionID: "sess_chat_1",
        messageID: "msg_chat_1",
        toolID: "outbox.send",
        toolTitle: "发送外发消息",
        status: "pending",
        canDecide: true,
        args: { to: "alice" },
        argsDigest: "d3",
        descriptorDigest: "desc_3",
        createdAt: "2026-12-20T05:02:00Z",
      },
    };
    const allItems = [pendingAct, uncertainAct, chatApp];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") {
        return ok({ items: allItems, counts: { all: 3, outbox: 0, action: 2, question: 0, attention: 1 } });
      }
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/pending-actions/{actionID}/decision") {
        throw new ApiError(409, "conflict", "Action already claimed");
      }
      if (path === "/api/v1/pending-actions/{actionID}/resolve") {
        throw new ApiError(503, "unavailable", "Resolve backend busy");
      }
      if (path.includes("/approvals/")) {
        throw new ApiError(503, "unavailable", "Approval endpoint failed");
      }
      return ok({});
    }) as never);

    const { router } = renderAttentionApp("/attention/act_fail_1");

    const noteInput = (await screen.findByLabelText("备注（可选）")) as HTMLInputElement;
    fireEvent.change(noteInput, { target: { value: "保留备注不丢失" } });
    fireEvent.click(screen.getByRole("button", { name: /批准执行/ }));

    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(router.state.location.pathname).toBe("/attention/act_fail_1");
    expect(noteInput.value).toBe("保留备注不丢失");
    expect(toastTexts(toastSuccess)).not.toContain("这一组都处理完了");

    fireEvent.click(screen.getByRole("button", { name: "下一条" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/attention/chatapp_3"));

    const approveChatBtn = await screen.findByRole("button", { name: "仅本次允许" });
    fireEvent.click(approveChatBtn);
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(router.state.location.pathname).toBe("/attention/chatapp_3");
    expect(toastTexts(toastSuccess)).not.toContain("这一组都处理完了");

    fireEvent.click(screen.getByRole("button", { name: "下一条" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/attention/act_unc_2"));

    const resolveNote = (await screen.findByLabelText("处理备注（可选）")) as HTMLInputElement;
    fireEvent.change(resolveNote, { target: { value: "人工核对备注" } });
    fireEvent.click(screen.getByRole("button", { name: "标记已处理" }));
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(router.state.location.pathname).toBe("/attention/act_unc_2");
    expect(resolveNote.value).toBe("人工核对备注");
    expect(toastTexts(toastSuccess)).not.toContain("这一组都处理完了");
  });

  it("D-44: search input accepts typing directly and j or / outside inputs has no side effect", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") {
        return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      }
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      return ok({ items: [] });
    }) as never);

    renderAttentionApp("/attention");
    expect(await screen.findByText("当前暂无待确认事项")).toBeTruthy();

    const searchInput = screen.getByLabelText("搜索待确认项") as HTMLInputElement;
    expect(document.activeElement).not.toBe(searchInput);
    fireEvent.keyDown(window, { key: "/" });
    fireEvent.keyDown(window, { key: "j" });
    expect(document.activeElement).not.toBe(searchInput);
    fireEvent.change(searchInput, { target: { value: "报价" } });
    expect(searchInput.value).toBe("报价");
  });

  it("M3-R2: does NOT advance or toast group-complete when decision returns HTTP 200 with failed_no_effect or uncertain", async () => {
    const toastSuccess = vi.spyOn(toast, "success");
    let currentState: "pending" | "failed_no_effect" | "uncertain" = "pending";
    let currentError = "";
    const makeAct = (): AttentionItem => ({
      id: "act_200_1",
      bucket: currentState === "uncertain" ? "attention" : "action",
      kind: currentState === "uncertain" ? "action_uncertain" : "pending_action",
      title: "执行动作 200",
      status: currentState,
      createdAt: "2026-12-20T05:00:00Z",
      updatedAt: "2026-12-20T05:00:00Z",
      pendingAction: {
        id: "act_200_1",
        automationID: "auto_1",
        runID: "run_1",
        state: currentState,
        toolID: "bot.update",
        toolTitle: "执行动作 200",
        args: {},
        argsDigest: "d1",
        descriptorDigest: "desc_1",
        errorMessage: currentError || undefined,
        createdAt: "2026-12-20T05:00:00Z",
        updatedAt: "2026-12-20T05:00:00Z",
      },
    });
    const nextAct: AttentionItem = {
      id: "act_200_2",
      bucket: "action",
      kind: "pending_action",
      title: "下一条动作",
      status: "pending",
      createdAt: "2026-12-20T05:01:00Z",
      updatedAt: "2026-12-20T05:01:00Z",
      pendingAction: {
        id: "act_200_2",
        automationID: "auto_1",
        runID: "run_2",
        state: "pending",
        toolID: "bot.update",
        toolTitle: "下一条动作",
        args: {},
        argsDigest: "d2",
        descriptorDigest: "desc_2",
        createdAt: "2026-12-20T05:01:00Z",
        updatedAt: "2026-12-20T05:01:00Z",
      },
    };

    for (const listMode of ["two", "single"] as const) {
      for (const outcome of ["failed_no_effect", "uncertain"] as const) {
        currentState = "pending";
        currentError = "";
        toastSuccess.mockClear();

        vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
          if (path === "/api/v1/attention") {
            const list = listMode === "two" ? [makeAct(), nextAct] : [makeAct()];
            return ok({ items: list, counts: { all: list.length, outbox: 0, action: list.length, question: 0, attention: 0 } });
          }
          if (path === "/api/v1/bots") return ok({ items: [] });
          if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
          return ok({ items: [] });
        }) as never);

        vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
          if (path === "/api/v1/pending-actions/{actionID}/decision") {
            currentState = outcome;
            currentError = outcome === "failed_no_effect" ? "前置条件未满足，未产生副作用" : "";
            return ok({ ...makeAct().pendingAction, state: outcome, errorMessage: currentError || undefined });
          }
          return ok({});
        }) as never);

        const { router } = renderAttentionApp("/attention/act_200_1");
        fireEvent.click(await screen.findByRole("button", { name: /批准执行/ }));

        if (outcome === "failed_no_effect") {
          expect(await screen.findByRole("alert")).toBeTruthy();
        } else {
          expect(await screen.findByRole("button", { name: "标记已处理" })).toBeTruthy();
        }
        expect(router.state.location.pathname).toBe("/attention/act_200_1");
        expect(toastTexts(toastSuccess)).not.toContain("这一组都处理完了");

        cleanup();
      }
    }

    currentState = "pending";
    currentError = "";
    toastSuccess.mockClear();
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") {
        return ok({ items: [makeAct(), nextAct], counts: { all: 2, outbox: 0, action: 2, question: 0, attention: 0 } });
      }
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      return ok({ items: [] });
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { body?: { decision?: string } }) => {
      if (path === "/api/v1/pending-actions/{actionID}/decision") {
        return ok({
          ...makeAct().pendingAction,
          state: init?.body?.decision === "reject" ? "rejected" : "succeeded",
        });
      }
      return ok({});
    }) as never);

    const { router: okRouter } = renderAttentionApp("/attention/act_200_1");
    fireEvent.click(await screen.findByRole("button", { name: /批准执行/ }));
    await waitFor(() => expect(okRouter.state.location.pathname).toBe("/attention/act_200_2"));
  });

  it("M2: isolates pending action controller across item switches so stale A failure/409 never mutates B error or submitting lock", async () => {
    const actA: AttentionItem = {
      id: "act_iso_a",
      bucket: "action",
      kind: "pending_action",
      title: "审批 A",
      status: "pending",
      createdAt: "2026-12-20T05:00:00Z",
      updatedAt: "2026-12-20T05:00:00Z",
      pendingAction: {
        id: "act_iso_a",
        automationID: "auto_1",
        runID: "run_a",
        state: "pending",
        toolID: "outbox.send",
        toolTitle: "审批 A",
        args: { to: "a" },
        argsDigest: "da",
        descriptorDigest: "desca",
        createdAt: "2026-12-20T05:00:00Z",
        updatedAt: "2026-12-20T05:00:00Z",
      },
    };
    const actB: AttentionItem = {
      id: "act_iso_b",
      bucket: "action",
      kind: "pending_action",
      title: "审批 B",
      status: "pending",
      createdAt: "2026-12-20T05:01:00Z",
      updatedAt: "2026-12-20T05:01:00Z",
      pendingAction: {
        id: "act_iso_b",
        automationID: "auto_1",
        runID: "run_b",
        state: "pending",
        toolID: "outbox.send",
        toolTitle: "审批 B",
        args: { to: "b" },
        argsDigest: "db",
        descriptorDigest: "descb",
        createdAt: "2026-12-20T05:01:00Z",
        updatedAt: "2026-12-20T05:01:00Z",
      },
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") {
        return ok({ items: [actA, actB], counts: { all: 2, outbox: 0, action: 2, question: 0, attention: 0 } });
      }
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      return ok({ items: [] });
    }) as never);

    const pendingRejects = new Map<string, (reason?: unknown) => void>();
    vi.spyOn(client, "POST").mockImplementation(((_path: string, init?: { params?: { path?: { actionID?: string } } }) => {
      const id = init?.params?.path?.actionID ?? "";
      return new Promise((_resolve, reject) => {
        pendingRejects.set(id, reject);
      });
    }) as never);

    const { router } = renderAttentionApp("/attention/act_iso_a");
    fireEvent.click(await screen.findByRole("button", { name: /批准执行/ }));

    fireEvent.click(screen.getByRole("button", { name: "下一条" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/attention/act_iso_b"));
    expect(await screen.findByRole("heading", { name: "审批 B" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /批准执行/ }));
    const rejectBtnB = screen.getByRole("button", { name: "拒绝" }) as HTMLButtonElement;
    expect(rejectBtnB.disabled).toBe(true);

    await act(async () => {
      pendingRejects.get("act_iso_a")?.(new ApiError(409, "A failed"));
    });

    const articleB = document.querySelector<HTMLElement>("[data-attention-detail-article]")!;
    expect(articleB.textContent).not.toContain("A failed");
    expect(within(articleB).queryByRole("alert")).toBeNull();
    expect((screen.getByRole("button", { name: "拒绝" }) as HTMLButtonElement).disabled).toBe(true);
    expect(router.state.location.pathname).toBe("/attention/act_iso_b");

    await act(async () => {
      pendingRejects.get("act_iso_b")?.(new ApiError(503, "B failed"));
    });

    await waitFor(() => expect(within(articleB).getByRole("alert").textContent).toContain("B failed"));
    expect((screen.getByRole("button", { name: "拒绝" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("M4: shows standalone owner separately from rule name and links to runID in attention From row", async () => {
    const standaloneAction: AttentionItem = {
      id: "act_from_1",
      bucket: "action",
      kind: "pending_action",
      title: "外发日报消息",
      status: "pending",
      automationID: "auto_daily",
      automationName: "日报",
      runID: "run_daily_99",
      createdAt: "2026-12-20T05:00:00Z",
      updatedAt: "2026-12-20T05:00:00Z",
      pendingAction: {
        id: "act_from_1",
        automationID: "auto_daily",
        runID: "run_daily_99",
        state: "pending",
        toolID: "outbox.send",
        toolTitle: "外发日报消息",
        args: { to: "team" },
        argsDigest: "df1",
        descriptorDigest: "descf1",
        createdAt: "2026-12-20T05:00:00Z",
        updatedAt: "2026-12-20T05:00:00Z",
      },
    };
    const botAction: AttentionItem = {
      id: "act_from_2",
      bucket: "action",
      kind: "pending_action",
      title: "客服回复确认",
      status: "pending",
      botID: "bot_1",
      botName: "客服助手",
      automationID: "auto_cs",
      automationName: "工单跟进",
      runID: "run_cs_12",
      createdAt: "2026-12-20T05:01:00Z",
      updatedAt: "2026-12-20T05:01:00Z",
      pendingAction: {
        id: "act_from_2",
        automationID: "auto_cs",
        runID: "run_cs_12",
        state: "pending",
        toolID: "outbox.send",
        toolTitle: "客服回复确认",
        args: { to: "vip" },
        argsDigest: "df2",
        descriptorDigest: "descf2",
        createdAt: "2026-12-20T05:01:00Z",
        updatedAt: "2026-12-20T05:01:00Z",
      },
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") {
        return ok({ items: [standaloneAction, botAction], counts: { all: 2, outbox: 0, action: 2, question: 0, attention: 0 } });
      }
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      return ok({ items: [] });
    }) as never);

    const { router } = renderAttentionApp("/attention/act_from_1");
    const fromRow1 = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-attention-from]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(within(fromRow1).getByText("独立规则")).toBeTruthy();
    expect(within(fromRow1).getByText("日报")).toBeTruthy();
    const runLink1 = within(fromRow1).getByRole("link", { name: "查看运行" }) as HTMLAnchorElement;
    expect(runLink1.getAttribute("href")).toBe("/runs/run_daily_99");

    await router.navigate({ to: "/attention/$itemID", params: { itemID: "act_from_2" } });
    const fromRow2 = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-attention-from]");
      expect(el?.textContent).toContain("客服助手");
      return el!;
    });
    expect(within(fromRow2).getByText("客服助手")).toBeTruthy();
    expect(within(fromRow2).getByText("工单跟进")).toBeTruthy();
    expect(fromRow2.querySelector("[data-bot-avatar]")?.className).toContain("size-5");
    const runLink2 = within(fromRow2).getByRole("link", { name: "查看运行" }) as HTMLAnchorElement;
    expect(runLink2.getAttribute("href")).toBe("/runs/run_cs_12");
  });

  it("M9: renders actual execution result summary and reject reason on terminal pending actions", async () => {
    const succeededAct: AttentionItem = {
      id: "act_term_ok",
      bucket: "resolved",
      kind: "pending_action",
      title: "更新合成 Bot 介绍",
      status: "succeeded",
      createdAt: "2026-12-20T05:00:00Z",
      updatedAt: "2026-12-20T05:01:00Z",
      pendingAction: {
        id: "act_term_ok",
        automationID: "auto_1",
        runID: "run_1",
        state: "succeeded",
        toolID: "bot.save",
        toolTitle: "更新合成 Bot 介绍",
        args: { name: "客户成功助手" },
        argsDigest: "dok",
        descriptorDigest: "descok",
        result: { summary: "已更新合成 Bot 介绍" },
        createdAt: "2026-12-20T05:00:00Z",
        updatedAt: "2026-12-20T05:01:00Z",
      },
    };
    const rejectedAct: AttentionItem = {
      id: "act_term_rej",
      bucket: "resolved",
      kind: "pending_action",
      title: "外发测试消息",
      status: "rejected",
      createdAt: "2026-12-20T05:02:00Z",
      updatedAt: "2026-12-20T05:03:00Z",
      pendingAction: {
        id: "act_term_rej",
        automationID: "auto_1",
        runID: "run_2",
        state: "rejected",
        toolID: "outbox.send",
        toolTitle: "外发测试消息",
        args: { to: "team" },
        argsDigest: "drej",
        descriptorDigest: "descrej",
        rejectReason: "收件人范围有误",
        createdAt: "2026-12-20T05:02:00Z",
        updatedAt: "2026-12-20T05:03:00Z",
      },
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") {
        if (init?.params?.query?.bucket === "resolved") {
          return ok({ items: [succeededAct, rejectedAct], pagination: {} });
        }
        return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      }
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      return ok({ items: [] });
    }) as never);

    const { router } = renderAttentionApp("/attention/act_term_ok?bucket=resolved");
    const bannerOk = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-attention-resolved-banner]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(within(bannerOk).getByText("已执行")).toBeTruthy();
    expect(within(bannerOk).getByText("已更新合成 Bot 介绍")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /批准执行/ })).toBeNull();

    await router.navigate({ to: "/attention/$itemID", params: { itemID: "act_term_rej" }, search: { bucket: "resolved" } });
    const bannerRej = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-attention-resolved-banner]");
      expect(el?.textContent).toContain("已拒绝");
      return el!;
    });
    expect(within(bannerRej).getByText("收件人范围有误")).toBeTruthy();
  });
});
