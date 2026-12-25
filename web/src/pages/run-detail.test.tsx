// @vitest-environment jsdom
import { shared } from "@/locales/shared";
import { runsText } from "@/locales/runs";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, afterEach, expect, it, vi } from "vitest";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { client } from "@/lib/api";
import { rawResponse } from "@/lib/workspace-values";
import { wt } from "@/locales/workspace";
import { mockRequest, replyTo } from "@/test/api-fixture";
import { RunTraceSection } from "@/components/runs/run-activity-stream";
import RunDetailPage from "./run-detail";
import OutboxPage from "./outbox";

beforeEach(() => chooseLocale("zh-Hans"));

// The page navigates and the router restores scroll after mounting, which jsdom does not implement.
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

/** runDetail mirrors the fields the page reads; config/result stay minimal. */
function runDetail(overrides: Record<string, unknown> = {}) {
  return {
    id: "run_1",
    automationID: "",
    channelID: "ch_1",
    sessionID: "room",
    originKind: "api",
    status: "succeeded",
    stage: "completed",
    completedSteps: 1,
    totalSteps: 1,
    error: "",
    startedAt: "2026-10-01T09:00:00+08:00",
    finishedAt: "2026-10-01T09:31:00+08:00",
    steps: [],
    stepsPagination: {},
    config: {},
    result: { text: "" },
    ...overrides,
  };
}

function runTrace(id = "run_1", overrides: Record<string, unknown> = {}) {
  return {
    run: {
      id,
      automationID: "",
      channelID: "ch_1",
      sessionID: "room",
      originKind: "api",
      status: "succeeded",
      stage: "completed",
      completedSteps: 1,
      totalSteps: 1,
      error: "",
      originSummary: { originKind: "api" },
      ...(overrides.run as Record<string, unknown> | undefined),
    },
    timeline: (overrides.timeline as unknown[] | undefined) ?? [],
    ...(overrides.artifacts ? { artifacts: overrides.artifacts } : {}),
  };
}

function replyRun(id: string, detail: Record<string, unknown>, trace?: Record<string, unknown>) {
  return mockRequest("GET", (requested) => {
    if (requested === `/api/v1/runs/${id}`) return { data: { code: "ok", data: detail }, response: new Response(null) };
    if (requested === `/api/v1/runs/${id}/trace`) {
      return { data: { code: "ok", data: trace ?? runTrace(id) }, response: new Response(null) };
    }
    throw new Error(`Unexpected GET ${requested}`);
  });
}

