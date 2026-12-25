// @vitest-environment jsdom
import * as DialogPrimitive from "@radix-ui/react-dialog";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { HeaderLocation, PageHeaderFrame } from "@/components/layout/page";
import { ApiError, client, type Run } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { shared } from "@/locales/shared";
import RunDetailPage from "./run-detail";
import RunsPage from "./runs";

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

function makeRun(overrides: Partial<Run> & { id: string }): Run {
  return {
    title: overrides.title ?? `运行 ${overrides.id}`,
    automationID: overrides.automationID ?? "auto_1",
    originKind: overrides.originKind ?? "schedule",
    status: overrides.status ?? "succeeded",
    stage: overrides.stage ?? "",
    completedSteps: overrides.completedSteps ?? 0,
    totalSteps: overrides.totalSteps ?? -1,
    startedAt: overrides.startedAt ?? "2026-12-20T06:00:00Z",
    finishedAt: overrides.finishedAt ?? "2026-12-20T06:00:05Z",
    ...overrides,
  } as Run;
}

function str(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

function renderRunsApp(initial = "/runs") {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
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
  const runsSearch = (s: Record<string, unknown>) => ({
    view: str(s.view),
    botID: str(s.botID),
    q: str(s.q),
    hideQuiet:
      s.hideQuiet === false || s.hideQuiet === "false" || s.hideQuiet === "0"
        ? false
        : s.hideQuiet === true || s.hideQuiet === "true" || s.hideQuiet === "1"
          ? true
          : undefined,
    automationID: str(s.automationID),
    originKind: str(s.originKind),
    status: str(s.status),
    source: str(s.source),
  });
  const runsRoute = createRoute({ getParentRoute: () => app, path: "/runs", validateSearch: runsSearch, component: RunsPage });
  const runDetailRoute = createRoute({ getParentRoute: () => app, path: "/runs/$runID", validateSearch: runsSearch, component: RunDetailPage });
  const attentionRoute = createRoute({ getParentRoute: () => app, path: "/attention", component: () => <div /> });
  const outboxRoute = createRoute({ getParentRoute: () => app, path: "/outbox", component: () => <div /> });
  const botsRoute = createRoute({ getParentRoute: () => app, path: "/bots", component: () => <div /> });
  const automationsRoute = createRoute({ getParentRoute: () => app, path: "/automations", component: () => <div /> });

  const router = createRouter({
    routeTree: root.addChildren([app.addChildren([runsRoute, runDetailRoute, attentionRoute, outboxRoute, botsRoute, automationsRoute])]),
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
  window.sessionStorage.clear();
  window.localStorage.clear();
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Runs workbench v2 (SPEC §4.3, §5.3, §5.4, §5.5.6)", () => {
  it("anti-starvation: 500 quiet succeeded + 1 queued + 1 running + 1 failed + 1 unrecorded canceled shows 2/1/501 and collapses done with limit=1&hideQuiet=false", async () => {
    const queuedRun = makeRun({ id: "run_q1", status: "queued", title: "排队巡检任务", botID: "bot_1", botName: "值班助手", finishedAt: undefined });
    const runningRun = makeRun({ id: "run_r1", status: "running", title: "实时群聊分析", stage: "reading", completedSteps: 2, totalSteps: 5, finishedAt: undefined });
    const failedRun = makeRun({ id: "run_f1", status: "failed", title: "日报归档失败", error: "upstream timeout" });
    const quietRun = makeRun({ id: "run_s1", status: "succeeded", title: "常规安静巡检", summary: "无新增消息" });
    const unrecordedCanceled = makeRun({ id: "run_uc1", status: "canceled", title: "未落库取消任务", error: "Canceled by user" });

    const runCalls: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [{ id: "bot_1", name: "值班助手", slug: "ops", enabled: true }] });
      if (path === "/api/v1/runs") {
        const q = init?.params?.query ?? {};
        runCalls.push(q);
        if (q.status === "queued,claimed,running") {
          return ok({
            queued: [queuedRun],
            queuedTotal: 1,
            runs: [runningRun],
            runsTotal: 1,
            unrecordedTerminals: [],
            unrecordedTerminalsTotal: 0,
            pagination: {},
          });
        }
        if (q.status === "failed,partial,evicted,interrupted") {
          return ok({
            queued: [],
            queuedTotal: 0,
            runs: [failedRun],
            runsTotal: 1,
            unrecordedTerminals: [],
            unrecordedTerminalsTotal: 0,
            pagination: {},
          });
        }
        if (q.status === "succeeded,canceled") {
          const hideQuiet = q.hideQuiet === true;
          return ok({
            queued: [],
            queuedTotal: 0,
            runs: hideQuiet ? [] : [quietRun],
            runsTotal: 500,
            unrecordedTerminals: hideQuiet ? [] : [unrecordedCanceled],
            unrecordedTerminalsTotal: 1,
            pagination: {},
          });
        }
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    renderRunsApp("/runs");

    expect(await screen.findByText("排队巡检任务")).toBeTruthy();
    expect(screen.getByText("实时群聊分析")).toBeTruthy();
    expect(screen.getByText("日报归档失败")).toBeTruthy();

    const doneCollapseBtn = screen.getByRole("button", { name: /已完成（501 条，点击展开）/ });
    expect(doneCollapseBtn.getAttribute("aria-expanded")).toBe("false");
    expect(doneCollapseBtn.textContent).toContain("常规成功与无产出的运行");
    expect(screen.queryByText("常规安静巡检")).toBeNull();

    const doneInitialCall = runCalls.find((c) => c.status === "succeeded,canceled");
    expect(doneInitialCall?.limit).toBe(1);
    expect(doneInitialCall?.hideQuiet).toBe(false);

    const rail = document.querySelector("[data-automation-subnav]") as HTMLElement;
    expect(within(rail).getByRole("button", { name: /运行中.*2/ })).toBeTruthy();
    expect(within(rail).getByRole("button", { name: /失败与中断.*1/ })).toBeTruthy();
    expect(within(rail).getByRole("button", { name: /已完成.*501/ })).toBeTruthy();

    fireEvent.click(doneCollapseBtn);
    const showQuietBtn = await screen.findByRole("button", { name: "显示无产出的运行" });
    expect(showQuietBtn).toBeTruthy();
    expect(runCalls.some((c) => c.status === "succeeded,canceled" && c.limit === 50 && c.hideQuiet === true)).toBe(true);

    fireEvent.click(showQuietBtn);
    expect(await screen.findByText("常规安静巡检")).toBeTruthy();
    expect(screen.getByText("未落库取消任务")).toBeTruthy();
    expect(runCalls.some((c) => c.status === "succeeded,canceled" && c.limit === 50 && c.hideQuiet === false)).toBe(true);
  });

  it("auto-expands done group on 分析报告 (view=reports) and search q, and shows queued Bot run under view=bots", async () => {
    const botQueued = makeRun({ id: "run_bot_q1", status: "queued", title: "Bot 排队回复", botID: "bot_1", botName: "值班助手", finishedAt: undefined });
    const reportDone = makeRun({ id: "run_rep_1", status: "succeeded", title: "周报分析报告", hasPrimaryReport: true, runKind: "analysis" });

    const runCalls: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [{ id: "bot_1", name: "值班助手", slug: "ops", enabled: true }] });
      if (path === "/api/v1/runs") {
        const q = init?.params?.query ?? {};
        runCalls.push(q);
        if (q.view === "bots") {
          if (q.status === "queued,claimed,running") {
            return ok({ queued: [botQueued], queuedTotal: 1, runs: [], runsTotal: 0, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
          }
          return ok({ queued: [], queuedTotal: 0, runs: [], runsTotal: 0, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
        }
        if (q.status === "succeeded,canceled") {
          return ok({ queued: [], queuedTotal: 0, runs: [reportDone], runsTotal: 1, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
        }
        return ok({ queued: [], queuedTotal: 0, runs: [], runsTotal: 0, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    renderRunsApp("/runs");

    expect(await screen.findByRole("button", { name: /已完成（1 条，点击展开）/ })).toBeTruthy();
    expect(screen.queryByText("周报分析报告")).toBeNull();

    const rail = document.querySelector("[data-automation-subnav]") as HTMLElement;
    fireEvent.click(within(rail).getByRole("button", { name: /分析报告/ }));
    expect(await screen.findByText("周报分析报告")).toBeTruthy();

    fireEvent.click(within(rail).getByRole("button", { name: /分析报告/ }));
    await waitFor(() => expect(screen.queryByText("周报分析报告")).toBeNull());

    fireEvent.change(screen.getByPlaceholderText("搜索运行标题、摘要或规则"), { target: { value: "周报" } });
    expect(await screen.findByText("周报分析报告")).toBeTruthy();

    fireEvent.change(screen.getByPlaceholderText("搜索运行标题、摘要或规则"), { target: { value: "" } });
    expect(within(rail).queryByRole("button", { name: /仅 Bot 运行/ })).toBeNull();
    expect(within(rail).queryByRole("button", { name: /全部来源/ })).toBeNull();
    expect(runCalls.some((c) => c.view === "bots")).toBe(false);
  });

  it("supports zero-duration display, clicking row to detail, same-group stepper, and Esc back without J/Enter", async () => {
    const time = "2026-12-20T06:00:00Z";
    const fail1 = makeRun({ id: "run_f1", status: "failed", title: "失败任务一", error: "err 1", startedAt: time, finishedAt: time });
    const fail2 = makeRun({ id: "run_f2", status: "failed", title: "失败任务二", error: "err 2", startedAt: time, finishedAt: "2026-12-20T06:00:08Z" });

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string>; query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/runs") {
        if (init?.params?.query?.status === "failed,partial,evicted,interrupted") {
          return ok({ queued: [], queuedTotal: 0, runs: [fail1, fail2], runsTotal: 2, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
        }
        return ok({ queued: [], queuedTotal: 0, runs: [], runsTotal: 0, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
      }
      if (path === "/api/v1/runs/{runID}") {
        const id = init?.params?.path?.runID;
        const body = JSON.stringify({ code: "ok", data: { ...(id === "run_f2" ? fail2 : fail1), steps: [], stepsPagination: {}, config: {}, result: {} } });
        return { data: body, response: new Response(body, { status: 200, headers: { "Content-Type": "application/json" } }) };
      }
      if (path === "/api/v1/runs/{runID}/trace") {
        const id = init?.params?.path?.runID ?? "run_f1";
        return ok({ run: id === "run_f2" ? fail2 : fail1, timeline: [], artifacts: [] });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    const { router } = renderRunsApp("/runs");

    const row1Text = await screen.findByText("失败任务一");
    expect(row1Text.closest("[data-run-row]")?.textContent).toContain(shared.durationUnderSecond);

    fireEvent.keyDown(window, { key: "j" });
    fireEvent.keyDown(window, { key: "Enter" });
    expect(router.state.location.pathname).toBe("/runs");

    fireEvent.click(screen.getByText("失败任务二"));
    await waitFor(() => expect(router.state.location.pathname).toBe("/runs/run_f2"));

    expect(await screen.findByText("2 / 2")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "上一条" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/runs/run_f1"));
    expect(await screen.findByText("1 / 2")).toBeTruthy();

    fireEvent.keyDown(window, { key: "Escape" });
    await waitFor(() => expect(router.state.location.pathname).toBe("/runs"));
  });

  it("M5 & M13: persists hideQuiet=false across list, detail stepper (A/Q/B), back navigation, clears status on 分析报告, and normalizes legacy view=bots preserving botID and hideQuiet=false", async () => {
    const runA = makeRun({ id: "run_a", status: "succeeded", title: "有产出任务 A", insertedRows: 3 });
    const runQ = makeRun({ id: "run_q", status: "succeeded", title: "无产出安静任务 Q", insertedRows: 0 });
    const runB = makeRun({ id: "run_b", status: "succeeded", title: "有产出任务 B", insertedRows: 2 });
    const reportFail = makeRun({ id: "run_rep_fail", status: "failed", title: "报告失败任务", hasPrimaryReport: true, runKind: "analysis" });
    const reportDone = makeRun({ id: "run_rep_done", status: "succeeded", title: "报告完成任务", hasPrimaryReport: true, runKind: "analysis" });
    const botRun = makeRun({ id: "run_bot_only", status: "running", title: "任意 Bot 运行", botID: "bot_2", botName: "值班二号", finishedAt: undefined });

    const runCalls: Array<Record<string, unknown>> = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string>; query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") {
        return ok({
          items: [
            { id: "bot_1", name: "值班一号", slug: "ops1", enabled: true },
            { id: "bot_2", name: "值班二号", slug: "ops2", enabled: true },
          ],
        });
      }
      if (path === "/api/v1/runs") {
        const q = init?.params?.query ?? {};
        runCalls.push(q);
        if (q.view === "reports") {
          if (q.status === "failed,partial,evicted,interrupted") {
            return ok({ queued: [], queuedTotal: 0, runs: [reportFail], runsTotal: 1, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
          }
          if (q.status === "succeeded,canceled") {
            return ok({ queued: [], queuedTotal: 0, runs: [reportDone], runsTotal: 1, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
          }
          return ok({ queued: [], queuedTotal: 0, runs: [], runsTotal: 0, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
        }
        if (q.view === "bots") {
          if (q.status === "queued,claimed,running") {
            return ok({ queued: [], queuedTotal: 0, runs: [botRun], runsTotal: 1, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
          }
          return ok({ queued: [], queuedTotal: 0, runs: [], runsTotal: 0, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
        }
        if (q.status === "succeeded,canceled") {
          const hideQuiet = q.hideQuiet === true;
          const runs = hideQuiet ? [runA, runB] : [runA, runQ, runB];
          return ok({
            queued: [],
            queuedTotal: 0,
            runs: q.limit === 1 ? [runA] : runs,
            runsTotal: 3,
            unrecordedTerminals: [],
            unrecordedTerminalsTotal: 0,
            pagination: {},
          });
        }
        return ok({ queued: [], queuedTotal: 0, runs: [], runsTotal: 0, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
      }
      if (path === "/api/v1/runs/{runID}") {
        const id = init?.params?.path?.runID;
        const found = [runA, runQ, runB, reportFail, reportDone, botRun].find((r) => r.id === id) ?? runA;
        const body = JSON.stringify({ code: "ok", data: { ...found, steps: [], stepsPagination: {}, config: {}, result: {} } });
        return { data: body, response: new Response(body, { status: 200, headers: { "Content-Type": "application/json" } }) };
      }
      if (path === "/api/v1/runs/{runID}/trace") {
        const id = init?.params?.path?.runID;
        const found = [runA, runQ, runB, reportFail, reportDone, botRun].find((r) => r.id === id) ?? runA;
        return ok({ run: found, timeline: [], artifacts: [] });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    const { router } = renderRunsApp("/runs");
    const rail = (await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-automation-subnav]");
      expect(el).not.toBeNull();
      return el!;
    }));

    fireEvent.click(within(rail).getByRole("button", { name: /已完成/ }));
    expect(await screen.findByText("有产出任务 A")).toBeTruthy();
    expect(screen.queryByText("无产出安静任务 Q")).toBeNull();
    expect(screen.getByText("有产出任务 B")).toBeTruthy();

    fireEvent.click(screen.getByText("有产出任务 A"));
    await waitFor(() => expect(router.state.location.pathname).toBe("/runs/run_a"));
    expect(await screen.findByText("1 / 3")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "下一条" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/runs/run_b"));

    fireEvent.keyDown(window, { key: "Escape" });
    await waitFor(() => expect(router.state.location.pathname).toBe("/runs"));

    fireEvent.click(await screen.findByRole("button", { name: "显示无产出的运行" }));
    expect(await screen.findByText("无产出安静任务 Q")).toBeTruthy();
    expect((router.state.location.search as { hideQuiet?: boolean }).hideQuiet).toBe(false);

    fireEvent.click(screen.getByText("有产出任务 A"));
    await waitFor(() => expect(router.state.location.pathname).toBe("/runs/run_a"));
    expect((router.state.location.search as { hideQuiet?: boolean }).hideQuiet).toBe(false);
    fireEvent.click(await screen.findByRole("button", { name: "下一条" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/runs/run_q"));
    fireEvent.click(await screen.findByRole("button", { name: "下一条" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/runs/run_b"));

    fireEvent.keyDown(window, { key: "Escape" });
    await waitFor(() => expect(router.state.location.pathname).toBe("/runs"));
    expect((router.state.location.search as { hideQuiet?: boolean }).hideQuiet).toBe(false);
    expect(await screen.findByText("无产出安静任务 Q")).toBeTruthy();

    const rail2 = document.querySelector("[data-automation-subnav]") as HTMLElement;
    fireEvent.click(within(rail2).getByRole("button", { name: /运行中/ }));
    fireEvent.click(within(rail2).getByRole("button", { name: /分析报告/ }));
    expect(await screen.findByText("报告失败任务")).toBeTruthy();
    expect(await screen.findByText("报告完成任务")).toBeTruthy();
    expect((router.state.location.search as { status?: string }).status).toBeUndefined();

    fireEvent.click(within(rail2).getByRole("button", { name: /值班一号/ }));
    await waitFor(() => expect((router.state.location.search as { botID?: string }).botID).toBe("bot_1"));
    cleanup();
    window.localStorage.clear();
    window.sessionStorage.clear();
    runCalls.length = 0;
    const legacy = renderRunsApp("/runs?view=bots&botID=bot_1&hideQuiet=false");
    fireEvent.click(await screen.findByRole("button", { name: /已完成（3 条，点击展开）/ }));
    expect(await screen.findByText("无产出安静任务 Q")).toBeTruthy();
    expect(runCalls.some((c) => !c.view && c.botID === "bot_1" && c.status === "succeeded,canceled" && c.hideQuiet === false)).toBe(true);

    fireEvent.click(screen.getByText("有产出任务 A"));
    await waitFor(() => expect(legacy.router.state.location.pathname).toBe("/runs/run_a"));
    expect(legacy.router.state.location.search).toMatchObject({ botID: "bot_1", hideQuiet: false });
    expect((legacy.router.state.location.search as { view?: string }).view).toBeUndefined();
    fireEvent.click(await screen.findByRole("button", { name: "下一条" }));
    await waitFor(() => expect(legacy.router.state.location.pathname).toBe("/runs/run_q"));
    expect(legacy.router.state.location.search).toMatchObject({ botID: "bot_1", hideQuiet: false });

    fireEvent.keyDown(window, { key: "Escape" });
    await waitFor(() => expect(legacy.router.state.location.pathname).toBe("/runs"));
    expect(legacy.router.state.location.search).toMatchObject({ botID: "bot_1", hideQuiet: false });
    expect(await screen.findByText("无产出安静任务 Q")).toBeTruthy();
  });

  it("M6: keeps explicit active status filter on Run detail so completed run shows out-of-list banner instead of switching groups", async () => {
    const finishedRun = makeRun({ id: "run_now_done", status: "succeeded", title: "刚完成的任务" });
    const otherDone = makeRun({ id: "run_done_2", status: "succeeded", title: "另一个已完成" });

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/runs") {
        if (init?.params?.query?.status === "succeeded,canceled") {
          return ok({ queued: [], queuedTotal: 0, runs: [finishedRun, otherDone], runsTotal: 2, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
        }
        return ok({ queued: [], queuedTotal: 0, runs: [], runsTotal: 0, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
      }
      if (path === "/api/v1/runs/{runID}") {
        const body = JSON.stringify({ code: "ok", data: { ...finishedRun, steps: [], stepsPagination: {}, config: {}, result: {} } });
        return { data: body, response: new Response(body, { status: 200, headers: { "Content-Type": "application/json" } }) };
      }
      if (path === "/api/v1/runs/{runID}/trace") {
        return ok({ run: finishedRun, timeline: [], artifacts: [] });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    renderRunsApp("/runs/run_now_done?status=queued,claimed,running");

    expect(await screen.findByText("已不在当前列表中")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "上一条" })).toBeNull();
  });

  it("M12: displays group-level error and working retry for failed Runs group even when other groups have data", async () => {
    const activeRun = makeRun({ id: "run_ok_active", status: "running", title: "正常进行中任务", finishedAt: undefined });
    const recoveredFail = makeRun({ id: "run_fail_rec", status: "failed", title: "重试后出现的失败任务", error: "boom" });
    let failFailedGroup = true;

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/runs") {
        const status = init?.params?.query?.status;
        if (status === "queued,claimed,running") {
          return ok({ queued: [], queuedTotal: 0, runs: [activeRun], runsTotal: 1, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
        }
        if (status === "failed,partial,evicted,interrupted") {
          if (failFailedGroup) throw new ApiError(503, "unavailable", "Runs failed group unavailable");
          return ok({ queued: [], queuedTotal: 0, runs: [recoveredFail], runsTotal: 1, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
        }
        return ok({ queued: [], queuedTotal: 0, runs: [], runsTotal: 0, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    renderRunsApp("/runs");

    expect(await screen.findByText("正常进行中任务")).toBeTruthy();
    const failedSection = await waitFor(() => {
      const el = document.querySelector<HTMLElement>('[data-runs-group="failed"]');
      expect(el).not.toBeNull();
      return el!;
    });
    const retryBtn = await within(failedSection).findByRole("button", { name: /重试/ });
    failFailedGroup = false;
    fireEvent.click(retryBtn);
    expect(await screen.findByText("重试后出现的失败任务")).toBeTruthy();
  });

  it("M5-R2: clearing automationID filter preserves hideQuiet=false in URL and GET query so quiet runs remain visible", async () => {
    const runA = makeRun({ id: "run_clr_a", status: "succeeded", title: "有产出任务 A", insertedRows: 2 });
    const runQ = makeRun({ id: "run_clr_q", status: "succeeded", title: "无产出安静任务 Q", insertedRows: 0 });
    const runCalls: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/automations/{automationID}") return ok({ id: "auto_1", name: "规则甲" });
      if (path === "/api/v1/runs") {
        const q = init?.params?.query ?? {};
        runCalls.push(q);
        if (q.status === "succeeded,canceled") {
          const runs = q.hideQuiet === true ? [runA] : [runA, runQ];
          return ok({ queued: [], queuedTotal: 0, runs, runsTotal: 2, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
        }
        return ok({ queued: [], queuedTotal: 0, runs: [], runsTotal: 0, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
      }
      if (path === "/api/v1/runs/{runID}") {
        const body = JSON.stringify({ code: "ok", data: { ...runQ, steps: [], stepsPagination: {}, config: {}, result: {} } });
        return { data: body, response: new Response(body, { status: 200, headers: { "Content-Type": "application/json" } }) };
      }
      if (path === "/api/v1/runs/{runID}/trace") {
        return ok({ run: runQ, timeline: [], artifacts: [] });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    const { router } = renderRunsApp("/runs?automationID=auto_1&status=succeeded,canceled&hideQuiet=false");
    expect(await screen.findByText("无产出安静任务 Q")).toBeTruthy();

    runCalls.length = 0;
    fireEvent.click(screen.getByRole("button", { name: "清除规则筛选" }));

    await waitFor(() => {
      const s = router.state.location.search as { automationID?: string; hideQuiet?: boolean };
      expect(s.automationID).toBeUndefined();
      expect(s.hideQuiet).toBe(false);
    });
    expect(await screen.findByText("无产出安静任务 Q")).toBeTruthy();
    expect(runCalls.some((c) => !c.automationID && c.status === "succeeded,canceled" && c.hideQuiet === false)).toBe(true);

    fireEvent.click(screen.getByText("无产出安静任务 Q"));
    await waitFor(() => expect(router.state.location.pathname).toBe("/runs/run_clr_q"));
    expect((router.state.location.search as { hideQuiet?: boolean }).hideQuiet).toBe(false);
    expect(await screen.findByText("2 / 2")).toBeTruthy();

    fireEvent.keyDown(window, { key: "Escape" });
    await waitFor(() => expect(router.state.location.pathname).toBe("/runs"));
    expect((router.state.location.search as { hideQuiet?: boolean }).hideQuiet).toBe(false);
    expect(await screen.findByText("无产出安静任务 Q")).toBeTruthy();
  });

  it("M6-R2: locks initial source group when opened from All so running->succeeded transition hides stepper instead of jumping into done group", async () => {
    let runStatus: "running" | "succeeded" = "running";
    const liveRun = () =>
      makeRun({
        id: "run_m6_live",
        status: runStatus,
        title: "在途运行",
        finishedAt: runStatus === "succeeded" ? "2026-12-20T06:01:00Z" : undefined,
      });
    const oldDone = makeRun({ id: "run_m6_old_done", status: "succeeded", title: "历史已完成运行" });

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/runs") {
        const st = init?.params?.query?.status;
        if (st === "queued,claimed,running") {
          return ok(
            runStatus === "running"
              ? { queued: [], queuedTotal: 0, runs: [liveRun()], runsTotal: 1, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} }
              : { queued: [], queuedTotal: 0, runs: [], runsTotal: 0, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} },
          );
        }
        if (st === "succeeded,canceled") {
          return ok({
            queued: [],
            queuedTotal: 0,
            runs: runStatus === "succeeded" ? [liveRun(), oldDone] : [oldDone],
            runsTotal: runStatus === "succeeded" ? 2 : 1,
            unrecordedTerminals: [],
            unrecordedTerminalsTotal: 0,
            pagination: {},
          });
        }
        return ok({ queued: [], queuedTotal: 0, runs: [], runsTotal: 0, unrecordedTerminals: [], unrecordedTerminalsTotal: 0, pagination: {} });
      }
      if (path === "/api/v1/runs/{runID}") {
        const body = JSON.stringify({ code: "ok", data: { ...liveRun(), steps: [], stepsPagination: {}, config: {}, result: {} } });
        return { data: body, response: new Response(body, { status: 200, headers: { "Content-Type": "application/json" } }) };
      }
      if (path === "/api/v1/runs/{runID}/trace") {
        return ok({ run: liveRun(), timeline: [], artifacts: [] });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    const { router, queryClient } = renderRunsApp("/runs/run_m6_live");
    expect(await screen.findByText("1 / 1")).toBeTruthy();

    runStatus = "succeeded";
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["run", "run_m6_live"] });
      await queryClient.invalidateQueries({ queryKey: ["runs"] });
    });

    await waitFor(() => {
      expect(queryClient.getQueryData<{ status?: string }>(["run", "run_m6_live"])?.status).toBe("succeeded");
    });
    expect(await screen.findByText("已不在当前列表中")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "下一条" })).toBeNull();
    expect(screen.queryByText("1 / 2")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "返回列表" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/runs"));
    expect((router.state.location.search as { status?: string }).status).toBeUndefined();
  });
});