/** setup mounts the page behind the /app/runs/$runID route id used by getRouteApi. */
function setup(runID = "run_1", query = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 15_000 } } })) {
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app" });
  const run = createRoute({ getParentRoute: () => app, path: "/runs/$runID", component: RunDetailPage });
  const assistant = createRoute({
    getParentRoute: () => app,
    path: "/assistant",
    validateSearch: (s: Record<string, unknown>) => ({ prompt: typeof s.prompt === "string" ? s.prompt : undefined }),
    component: function AssistantStub() {
      const search = assistant.useSearch();
      return <div data-testid="assistant-prompt">{search.prompt}</div>;
    },
  });
  const attention = createRoute({
    getParentRoute: () => app,
    path: "/attention",
    component: () => <div data-testid="attention-stub">Attention</div>,
  });
  const outbox = createRoute({
    getParentRoute: () => app,
    path: "/outbox",
    validateSearch: (s: Record<string, unknown>) => ({ status: typeof s.status === "string" ? s.status : undefined, outboxID: typeof s.outboxID === "string" ? s.outboxID : undefined }),
    component: OutboxPage,
  });
  const botDetail = createRoute({ getParentRoute: () => app, path: "/bots/$botID", component: () => <div /> });
  const outboxDetail = createRoute({ getParentRoute: () => app, path: "/outbox/$outboxID", component: () => <div /> });
  const attentionDetail = createRoute({ getParentRoute: () => app, path: "/attention/$itemID", component: () => <div /> });
  const workspace = createRoute({
    getParentRoute: () => app,
    path: "/workspace",
    component: () => <div data-testid="workspace-stub">Library</div>,
  });
  const router = createRouter({
    routeTree: root.addChildren([app.addChildren([run, assistant, attention, attentionDetail, outbox, outboxDetail, botDetail, workspace])]),
    history: createMemoryHistory({ initialEntries: [`/runs/${runID}`] }),
  });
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

it.each([
  { limitations: "One source was offline", observed: 4 },
  { text: { nested: true }, limitations: [{ source: "offline" }] },
])("folds raw JSON without formatting mismatched report fields when no report text exists: %j", async (result) => {
  replyRun("run_1", runDetail({ result, config: { oneOff: {} } }));
  setup();
  const rawDetails = await waitFor(() => {
    const el = document.querySelector<HTMLDetailsElement>("[data-run-raw-result]");
    expect(el).not.toBeNull();
    return el!;
  });
  expect(rawDetails.open).toBe(false);
  fireEvent.click(within(rawDetails).getByText("原始结果"));
  expect(rawDetails.querySelector("pre")?.textContent).toBe(JSON.stringify(result));
  expect(screen.queryByText(runsText.limitations)).toBeNull();
  expect(screen.queryByText(shared.techInfo)).toBeNull();
});

it("keeps standard summary results readable without TechInfo or raw JSON when report exists", async () => {
  const result = { summary: "The report summary" };
  replyRun("run_1", runDetail({ insertedRows: 2, result }));
  setup();
  expect(await screen.findByText("The report summary")).toBeTruthy();
  expect(screen.getByText("写入 2 行")).toBeTruthy();
  expect(document.querySelector("[data-run-primary-column] pre")).toBeNull();
  expect(document.querySelector("[data-run-raw-result]")).toBeNull();
  expect(screen.queryByText(shared.techInfo)).toBeNull();
});

it("shows inserted row metrics without a report and preserves zero", async () => {
  replyRun("run_1", runDetail({ insertedRows: 0, result: {} }));
  setup();
  expect(await screen.findByText("写入 0 行")).toBeTruthy();
  expect(screen.queryByText(runsText.noReportText)).toBeNull();
  expect(document.querySelector("[data-run-primary-column] pre")).toBeNull();
});

it("omits raw result block when unified report text is present", async () => {
  const result = { text: "A report", custom: 7 };
  replyRun("run_1", runDetail({ result }));
  setup();
  expect(await screen.findByText("A report")).toBeTruthy();
  expect(document.querySelector("[data-run-raw-result]")).toBeNull();
  expect(screen.queryByText(shared.techInfo)).toBeNull();
});

it("M3: renders collapsed raw result block for structured result.data when no report text exists", async () => {
  const result = { data: { score: 7 } };
  replyRun("run_1", runDetail({ status: "succeeded", result }));
  setup();
  const rawDetails = await waitFor(() => {
    const el = document.querySelector<HTMLDetailsElement>("[data-run-raw-result]");
    expect(el).not.toBeNull();
    return el!;
  });
  expect(rawDetails.open).toBe(false);
  expect(screen.queryByText(runsText.noReportText)).toBeNull();
  fireEvent.click(within(rawDetails).getByText("原始结果"));
  expect(rawDetails.querySelector("pre")?.textContent).toBe(JSON.stringify(result));
});

it("M3: distinguishes explicit {} and null raw results from missing result", async () => {
  replyRun("run_empty_obj", runDetail({ id: "run_empty_obj", status: "succeeded", result: {} }));
  setup("run_empty_obj");
  const objDetails = await waitFor(() => {
    const el = document.querySelector<HTMLDetailsElement>("[data-run-raw-result]");
    expect(el).not.toBeNull();
    return el!;
  });
  expect(objDetails.open).toBe(false);
  expect(screen.queryByText(runsText.noReportText)).toBeNull();
  fireEvent.click(within(objDetails).getByText("原始结果"));
  expect(objDetails.querySelector("pre")?.textContent).toBe("{}");
  cleanup();

  replyRun("run_null_val", runDetail({ id: "run_null_val", status: "succeeded", result: null }));
  setup("run_null_val");
  const nullDetails = await waitFor(() => {
    const el = document.querySelector<HTMLDetailsElement>("[data-run-raw-result]");
    expect(el).not.toBeNull();
    return el!;
  });
  expect(nullDetails.open).toBe(false);
  expect(screen.queryByText(runsText.noReportText)).toBeNull();
  fireEvent.click(within(nullDetails).getByText("原始结果"));
  expect(nullDetails.querySelector("pre")?.textContent).toBe("null");
  cleanup();

  replyRun("run_no_result", runDetail({ id: "run_no_result", status: "succeeded", result: undefined }));
  setup("run_no_result");
  expect(await screen.findByText(runsText.noReportText)).toBeTruthy();
  expect(document.querySelector("[data-run-raw-result]")).toBeNull();
});

it("K2/K3/K6: hides empty report section on failed run without report, exposes unique h1, and differentiates output icons", async () => {
  replyRun(
    "run_failed_k",
    runDetail({
      id: "run_failed_k",
      status: "failed",
      error: "channel offline",
      config: { name: "失败诊断规则", action: { kind: "agent" } },
      result: undefined,
      producedAttention: [
        { kind: "outbox", id: "obx_1", bucket: "outbox", status: "draft", title: "草稿提醒" },
        { kind: "action", id: "act_1", bucket: "action", status: "pending", title: "待批写操作" },
        { kind: "action", id: "act_2", bucket: "attention", status: "uncertain", title: "不确定异常" },
      ],
    }),
  );
  setup("run_failed_k");
  expect(await screen.findByText("channel offline")).toBeTruthy();
  expect(screen.getByRole("heading", { level: 1, name: "失败诊断规则" })).toBeTruthy();
  expect(screen.queryByRole("heading", { name: runsText.reportText })).toBeNull();
  expect(screen.queryByText(runsText.noReportText)).toBeNull();

  const outboxLink = document.querySelector<HTMLElement>('[data-run-attention-link="outbox:obx_1"]')!;
  const actionLink = document.querySelector<HTMLElement>('[data-run-attention-link="action:act_1"]')!;
  const uncertainLink = document.querySelector<HTMLElement>('[data-run-attention-link="action:act_2"]')!;
  expect(outboxLink.querySelector("svg")?.getAttribute("class")).toContain("lucide-send");
  expect(actionLink.querySelector("svg")?.getAttribute("class")).toContain("lucide-shield-alert");
  expect(uncertainLink.querySelector("svg")?.getAttribute("class")).toContain("lucide-triangle-alert");
});

it("M10: cancels queued Run from top bar without inventing queued timestamp, hides progress for unknown totalSteps, and shows progress when totalSteps > 0", async () => {
  replyRun("run_1", runDetail({ status: "queued", startedAt: undefined, finishedAt: undefined, totalSteps: -1, completedSteps: 0 }));
  const post = replyTo("POST", "/api/v1/runs/run_1/cancel", {});
  setup();
  const timingEl = await waitFor(() => {
    const el = document.querySelector<HTMLElement>("[data-run-timing]");
    expect(el).not.toBeNull();
    return el!;
  });
  expect(timingEl.textContent).toBe("排队中");
  expect(document.querySelector("[data-run-progress]")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "取消排队" }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/runs/{runID}/cancel", { params: { path: { runID: "run_1" } } }));

  cleanup();
  replyRun("run_unknown", runDetail({ id: "run_unknown", status: "running", startedAt: "2026-12-20T05:00:00Z", totalSteps: -1, completedSteps: 0 }));
  setup("run_unknown");
  const statusEl = await waitFor(() => {
    const el = document.querySelector<HTMLElement>("[data-run-status-label]");
    expect(el).not.toBeNull();
    return el!;
  });
  expect(statusEl.textContent).toBe("运行中");
  expect(document.querySelector("[data-run-progress]")).toBeNull();
  expect(screen.getByRole("button", { name: "停止运行" })).toBeTruthy();

  cleanup();
  replyRun("run_steps", runDetail({ id: "run_steps", status: "running", startedAt: "2026-12-20T05:00:00Z", totalSteps: 5, completedSteps: 3 }));
  setup("run_steps");
  const statusWithSteps = await waitFor(() => {
    const el = document.querySelector<HTMLElement>("[data-run-status-label]");
    expect(el).not.toBeNull();
    return el!;
  });
  expect(statusWithSteps.textContent).toBe("运行中 · 第 3 / 5 步");
  expect(document.querySelector("[data-run-progress]")?.textContent).toContain("3 / 5 步");
});

it("D-51: shows Rerun button for failed scheduled rule and hides it for failed message rule", async () => {
  const scheduledAuto = {
    id: "auto_cron_1",
    name: "每日日报",
    trigger: "cron",
    cron: "0 9 * * *",
    enabled: true,
    permissionMode: "standard",
    action: { kind: "agent", prompt: "go" },
    sessionRules: [],
    messageFilters: [],
    senders: { allow: [], deny: [] },
    createdAt: "2026-12-19T00:00:00Z",
    updatedAt: "2026-12-19T00:00:00Z",
  };
  const messageAuto = { ...scheduledAuto, id: "auto_msg_1", name: "消息自动回复", trigger: "message", cron: "" };

  mockRequest("GET", (requested) => {
    if (requested === "/api/v1/runs/run_fail_cron") {
      return { data: { code: "ok", data: runDetail({ id: "run_fail_cron", status: "failed", automationID: "auto_cron_1", error: "timeout" }) }, response: new Response(null) };
    }
    if (requested === "/api/v1/runs/run_fail_cron/trace") {
      return { data: { code: "ok", data: runTrace("run_fail_cron", { run: { status: "failed" } }) }, response: new Response(null) };
    }
    if (requested === "/api/v1/automations/auto_cron_1") {
      return { data: { code: "ok", data: scheduledAuto }, response: new Response(null) };
    }
    if (requested === "/api/v1/runs/run_fail_msg") {
      return { data: { code: "ok", data: runDetail({ id: "run_fail_msg", status: "failed", automationID: "auto_msg_1", error: "timeout" }) }, response: new Response(null) };
    }
    if (requested === "/api/v1/runs/run_fail_msg/trace") {
      return { data: { code: "ok", data: runTrace("run_fail_msg", { run: { status: "failed" } }) }, response: new Response(null) };
    }
    if (requested === "/api/v1/automations/auto_msg_1") {
      return { data: { code: "ok", data: messageAuto }, response: new Response(null) };
    }
    if (requested === "/api/v1/runs/run_restarted_9") {
      return { data: { code: "ok", data: runDetail({ id: "run_restarted_9", status: "queued", automationID: "auto_cron_1" }) }, response: new Response(null) };
    }
    if (requested === "/api/v1/runs/run_restarted_9/trace") {
      return { data: { code: "ok", data: runTrace("run_restarted_9", { run: { status: "queued" } }) }, response: new Response(null) };
    }
    return { data: { code: "ok", data: { items: [] } }, response: new Response(null) };
  });
  const postStart = replyTo("POST", "/api/v1/automations/auto_cron_1/runs", { id: "run_restarted_9", status: "queued" });

  const router1 = setup("run_fail_cron");
  const rerunBtn = await screen.findByRole("button", { name: "重新运行" });
  fireEvent.click(rerunBtn);
  await waitFor(() => expect(postStart).toHaveBeenCalledTimes(1));
  await waitFor(() => expect(router1.state.location.pathname).toBe("/runs/run_restarted_9"));

  cleanup();
  setup("run_fail_msg");
  await screen.findByText("timeout");
  expect(screen.queryByRole("button", { name: "重新运行" })).toBeNull();
});

it("keeps a refused run delete on the named object", async () => {
  replyRun("run_1", runDetail({ status: "succeeded" }));
  const remove = mockRequest("DELETE", () => ({ response: new Response(null, { status: 403 }), error: { message: "Run deletion forbidden" } }));
  setup();
  fireEvent.keyDown(await screen.findByRole("button", { name: wt("ShellPageActions") }), { key: "ArrowDown" });
  fireEvent.click(await screen.findByRole("menuitem", { name: runsText.delete }));
  const dialog = within(await screen.findByRole("alertdialog", { name: formatMessage(runsText.deleteRunTitle, { title: runsText.runs }) }));
  await act(async () => { fireEvent.click(dialog.getByRole("button", { name: runsText.deleteRun })); });
  expect(dialog.queryByRole("alert")?.textContent).toBe("Run deletion forbidden");
  fireEvent.click(dialog.getByRole("button", { name: shared.cancel }));
  expect(remove).toHaveBeenCalledTimes(1);
});

it("shows the installed function output from the requested Run", async () => {
  const get = replyRun("run_1", runDetail({result: {text: "Fictional function output"}}));
  setup();
  expect(await screen.findByText("Fictional function output")).toBeTruthy();
  expect(get).toHaveBeenCalledWith("/api/v1/runs/{runID}", { ...rawResponse, params: { path: { runID: "run_1" } } });
});

it("renders clean borderless single-flow layout without debug-in-Chat button, unified activity stream with cache% telemetry, and auto-expanded failures", async () => {
  replyRun(
    "run_trace",
    runDetail({
      id: "run_trace",
      automationID: "tsk_sales",
      originKind: "message",
      status: "failed",
      config: { name: "冷场跟进", action: { kind: "script" } },
      result: undefined,
    }),
    runTrace("run_trace", {
      run: {
        automationID: "tsk_sales",
        originKind: "message",
        status: "failed",
        originSummary: {
          originKind: "message",
          automationID: "tsk_sales",
          automationName: "冷场跟进",
          actionKind: "script",
          channelID: "ch_1",
          channelName: "Mattermost",
          sessionID: "sess_1",
          sessionName: "VIP 客户群",
          senderName: "张总",
          messageSnippet: "报价单发一下",
        },
      },
      timeline: [
        {
          id: "call_root",
          kind: "script_call",
          name: "script",
          status: "succeeded",
          durationMs: 420,
          input: { trigger: "message" },
          output: { ok: true },
        },
        {
          id: "call_llm",
          parentID: "call_root",
          kind: "llm",
          name: "llm.generate",
          status: "succeeded",
          durationMs: 280,
          usage: { input: 100, cacheRead: 70, output: 50, total: 150 },
          input: { prompt: "classify" },
          output: { text: "urgent" },
        },
        {
          id: "call_fail",
          parentID: "call_root",
          kind: "tool",
          name: "channel.message.send",
          status: "failed",
          durationMs: 12,
          input: { sessionID: "sess_1" },
          error: "channel offline",
        },
        {
          id: "llm_final",
          parentID: "call_root",
          kind: "llm",
          name: "gpt-test",
          status: "succeeded",
          durationMs: 190,
          usage: { input: 200, cacheRead: 160, output: 40, total: 240 },
          output: [{ role: "assistant", parts: [{ type: "text", text: "任务结束，发送通道暂时不可用。" }] }],
        },
      ],
    }),
  );

  setup("run_trace");

  const layout = await waitFor(() => {
    const el = document.querySelector('[data-run-layout="single-flow"]');
    expect(el).not.toBeNull();
    return el!;
  });
  expect(layout.className).toContain("max-w-(--doc-width)");
  expect(layout.className).toContain("box-content");
  expect(layout.className).not.toContain("max-w-[760px]");
  expect(layout.className).not.toContain("w-full");
  const failedSummaryToggle = document.querySelector("[data-activity-toggle]")!;
  expect(failedSummaryToggle.getAttribute("data-activity-status")).toBe("failed");
  expect(failedSummaryToggle.querySelector("svg.text-destructive")).not.toBeNull();
  expect(document.querySelector('[data-run-layout="two-column"]')).toBeNull();
  expect(document.querySelector("[data-run-sidebar]")).toBeNull();
  expect(screen.queryByRole("tab")).toBeNull();
  expect(screen.queryByText("调试详情")).toBeNull();
  expect(screen.queryByText("原始轨迹")).toBeNull();
  expect(screen.queryByText(/Chat 中调试/)).toBeNull();

  const originCard = screen.getByRole("region", { name: runsText.originCard });
  expect(screen.getByRole("heading", { name: "冷场跟进" })).toBeTruthy();
  expect(within(originCard).getByText(/Mattermost · VIP 客户群/)).toBeTruthy();
  expect(within(originCard).getByText(/张总/)).toBeTruthy();
  expect(within(originCard).getByText(/报价单发一下/)).toBeTruthy();

  const failCapsule = document.querySelector('[data-activity-node="call_fail"]') as HTMLElement;
  const llmCapsule = document.querySelector('[data-activity-node="call_llm"]') as HTMLElement;
  const finalStep = document.querySelector('[data-activity-node="llm_final"]') as HTMLElement;
  expect(within(failCapsule).getByRole("alert").textContent).toBe("channel offline");
  expect(failCapsule.querySelector("pre")?.textContent).toContain("sess_1");
  expect(document.body.textContent).not.toMatch(/\btok\b|tokens/i);

  expect(within(llmCapsule).queryByText(/urgent/)).toBeNull();
  fireEvent.click(within(llmCapsule).getByRole("button"));
  expect(within(llmCapsule).getByText(/urgent/)).toBeTruthy();
  expect(document.body.textContent).not.toMatch(/\btok\b|tokens/i);

  fireEvent.click(within(finalStep).getByRole("button"));
  expect(document.body.textContent).not.toMatch(/\btok\b|tokens/i);
});

it("unifies the report body with the primary Library document, shows artifacts strip, and renders Chat-style activity stream", async () => {
  replyRun(
    "run_analyze",
    runDetail({
      id: "run_analyze",
      status: "succeeded",
      config: { name: "Analyze Summary · 产品出海交流群", action: { kind: "agent" } },
      result: { text: "已完成分析，报告见 /collections/Discord/产品出海交流群/2026-12-08_分析报告" },
    }),
    runTrace("run_analyze", {
      run: {
        status: "succeeded",
        originSummary: {
          originKind: "api",
          automationName: "Analyze Summary · 产品出海交流群",
          actionKind: "agent",
        },
      },
      artifacts: [
        {
          kind: "table",
          nodeID: "node_tbl_1",
          path: "/collections/Discord/产品出海交流群/核心议题与痛点",
          name: "核心议题与痛点",
          rowCount: 19,
        },
        {
          kind: "document",
          nodeID: "node_report_1",
          path: "/collections/Discord/产品出海交流群/2026-12-08_分析报告",
          name: "2026-12-08_分析报告",
          isPrimary: true,
          content: "# 产品出海交流群深度分析报告\n\n## 核心结论\n- 本周共沉淀 19 条高价值出海痛点与解决方案。",
        },
      ],
      timeline: [
        { id: "turn_1", kind: "agent_turn", name: "agent", status: "succeeded" },
        {
          id: "llm_shell",
          parentID: "turn_1",
          kind: "llm",
          name: "gpt-test",
          status: "succeeded",
          durationMs: 1450,
          usage: { input: 1000, cacheRead: 600, output: 200, total: 1200 },
          input: { messages: [{ role: "user", text: "Analyze group" }] },
          output: [{ role: "assistant", parts: [{ type: "tool_call", id: "c1" }] }],
        },
        { id: "s1", parentID: "llm_shell", kind: "tool", name: "search", status: "succeeded", durationMs: 12, input: { arguments: { q: "table" } } },
        { id: "s2", parentID: "llm_shell", kind: "tool", name: "search", status: "succeeded", durationMs: 18, input: { arguments: { q: "doc" } } },
        {
          id: "t_search",
          parentID: "llm_shell",
          kind: "tool",
          name: "doc.search",
          status: "succeeded",
          durationMs: 45,
          input: { arguments: { q: "产品出海交流群" } },
        },
        {
          id: "t_create",
          parentID: "llm_shell",
          kind: "tool",
          name: "table.create",
          status: "succeeded",
          durationMs: 80,
          input: { arguments: { table: "/collections/Discord/产品出海交流群/核心议题与痛点", fields: [{ name: "主题" }, { name: "分类" }, { name: "相关人物" }, { name: "结论" }, { name: "message" }] } },
        },
        {
          id: "t_map",
          parentID: "llm_shell",
          kind: "tool",
          name: "analyze.map",
          status: "succeeded",
          durationMs: 59000,
          input: { arguments: { table: "/collections/Discord/产品出海交流群/核心议题与痛点" } },
          output: [{ role: "tool", parts: [{ type: "text", text: JSON.stringify({ stats: { totalChunks: 2, succeededChunks: 2 }, insertedRows: 19, updatedRows: 0 }) }] }],
        },
        {
          id: "chunk_1",
          parentID: "t_map",
          kind: "step",
          name: "analyze.map/chunk_1_2",
          status: "succeeded",
          durationMs: 22900,
          input: { parentID: "t_map", chunkIndex: 1, totalChunks: 2 },
          output: { chunkIndex: 1, itemCount: 10, summary: "支付通道费率讨论" },
        },
        {
          id: "chunk_2",
          parentID: "t_map",
          kind: "step",
          name: "analyze.map/chunk_2_2",
          status: "succeeded",
          durationMs: 18400,
          input: { parentID: "t_map", chunkIndex: 2, totalChunks: 2 },
          output: { chunkIndex: 2, itemCount: 9, summary: "冷启动增长策略" },
        },
        {
          id: "t_write",
          parentID: "llm_shell",
          kind: "tool",
          name: "doc.write",
          status: "succeeded",
          durationMs: 32,
          input: { arguments: { path: "/collections/Discord/产品出海交流群/2026-12-08_分析报告", content: "..." } },
        },
      ],
    }),
  );

  setup("run_analyze");

  const outputsSection = await screen.findByRole("region", { name: runsText.outputsCard });
  expect(within(outputsSection).getByText("核心议题与痛点")).toBeTruthy();
  expect(within(outputsSection).getByText("+19 行")).toBeTruthy();
  expect(within(outputsSection).getByText("2026-12-08_分析报告")).toBeTruthy();
  expect(within(outputsSection).getByText(runsText.primaryReportBadge)).toBeTruthy();

  const reportBullet = await screen.findByText(/本周共沉淀 19 条高价值出海痛点与解决方案/);
  expect(reportBullet).toBeTruthy();
  const primarySection = document.querySelector("[data-run-primary-column]") as HTMLElement;
  const reportContainer = Array.from(primarySection.children).find((el) => el.contains(reportBullet)) as HTMLElement;
  expect(reportContainer).toBeTruthy();
  expect(reportContainer.className).not.toContain("border");
  expect(reportContainer.className).not.toContain("rounded-lg");
  expect(reportContainer.className).not.toContain("bg-background");
  expect(screen.getByRole("link", { name: runsText.openInLibrary })).toBeTruthy();
  const summaryHeading = screen.getByRole("heading", { name: runsText.executionSummary });
  expect(within(summaryHeading.parentElement!).getByText(/已完成分析，报告见/)).toBeTruthy();
  const clickableSummaryPath = within(summaryHeading.parentElement!).getByRole("link", {
    name: "/collections/Discord/产品出海交流群/2026-12-08_分析报告",
  });
  expect(clickableSummaryPath.getAttribute("href")).toContain("/workspace?path=");

  const processToggle = document.querySelector("[data-activity-toggle]") as HTMLButtonElement;
  expect(processToggle).not.toBeNull();
  expect(processToggle.getAttribute("aria-expanded")).toBe("false");
  expect(processToggle.textContent).toContain(runsText.executionProcess);
  expect(document.querySelector('[data-activity-node="llm_shell"]')).toBeNull();

  fireEvent.click(processToggle);
  expect(processToggle.getAttribute("aria-expanded")).toBe("true");

  const llmTurn = document.querySelector('[data-activity-node="llm_shell"]') as HTMLElement | null;
  expect(llmTurn).not.toBeNull();
  expect(llmTurn!.textContent).toContain("模型调用 1 个工具");
  expect(llmTurn!.textContent).toContain("gpt-test");
  expect(llmTurn!.textContent).not.toMatch(/tok|tokens/i);
  expect(llmTurn!.textContent).toContain("1.4s");
  expect(within(llmTurn!).queryByText(/Analyze group/)).toBeNull();
  fireEvent.click(within(llmTurn!).getByRole("button"));
  expect(within(llmTurn!).getByText(/Analyze group/)).toBeTruthy();
  expect(document.body.textContent).not.toMatch(/\btok\b|tokens/i);

  expect(document.querySelector('[data-activity-search-group]')?.textContent).toContain("工具发现 · 共 2 次检索");
  expect(document.querySelector('[data-activity-node="t_search"]')?.textContent).toContain("搜索资料库");
  expect(document.querySelector('[data-activity-node="t_create"]')?.textContent).toContain("核心议题与痛点（5 列）");
  expect(document.querySelector('[data-activity-node="t_map"]')?.textContent).toContain("2/2 分片 · 写入 19 条");

  const chunkBtn = document.querySelector('[data-activity-chunk="chunk_1"]')!;
  expect(chunkBtn.textContent).toContain("分片 1/2");
  fireEvent.click(chunkBtn);
  expect(screen.getByText(/支付通道费率讨论/)).toBeTruthy();
});

it("keeps empty primary Library report as empty report with Open in Library link and keeps reply in execution summary (M9)", async () => {
  replyRun(
    "run_empty_report",
    runDetail({
      id: "run_empty_report",
      status: "succeeded",
      config: { name: "空报告测试", action: { kind: "agent" } },
      result: { text: "收尾执行说明：已写入资料库。" },
    }),
    runTrace("run_empty_report", {
      run: { status: "succeeded", originSummary: { originKind: "api", automationName: "空报告测试", actionKind: "agent" } },
      artifacts: [
        {
          kind: "document",
          nodeID: "node_empty_1",
          path: "/collections/Discord/群/空报告",
          name: "空报告",
          isPrimary: true,
          content: "",
        },
      ],
      timeline: [],
    }),
  );

  setup("run_empty_report");

  const openLink = await screen.findByRole("link", { name: runsText.openInLibrary });
  expect(openLink.getAttribute("href")).toContain("/workspace");
  expect(openLink.getAttribute("href")).toContain("nodeID=node_empty_1");
  expect(screen.getByText(runsText.noReportText)).toBeTruthy();
  const summaryHeading = screen.getByRole("heading", { name: runsText.executionSummary });
  expect(within(summaryHeading.parentElement!).getByText(/收尾执行说明/)).toBeTruthy();
});

it("rewrites Library relative paths and bound links inside the primary report to in-app /workspace routes preserving row IDs (M10)", async () => {
  replyRun(
    "run_links",
    runDetail({
      id: "run_links",
      status: "succeeded",
      config: { name: "链接跳转测试", action: { kind: "agent" } },
      result: { text: "done" },
    }),
    runTrace("run_links", {
      run: { status: "succeeded", originSummary: { originKind: "api", automationName: "链接跳转测试", actionKind: "agent" } },
      artifacts: [
        {
          kind: "document",
          nodeID: "node_rep_links",
          path: "/collections/report",
          name: "report",
          isPrimary: true,
          content: "查看 [打开业务表](/collections/topics) 与 [定位某行](/collections/topics#row_42) 以及 [相对路径](/collections/notes)。",
          links: [
            { input: "morning://files/node_tbl_topics", reference: "morning://files/node_tbl_topics", path: "/collections/topics", state: "resolved" },
            { input: "morning://tables/node_tbl_topics/rows/row_42", reference: "morning://tables/node_tbl_topics/rows/row_42", path: "/collections/topics#row_42", state: "resolved" },
          ],
        },
      ],
      timeline: [],
    }),
  );

  setup("run_links");

  const tableLink = await screen.findByRole("link", { name: "打开业务表" });
  expect(tableLink.getAttribute("href")).toBe("/workspace?nodeID=node_tbl_topics");

  const rowLink = screen.getByRole("link", { name: "定位某行" });
  expect(rowLink.getAttribute("href")).toBe("/workspace?nodeID=node_tbl_topics&row=row_42");

  const pathLink = screen.getByRole("link", { name: "相对路径" });
  expect(pathLink.getAttribute("href")).toBe("/workspace?path=%2Fcollections%2Fnotes");
});

it("auto-expands failed search groups and failed analyze.map chunks on failed runs including live polling transition (M11)", async () => {
  replyRun(
    "run_failures",
    runDetail({ id: "run_failures", status: "failed", config: { name: "失败展开测试", action: { kind: "agent" } } }),
    runTrace("run_failures", {
      run: { status: "failed", originSummary: { originKind: "api", automationName: "失败展开测试", actionKind: "agent" } },
      timeline: [
        { id: "s_fail", kind: "tool", name: "search", status: "failed", durationMs: 10, error: "tool discovery fixture failure" },
        { id: "s_ok", kind: "tool", name: "search", status: "succeeded", durationMs: 12, input: { arguments: { q: "doc" } } },
        {
          id: "t_map_partial",
          kind: "tool",
          name: "analyze.map",
          status: "succeeded",
          durationMs: 1000,
          input: { arguments: { table: "/collections/t" } },
          output: { stats: { totalChunks: 2, succeededChunks: 1, failedChunks: 1 }, insertedRows: 3 },
        },
        {
          id: "c_ok",
          parentID: "t_map_partial",
          kind: "step",
          name: "analyze.map/chunk_1_2",
          status: "succeeded",
          input: { parentID: "t_map_partial", chunkIndex: 1, totalChunks: 2 },
          output: { chunkIndex: 1, itemCount: 3, summary: "ok chunk" },
        },
        {
          id: "c_fail",
          parentID: "t_map_partial",
          kind: "step",
          name: "analyze.map/chunk_2_2",
          status: "failed",
          error: "chunk 2 upstream timeout",
          input: { parentID: "t_map_partial", chunkIndex: 2, totalChunks: 2 },
        },
      ],
    }),
  );

  setup("run_failures");

  expect(await screen.findByText("tool discovery fixture failure")).toBeTruthy();
  expect(screen.getByText("chunk 2 upstream timeout")).toBeTruthy();
  const mapPartialNode = document.querySelector('[data-activity-node="t_map_partial"]') as HTMLElement;
  expect(within(mapPartialNode).getByText(/chunkIndex/)).toBeTruthy();

  cleanup();
  const runningNodes = [
    {
      id: "t_map_live",
      kind: "tool" as const,
      name: "analyze.map",
      status: "running",
      input: { arguments: { table: "/collections/t" } },
    },
    {
      id: "c_live_1",
      parentID: "t_map_live",
      kind: "step" as const,
      name: "analyze.map/chunk_1_2",
      status: "running",
      input: { parentID: "t_map_live", chunkIndex: 1, totalChunks: 2 },
    },
  ];
  const view = render(<RunTraceSection nodes={runningNodes} runStatus="running" />);
  expect(screen.queryByRole("alert")).toBeNull();
  view.rerender(
    <RunTraceSection
      runStatus="failed"
      nodes={[
        runningNodes[0],
        { ...runningNodes[1], status: "failed", error: "polled chunk failure" },
      ]}
    />,
  );
  expect(screen.getByRole("alert").textContent).toBe("polled chunk failure");
});

it("shows green Check on outer summary and keeps intermediate failed tool steps collapsed by default on succeeded Runs", async () => {
  replyRun(
    "run_recovered",
    runDetail({
      id: "run_recovered",
      status: "succeeded",
      config: { name: "恢复型工具错误测试", action: { kind: "agent" } },
      result: { text: "已完成分析。" },
    }),
    runTrace("run_recovered", {
      run: {
        status: "succeeded",
        originSummary: { originKind: "api", automationName: "恢复型工具错误测试", actionKind: "agent" },
      },
      artifacts: [
        {
          kind: "document",
          nodeID: "node_rep_ok",
          path: "/collections/dc/group/report",
          name: "report",
          isPrimary: true,
          content: "# 分析完成\n\n一切顺利。",
        },
      ],
      timeline: [
        {
          id: "t_read_miss",
          kind: "tool",
          name: "doc.read",
          status: "failed",
          durationMs: 14,
          input: { arguments: { path: "/collections/dc/group/ANALYZE" } },
          error: "not_found: ANALYZE does not exist yet",
        },
        { id: "s_miss", kind: "tool", name: "search", status: "failed", durationMs: 8, error: "transient search miss" },
        { id: "s_hit", kind: "tool", name: "search", status: "succeeded", durationMs: 9, input: { arguments: { q: "doc" } } },
        {
          id: "t_write_ok",
          kind: "tool",
          name: "doc.write",
          status: "succeeded",
          durationMs: 25,
          input: { arguments: { path: "/collections/dc/group/ANALYZE" } },
        },
      ],
    }),
  );

  setup("run_recovered");

  const toggle = await waitFor(() => {
    const el = document.querySelector("[data-activity-toggle]") as HTMLButtonElement | null;
    expect(el).not.toBeNull();
    return el!;
  });
  expect(toggle.getAttribute("data-activity-status")).toBe("succeeded");
  expect(toggle.querySelector("svg.text-success")).not.toBeNull();
  expect(toggle.querySelector("svg.text-destructive")).toBeNull();

  fireEvent.click(toggle);

  const failedStep = document.querySelector('[data-activity-node="t_read_miss"]') as HTMLElement;
  expect(failedStep).not.toBeNull();
  expect(failedStep.querySelector("svg.text-destructive")).not.toBeNull();
  const failedStepBtn = within(failedStep).getByRole("button");
  expect(failedStepBtn.getAttribute("aria-expanded")).toBe("false");
  expect(screen.queryByText("not_found: ANALYZE does not exist yet")).toBeNull();

  const searchGroup = document.querySelector("[data-activity-search-group]") as HTMLElement;
  expect(within(searchGroup).getByRole("button").getAttribute("aria-expanded")).toBe("false");
  expect(screen.queryByText("transient search miss")).toBeNull();

  fireEvent.click(failedStepBtn);
  expect(failedStepBtn.getAttribute("aria-expanded")).toBe("true");
  expect(within(failedStep).getByRole("alert").textContent).toBe("not_found: ANALYZE does not exist yet");
});

it("hides report section heading and empty report placeholder completely while a Run is active without report", async () => {
  replyRun(
    "run_active_no_report",
    runDetail({
      id: "run_active_no_report",
      status: "running",
      finishedAt: undefined,
      config: { name: "进行中无报告占位测试", action: { kind: "agent" } },
      result: undefined,
    }),
    runTrace("run_active_no_report", {
      run: {
        status: "running",
        originSummary: { originKind: "api", automationName: "进行中无报告占位测试", actionKind: "agent" },
      },
      timeline: [
        {
          id: "step_running",
          kind: "tool",
          name: "message.read",
          status: "running",
          startedAt: "2026-12-09T12:00:08Z",
        },
      ],
    }),
  );

  setup("run_active_no_report");

  await waitFor(() => {
    expect(document.querySelector('[data-activity-node="step_running"]')).not.toBeNull();
  });
  expect(document.querySelector("[data-run-primary-column]")).toBeNull();
  expect(screen.queryByRole("heading", { name: runsText.reportText })).toBeNull();
  expect(screen.queryByText(runsText.noReportText)).toBeNull();
});

it("hides report heading and primary column while a Run is active even when trace exposes an empty primary document artifact", async () => {
  replyRun(
    "run_active_empty_primary",
    runDetail({
      id: "run_active_empty_primary",
      status: "running",
      finishedAt: undefined,
      config: { name: "进行中空主文档测试", action: { kind: "agent" } },
      result: undefined,
    }),
    runTrace("run_active_empty_primary", {
      run: {
        status: "running",
        originSummary: { originKind: "api", automationName: "进行中空主文档测试", actionKind: "agent" },
      },
      artifacts: [
        {
          kind: "document",
          isPrimary: true,
          path: "/collections/group/ANALYZE",
          nodeID: "node_analyze",
        },
      ],
      timeline: [
        {
          id: "step_map_running",
          kind: "tool",
          name: "analyze.map",
          status: "running",
          startedAt: "2026-12-09T12:00:08Z",
        },
      ],
    }),
  );

  setup("run_active_empty_primary");

  await waitFor(() => {
    expect(document.querySelector('[data-activity-node="step_map_running"]')).not.toBeNull();
  });
  expect(screen.queryByRole("heading", { name: runsText.reportText })).toBeNull();
  expect(document.querySelector("[data-run-primary-column]")).toBeNull();
  expect(screen.queryByRole("link", { name: runsText.openInLibrary })).toBeNull();
});

it("shows accurate semantic labels for extract-only analyze.map, running chunk totals, and table.create ops (M12)", async () => {
  replyRun(
    "run_labels",
    runDetail({ id: "run_labels", status: "running", config: { name: "语义标签测试", action: { kind: "agent" } } }),
    runTrace("run_labels", {
      run: { status: "running", originSummary: { originKind: "api", automationName: "语义标签测试", actionKind: "agent" } },
      timeline: [
        {
          id: "map_mem",
          kind: "tool",
          name: "analyze.map",
          status: "succeeded",
          input: { arguments: { prompt: "extract only" } },
          output: { stats: { totalChunks: 1, succeededChunks: 1, extractedItems: 3 }, items: [{}, {}, {}] },
        },
        {
          id: "map_running",
          kind: "tool",
          name: "analyze.map",
          status: "running",
          input: { arguments: { table: "/collections/topics" } },
        },
        { id: "rc1", parentID: "map_running", kind: "step", name: "analyze.map/chunk_1_10", status: "succeeded", input: { parentID: "map_running", chunkIndex: 1, totalChunks: 10 } },
        { id: "rc2", parentID: "map_running", kind: "step", name: "analyze.map/chunk_2_10", status: "succeeded", input: { parentID: "map_running", chunkIndex: 2, totalChunks: 10 } },
        { id: "rc3", parentID: "map_running", kind: "step", name: "analyze.map/chunk_3_10", status: "succeeded", input: { parentID: "map_running", chunkIndex: 3, totalChunks: 10 } },
        { id: "rc4", parentID: "map_running", kind: "step", name: "analyze.map/chunk_4_10", status: "succeeded", input: { parentID: "map_running", chunkIndex: 4, totalChunks: 10 } },
        {
          id: "tbl_drop",
          kind: "tool",
          name: "table.create",
          status: "succeeded",
          input: { arguments: { op: "drop", table: "/collections/obsolete" } },
        },
        {
          id: "tbl_settings",
          kind: "tool",
          name: "table.create",
          status: "succeeded",
          input: { arguments: { op: "settings", table: "/collections/topics" } },
        },
      ],
    }),
  );

  setup("run_labels");

  const memNode = await waitFor(() => {
    const el = document.querySelector('[data-activity-node="map_mem"]');
    expect(el).not.toBeNull();
    return el!;
  });
  expect(memNode.textContent).toContain("提取 3 条");
  expect(memNode.textContent).not.toContain("写入 3 条");

  const runningNode = document.querySelector('[data-activity-node="map_running"]')!;
  expect(runningNode.textContent).toContain("4/10 分片");

  const dropNode = document.querySelector('[data-activity-node="tbl_drop"]')!;
  expect(dropNode.textContent).toContain("删除数据表");
  expect(dropNode.textContent).not.toContain("创建数据表");

  const settingsNode = document.querySelector('[data-activity-node="tbl_settings"]')!;
  expect(settingsNode.textContent).toContain("更新表设置");
  expect(settingsNode.textContent).not.toContain("创建数据表");
});

it("renders primary report with unified document Markdown and EntityMentionChip from artifact refs without triggering detail fetches", async () => {
  const aliceURI = "morning://channels/ch_1/contacts/u_alice";
  const getSpy = replyRun(
    "run_chips",
    runDetail({
      id: "run_chips",
      status: "succeeded",
      config: { name: "报告实体芯片测试", action: { kind: "agent" } },
      result: { text: "完成", steps: 2, usage: { input: 500, cacheRead: 250, output: 100, total: 600 } },
    }),
    runTrace("run_chips", {
      run: { status: "succeeded", originSummary: { originKind: "api", automationName: "报告实体芯片测试", actionKind: "agent" } },
      artifacts: [
        {
          kind: "document",
          nodeID: "node_rep_chips",
          path: "/collections/chips-report",
          name: "chips-report",
          isPrimary: true,
          content: `# 摘要\n\n负责人 ${aliceURI} 跟进中。`,
          refs: {
            identities: {
              [aliceURI]: { kind: "contact", name: "Alice Chen", channelID: "ch_1", sourceID: "u_alice" },
            },
          },
        },
      ],
      timeline: [],
    }),
  );

  setup("run_chips");

  const chipLink = await screen.findByRole("link", { name: "Alice Chen" });
  expect(chipLink.closest('[data-mention-kind="identity"]')).not.toBeNull();
  expect(document.querySelector("article.prose-document")).not.toBeNull();
  expect(document.querySelector("[data-run-primary-column] pre")).toBeNull();
  for (const [path] of getSpy.mock.calls) {
    expect(path).not.toBe("/api/v1/identities/detail");
  }
});

it("M1: trusts authoritative run.insertedRows and run.usage over spoofed business JSON and preserves array return values", async () => {
  replyRun(
    "run_spoof",
    runDetail({
      id: "run_spoof",
      status: "succeeded",
      insertedRows: 1,
      usage: { input: 20, cacheRead: 10, output: 10, total: 30 },
      config: { name: "防伪造脚本", action: { kind: "script" } },
      result: {
        note: "kept-business-field",
        insertedRows: 999,
        usage: { input: 999, output: 999, total: 1998 },
      },
    }),
    runTrace("run_spoof", {
      run: {
        status: "succeeded",
        insertedRows: 1,
        usage: { input: 20, cacheRead: 10, output: 10, total: 30 },
        originSummary: { originKind: "api", automationName: "防伪造脚本", actionKind: "script" },
      },
      timeline: [],
    }),
  );

  setup("run_spoof");

  expect(await screen.findByText("写入 1 行")).toBeTruthy();
  expect(screen.queryByText("写入 999 行")).toBeNull();
  expect(screen.getByRole("region", { name: runsText.originCard }).textContent).not.toMatch(/tokens|1998/i);
  expect(document.body.textContent).not.toMatch(/tokens/i);
  const rawDetails1 = document.querySelector<HTMLDetailsElement>("[data-run-raw-result]")!;
  expect(rawDetails1.open).toBe(false);
  fireEvent.click(within(rawDetails1).getByText("原始结果"));
  expect(rawDetails1.querySelector("pre")?.textContent).toContain("kept-business-field");

  cleanup();
  replyRun(
    "run_array",
    runDetail({
      id: "run_array",
      status: "succeeded",
      insertedRows: 2,
      usage: { input: 12, output: 8, total: 20 },
      config: { name: "数组返回脚本", action: { kind: "script" } },
      result: ["item-a", "item-b"],
    }),
    runTrace("run_array", {
      run: {
        status: "succeeded",
        insertedRows: 2,
        usage: { input: 12, output: 8, total: 20 },
        originSummary: { originKind: "api", automationName: "数组返回脚本", actionKind: "script" },
      },
      timeline: [],
    }),
  );
  setup("run_array");

  expect(await screen.findByText("写入 2 行")).toBeTruthy();
  const rawDetails2 = document.querySelector<HTMLDetailsElement>("[data-run-raw-result]")!;
  expect(rawDetails2.open).toBe(false);
  fireEvent.click(within(rawDetails2).getByText("原始结果"));
  expect(rawDetails2.querySelector("pre")?.textContent).toBe('["item-a","item-b"]');
});

it("resolves bare morning:// URIs in fallback result.text reports via POST /api/v1/refs without extra fetches when primaryReport.refs already covers them", async () => {
  const groupURI = "morning://channels/ch_1/groups/group_research";
  const aliceURI = "morning://channels/ch_1/contacts/u_alice";

  replyRun(
    "run_fallback_refs",
    runDetail({
      id: "run_fallback_refs",
      status: "succeeded",
      config: { name: "Fallback Report Refs", action: { kind: "agent" } },
      result: { text: `The group reference is ${groupURI}.` },
    }),
    runTrace("run_fallback_refs", {
      run: { status: "succeeded", originSummary: { originKind: "api", automationName: "Fallback Report Refs", actionKind: "agent" } },
      artifacts: [],
      timeline: [],
    }),
  );
  const postRefs = replyTo("POST", "/api/v1/refs", {
    identities: {
      [groupURI]: { kind: "group", name: "Research Circle", channelID: "ch_1", sourceID: "group_research" },
    },
  });

  setup("run_fallback_refs");

  const resolvedLink = await screen.findByRole("link", { name: "Research Circle" });
  expect(resolvedLink.closest('[data-mention-kind="identity"]')).not.toBeNull();
  expect(screen.queryByText(groupURI)).toBeNull();
  expect(postRefs).toHaveBeenCalledExactlyOnceWith("/api/v1/refs", expect.objectContaining({
    body: { uris: [groupURI] },
  }));

  cleanup();
  vi.restoreAllMocks();

  replyRun(
    "run_covered_refs",
    runDetail({
      id: "run_covered_refs",
      status: "succeeded",
      config: { name: "Covered Primary Report Refs", action: { kind: "agent" } },
      result: { text: `Summary for ${aliceURI}.` },
    }),
    runTrace("run_covered_refs", {
      run: { status: "succeeded", originSummary: { originKind: "api", automationName: "Covered Primary Report Refs", actionKind: "agent" } },
      artifacts: [
        {
          kind: "document",
          nodeID: "node_rep_covered",
          path: "/collections/covered-report",
          name: "covered-report",
          isPrimary: true,
          content: `Owner: ${aliceURI}`,
          refs: {
            identities: {
              [aliceURI]: { kind: "contact", name: "Alice Chen", channelID: "ch_1", sourceID: "u_alice" },
            },
          },
        },
      ],
      timeline: [],
    }),
  );
  const postSpy = vi.spyOn(client, "POST");

  setup("run_covered_refs");

  const coveredLinks = await screen.findAllByRole("link", { name: "Alice Chen" });
  expect(coveredLinks).toHaveLength(2);
  expect(postSpy).not.toHaveBeenCalled();
});

it("shows live spinning feedback, Model thinking label, and live ticking duration while a Run is active", async () => {
  vi.useFakeTimers();
  const baseTime = new Date("2026-12-09T12:00:10Z");
  vi.setSystemTime(baseTime);

  try {
    replyRun(
      "run_live",
      runDetail({
        id: "run_live",
        status: "running",
        startedAt: "2026-12-09T12:00:05Z",
        finishedAt: undefined,
        config: { name: "实时运行测试", action: { kind: "agent" } },
        result: undefined,
      }),
      runTrace("run_live", {
        run: {
          status: "running",
          startedAt: "2026-12-09T12:00:05Z",
          originSummary: { originKind: "api", automationName: "实时运行测试", actionKind: "agent" },
        },
        timeline: [
          {
            id: "llm_active",
            kind: "llm",
            name: "gpt-live",
            status: "running",
            startedAt: "2026-12-09T12:00:08Z",
            durationMs: 0,
          },
        ],
      }),
    );

    setup("run_live");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    const llmRow = document.querySelector('[data-activity-node="llm_active"]') as HTMLElement;
    expect(llmRow).not.toBeNull();
    expect(llmRow.textContent).toContain(runsText.toolLlmThinking);
    expect(llmRow.textContent).not.toContain("模型调用 0 个工具");
    expect(llmRow.querySelector(".animate-spin")).not.toBeNull();

    const timingEl = document.querySelector("[data-run-timing]") as HTMLElement;
    expect(timingEl.textContent).toContain("5 秒");
    expect(llmRow.textContent).toContain("2 秒");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(3000);
    });
    expect(timingEl.textContent).toContain("8 秒");
    expect(llmRow.textContent).toContain("5 秒");
  } finally {
    vi.useRealTimers();
  }
});

it("renders compact gap notice with one-click retry failed chunks action and navigates to the continuation run", async () => {
  mockRequest("GET", (requested) => {
    if (requested === "/api/v1/runs/run_gap_1") {
      return {
        data: {
          code: "ok",
          data: runDetail({
            id: "run_gap_1",
            status: "succeeded",
            agentLoopSessionID: "as_gap_1",
            config: { name: "周报分析", action: { kind: "agent" } },
            result: { text: "已完成大部分分片。" },
          }),
        },
        response: new Response(null),
      };
    }
    if (requested === "/api/v1/runs/run_gap_1/trace") {
      return {
        data: {
          code: "ok",
          data: runTrace("run_gap_1", {
            run: {
              status: "succeeded",
              agentLoopSessionID: "as_gap_1",
              gaps: [
                {
                  channelID: "ch_1",
                  sessionID: "room",
                  start: "2026-12-08T10:00:00Z",
                  end: "2026-12-08T12:00:00Z",
                  startMsgID: "m10",
                  endMsgID: "m25",
                  error: "schema stalled on chunk 2",
                },
              ],
              originSummary: { originKind: "api", automationName: "周报分析", actionKind: "agent" },
            },
          }),
        },
        response: new Response(null),
      };
    }
    if (requested === "/api/v1/runs/run_gap_2") {
      return {
        data: {
          code: "ok",
          data: runDetail({
            id: "run_gap_2",
            status: "running",
            continuesRunID: "run_gap_1",
            agentLoopSessionID: "as_gap_1",
            config: { name: "周报分析", action: { kind: "agent" } },
          }),
        },
        response: new Response(null),
      };
    }
    if (requested === "/api/v1/runs/run_gap_2/trace") {
      return {
        data: {
          code: "ok",
          data: runTrace("run_gap_2", {
            run: {
              status: "running",
              continuesRunID: "run_gap_1",
              agentLoopSessionID: "as_gap_1",
              originSummary: { originKind: "api", automationName: "周报分析", actionKind: "agent", continuesRunID: "run_gap_1" },
            },
          }),
        },
        response: new Response(null),
      };
    }
    throw new Error(`Unexpected GET ${requested}`);
  });
  const post = replyTo("POST", "/api/v1/runs/run_gap_1/continue", {
    id: "run_gap_2",
    status: "queued",
    continuesRunID: "run_gap_1",
    agentLoopSessionID: "as_gap_1",
  });

  const router = setup("run_gap_1");

  const gapSection = await waitFor(() => {
    const el = document.querySelector("[data-run-gaps]") as HTMLElement | null;
    expect(el).not.toBeNull();
    return el!;
  });
  expect(within(gapSection).queryByText("m10..m25")).toBeNull();
  expect(within(gapSection).getByText("schema stalled on chunk 2")).toBeTruthy();

  fireEvent.click(within(gapSection).getByRole("button", { name: runsText.retryFailedGaps }));

  await waitFor(() => {
    expect(post).toHaveBeenCalledTimes(1);
  });
  const [, options] = post.mock.calls[0] as unknown as [string, { params: { path: { runID: string } }; body: { prompt: string } }];
  expect(options.params.path.runID).toBe("run_gap_1");
  expect(options.body.prompt).toContain("start=2026-12-08T10:00:00Z");
  expect(options.body.prompt).toContain("end=2026-12-08T12:00:00Z");
  expect(options.body.prompt).toContain("startMsgID=m10");
  expect(options.body.prompt).toContain("endMsgID=m25");

  await waitFor(() => {
    expect(router.state.location.pathname).toBe("/runs/run_gap_2");
  });
  const parentLink = await waitFor(() => {
    const el = document.querySelector('[data-run-parent-link="run_gap_1"]') as HTMLAnchorElement | null;
    expect(el).not.toBeNull();
    return el!;
  });
  expect(parentLink.getAttribute("href")).toBe("/runs/run_gap_1");
  expect(document.querySelector("[data-run-continue-form]")).toBeNull();
});

it("submits follow-up instructions via continue bar and surfaces 409 conflict feedback cleanly", async () => {
  replyRun(
    "run_cont_1",
    runDetail({
      id: "run_cont_1",
      status: "succeeded",
      agentLoopSessionID: "as_cont_1",
      continuesRunID: "run_parent_0",
      config: { name: "会话续跑", action: { kind: "agent" } },
      result: { text: "第一轮结果。" },
    }),
    runTrace("run_cont_1", {
      run: {
        status: "succeeded",
        agentLoopSessionID: "as_cont_1",
        continuesRunID: "run_parent_0",
        originSummary: { originKind: "api", automationName: "会话续跑", actionKind: "agent", continuesRunID: "run_parent_0" },
      },
    }),
  );
  const postConflict = mockRequest("POST", () => ({
    response: new Response(null, { status: 409 }),
    error: { message: "Agent session already has an active run" },
  }));

  setup("run_cont_1");

  const parentLink = await waitFor(() => {
    const el = document.querySelector('[data-run-parent-link="run_parent_0"]') as HTMLAnchorElement | null;
    expect(el).not.toBeNull();
    return el!;
  });
  expect(parentLink.getAttribute("href")).toBe("/runs/run_parent_0");

  const input = screen.getByLabelText(runsText.continueRunLabel);
  fireEvent.change(input, { target: { value: "再补充风险清单" } });
  fireEvent.click(screen.getByRole("button", { name: runsText.continueRunSubmit }));

  await waitFor(() => {
    expect(postConflict).toHaveBeenCalledWith("/api/v1/runs/{runID}/continue", {
      params: { path: { runID: "run_cont_1" } },
      body: { prompt: "再补充风险清单" },
    });
  });
  expect((await screen.findByRole("alert")).textContent).toContain("Agent session already has an active run");
});

it("shows 0 rows warning badge on table artifacts with rowCount === 0 in ArtifactsStrip", async () => {
  replyRun(
    "run_zero_tbl",
    runDetail({
      id: "run_zero_tbl",
      status: "succeeded",
      result: { text: "Finished." },
    }),
    runTrace("run_zero_tbl", {
      artifacts: [
        {
          kind: "table",
          nodeID: "node_tbl_zero",
          path: "/collections/Discord/Room/话题",
          name: "话题",
          rowCount: 0,
          insertedRows: 0,
          updatedRows: 0,
        },
        {
          kind: "table",
          nodeID: "node_tbl_ok",
          path: "/collections/Discord/Room/台账",
          name: "台账",
          rowCount: 1,
          insertedRows: 1,
          updatedRows: 0,
        },
      ],
    }),
  );

  setup("run_zero_tbl");

  const zeroArt = await waitFor(() => {
    const el = document.querySelector('[data-run-artifact="/collections/Discord/Room/话题"]') as HTMLElement | null;
    expect(el).not.toBeNull();
    return el!;
  });
  expect(zeroArt.textContent).toContain(runsText.artifactRowsZeroBadge);

  const okArt = document.querySelector('[data-run-artifact="/collections/Discord/Room/台账"]') as HTMLElement;
  expect(okArt.textContent).toContain("+1 行");
});

it("Wave 4 D-08: renders Bot badge (/bots?botID=...) and producedAttention links (/outbox) in top metadata bar without altering trace or report", async () => {
  replyRun(
    "run_w4_meta",
    runDetail({
      id: "run_w4_meta",
      status: "succeeded",
      botID: "bot_weekly_1",
      botName: "周报助手",
      producedAttention: [
        { kind: "outbox", id: "obx_w4_1", title: "发送本周周报", status: "draft" },
        { kind: "pending_action", id: "act_w4_1", title: "给消息点赞", status: "pending" },
        { kind: "pending_action", id: "act_w4_uncertain", title: "重试外部写入", status: "uncertain" },
      ],
      result: { text: "周报已完成并等待审批。" },
    }),
    runTrace("run_w4_meta", {
      run: { status: "succeeded" },
    }),
  );

  setup("run_w4_meta");

  const botLink = await waitFor(() => {
    const el = document.querySelector('[data-run-bot-badge="bot_weekly_1"]') as HTMLAnchorElement | null;
    expect(el).not.toBeNull();
    return el!;
  });
  expect(botLink.textContent).toContain("周报助手");
  expect(botLink.getAttribute("href")).toBe("/bots/bot_weekly_1");

  const draftLink = document.querySelector('[data-run-attention-link="outbox:obx_w4_1"]') as HTMLAnchorElement | null;
  expect(draftLink).not.toBeNull();
  expect(draftLink!.getAttribute("href")).toBe("/outbox/obx_w4_1");
  expect(draftLink!.textContent).toContain("发送本周周报");

  const actionLink = document.querySelector('[data-run-attention-link="pending_action:act_w4_1"]') as HTMLAnchorElement | null;
  expect(actionLink).not.toBeNull();
  expect(actionLink!.getAttribute("href")).toBe("/attention/act_w4_1");
  expect(actionLink!.textContent).toContain("给消息点赞");

  const uncertainLink = document.querySelector('[data-run-attention-link="pending_action:act_w4_uncertain"]') as HTMLAnchorElement | null;
  expect(uncertainLink).not.toBeNull();
  expect(uncertainLink!.getAttribute("href")).toBe("/attention/act_w4_uncertain");
});

it("W-B M7: shows continuation config.action.prompt below parent link for continuation runs and hides it for non-continuation runs", async () => {
  replyRun(
    "run_cont_2",
    runDetail({
      id: "run_cont_2",
      status: "succeeded",
      continuesRunID: "run_parent_1",
      config: {
        action: {
          kind: "agent",
          prompt: "/a /b\n\n继续整理 @[客服](morning://bots/bot_1)",
        },
      },
      result: { text: "已完成续跑整理。" },
    }),
    runTrace("run_cont_2", {
      run: { status: "succeeded", continuesRunID: "run_parent_1" },
    }),
  );

  setup("run_cont_2");

  const promptBlock = await waitFor(() => {
    const el = document.querySelector("[data-run-continuation-prompt]") as HTMLElement | null;
    expect(el).not.toBeNull();
    return el!;
  });
  expect(promptBlock.textContent).toContain("/a /b");
  expect(promptBlock.textContent).toContain("继续整理 @客服");
  expect(promptBlock.textContent).not.toContain("morning://bots/");

  cleanup();
  replyRun(
    "run_non_cont",
    runDetail({
      id: "run_non_cont",
      status: "succeeded",
      config: {
        action: {
          kind: "agent",
          prompt: "/a /b\n\n普通首次运行指令",
        },
      },
      result: { text: "首次运行完成。" },
    }),
    runTrace("run_non_cont", {
      run: { status: "succeeded" },
    }),
  );

  setup("run_non_cont");
  await waitFor(() => expect(document.body.textContent).toContain("首次运行完成。"));
  expect(document.querySelector("[data-run-continuation-prompt]")).toBeNull();
});
