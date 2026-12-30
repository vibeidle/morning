// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { chooseLocale } from "@/locales/locale-state";
import { mockRequest } from "@/test/api-fixture";
import { isActiveStatus, runDetailTraceFingerprint, useRunDetail, useRunTrace } from "./runs";
import RunDetailPage from "@/pages/run-detail";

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

let currentVisibility: DocumentVisibilityState = "visible";
const originalVisibilityDescriptor = Object.getOwnPropertyDescriptor(Document.prototype, "visibilityState");

function setDocumentVisibility(next: DocumentVisibilityState) {
  currentVisibility = next;
  document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
}

function makeRunDetail(overrides: Record<string, unknown> = {}) {
  return {
    id: "run_poll_1",
    automationID: "",
    channelID: "ch_1",
    sessionID: "room",
    originKind: "api",
    status: "running",
    stage: "reading",
    completedSteps: 1,
    totalSteps: 4,
    error: "",
    startedAt: "2026-12-29T10:00:00Z",
    steps: [
      {
        id: "step_1",
        runID: "run_poll_1",
        name: "read",
        status: "running",
        error: "",
      },
    ],
    stepsPagination: { has_more_before: false, has_more_after: false },
    config: {},
    ...overrides,
  };
}

function makeRunTrace(overrides: Record<string, unknown> = {}) {
  const runOverrides = (overrides.run as Record<string, unknown> | undefined) ?? {};
  return {
    run: {
      id: "run_poll_1",
      automationID: "",
      channelID: "ch_1",
      sessionID: "room",
      originKind: "api",
      status: "running",
      stage: "reading",
      completedSteps: 1,
      totalSteps: 4,
      error: "",
      originSummary: { originKind: "api" },
      ...runOverrides,
    },
    timeline: (overrides.timeline as unknown[] | undefined) ?? [],
    ...(overrides.artifacts ? { artifacts: overrides.artifacts } : {}),
  };
}

function createProdLikeQueryClient() {
  return new QueryClient({
    defaultOptions: {
      queries: {
        retry: false,
        staleTime: 15_000,
        refetchOnWindowFocus: false,
      },
    },
  });
}

function mountRunDetailPage(runID: string, queryClient: QueryClient) {
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app" });
  const run = createRoute({ getParentRoute: () => app, path: "/runs/$runID", component: RunDetailPage });
  const assistant = createRoute({ getParentRoute: () => app, path: "/assistant", component: () => <div /> });
  const attention = createRoute({ getParentRoute: () => app, path: "/attention", component: () => <div /> });
  const attentionDetail = createRoute({ getParentRoute: () => app, path: "/attention/$itemID", component: () => <div /> });
  const outbox = createRoute({ getParentRoute: () => app, path: "/outbox", component: () => <div /> });
  const outboxDetail = createRoute({ getParentRoute: () => app, path: "/outbox/$outboxID", component: () => <div /> });
  const botDetail = createRoute({ getParentRoute: () => app, path: "/bots/$botID", component: () => <div /> });
  const workspace = createRoute({ getParentRoute: () => app, path: "/workspace", component: () => <div /> });
  const router = createRouter({
    routeTree: root.addChildren([app.addChildren([run, assistant, attention, attentionDetail, outbox, outboxDetail, botDetail, workspace])]),
    history: createMemoryHistory({ initialEntries: [`/runs/${runID}`] }),
  });
  return render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  chooseLocale("zh-Hans");
  currentVisibility = "visible";
  Object.defineProperty(document, "visibilityState", {
    configurable: true,
    get: () => currentVisibility,
  });
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-29T10:00:00Z"));
});

afterEach(() => {
  cleanup();
  setDocumentVisibility("visible");
  if (originalVisibilityDescriptor) {
    Object.defineProperty(document, "visibilityState", originalVisibilityDescriptor);
  }
  vi.restoreAllMocks();
  vi.useRealTimers();
});

it("pauses polling while hidden, skips unchanged trace polls, and refreshes trace on summary/terminal change and tab return", async () => {
  let detailFetches = 0;
  let traceFetches = 0;
  let currentDetail = makeRunDetail();
  let currentTrace = makeRunTrace({
    timeline: [{ id: "step_1", kind: "step", name: "read", status: "running" }],
  });

  mockRequest("GET", (requested) => {
    if (requested === "/api/v1/runs/run_poll_1") {
      detailFetches += 1;
      return { data: { code: "ok", data: currentDetail }, response: new Response(null) };
    }
    if (requested === "/api/v1/runs/run_poll_1/trace") {
      traceFetches += 1;
      return { data: { code: "ok", data: currentTrace }, response: new Response(null) };
    }
    throw new Error(`Unexpected GET ${requested}`);
  });

  const queryClient = createProdLikeQueryClient();
  mountRunDetailPage("run_poll_1", queryClient);

  await act(async () => {
    await vi.advanceTimersByTimeAsync(100);
  });
  expect(detailFetches).toBe(1);
  expect(traceFetches).toBe(1);

  await act(async () => {
    await vi.advanceTimersByTimeAsync(6_000);
  });
  expect(detailFetches).toBe(4);
  expect(traceFetches).toBe(1);

  await act(async () => {
    setDocumentVisibility("hidden");
    await vi.advanceTimersByTimeAsync(10_000);
  });
  expect(detailFetches).toBe(4);
  expect(traceFetches).toBe(1);

  currentDetail = makeRunDetail({
    stage: "processing",
    completedSteps: 2,
    steps: [
      { id: "step_1", runID: "run_poll_1", name: "read", status: "succeeded", error: "", finishedAt: "2026-12-29T10:00:12Z" },
      { id: "step_2", runID: "run_poll_1", name: "analyze", status: "running", error: "" },
    ],
  });
  currentTrace = makeRunTrace({
    run: { stage: "processing", completedSteps: 2 },
    timeline: [
      { id: "step_1", kind: "step", name: "read", status: "succeeded" },
      { id: "step_2", kind: "step", name: "analyze", status: "running" },
    ],
  });

  await act(async () => {
    setDocumentVisibility("visible");
    await vi.advanceTimersByTimeAsync(100);
  });
  expect(detailFetches).toBe(5);
  expect(traceFetches).toBeGreaterThanOrEqual(2);
  const traceCountAfterReturn = traceFetches;

  currentDetail = makeRunDetail({
    status: "succeeded",
    stage: "completed",
    completedSteps: 4,
    finishedAt: "2026-12-29T10:00:25Z",
    hasPrimaryReport: true,
    steps: [
      { id: "step_1", runID: "run_poll_1", name: "read", status: "succeeded", error: "", finishedAt: "2026-12-29T10:00:12Z" },
      { id: "step_2", runID: "run_poll_1", name: "analyze", status: "succeeded", error: "", finishedAt: "2026-12-29T10:00:25Z" },
    ],
  });
  currentTrace = makeRunTrace({
    run: { status: "succeeded", stage: "completed", completedSteps: 4, finishedAt: "2026-12-29T10:00:25Z" },
    timeline: [
      { id: "step_1", kind: "step", name: "read", status: "succeeded" },
      { id: "step_2", kind: "step", name: "analyze", status: "succeeded" },
    ],
    artifacts: [
      { kind: "document", name: "summary", path: "/reports/summary.md", nodeID: "nod_1", isPrimary: true, content: "Final report ready" },
    ],
  });

  await act(async () => {
    await vi.advanceTimersByTimeAsync(2_100);
  });
  expect(detailFetches).toBe(6);
  expect(traceFetches).toBe(traceCountAfterReturn + 1);
  expect(screen.getByText("Final report ready")).toBeTruthy();

  await act(async () => {
    await vi.advanceTimersByTimeAsync(30_000);
  });
  expect(detailFetches).toBe(6);
  expect(traceFetches).toBe(traceCountAfterReturn + 1);
});

it("polls trace on 15s fallback window while summary is unchanged and keeps 60s request count low", async () => {
  let detailFetches = 0;
  let traceFetches = 0;
  let stepCount = 1;
  const fixedDetail = makeRunDetail({ id: "run_fallback_1" });

  mockRequest("GET", (requested) => {
    if (requested === "/api/v1/runs/run_fallback_1") {
      detailFetches += 1;
      return { data: { code: "ok", data: fixedDetail }, response: new Response(null) };
    }
    if (requested === "/api/v1/runs/run_fallback_1/trace") {
      traceFetches += 1;
      const timeline = Array.from({ length: stepCount }, (_, idx) => ({
        id: `tool_${idx + 1}`,
        kind: "tool",
        name: `tool_call_${idx + 1}`,
        status: "succeeded",
      }));
      return {
        data: {
          code: "ok",
          data: makeRunTrace({
            run: { id: "run_fallback_1" },
            timeline,
          }),
        },
        response: new Response(null),
      };
    }
    throw new Error(`Unexpected GET ${requested}`);
  });

  function Harness() {
    const run = useRunDetail("run_fallback_1");
    const trace = useRunTrace("run_fallback_1", { active: isActiveStatus(run.data?.status), detail: run.data });
    const ids = (trace.data?.timeline ?? []).map((node) => node.id).join(",");
    return <div data-testid="fallback-trace-steps">{ids || "loading"}</div>;
  }

  const queryClient = createProdLikeQueryClient();
  render(
    <QueryClientProvider client={queryClient}>
      <Harness />
    </QueryClientProvider>,
  );

  await act(async () => {
    await vi.advanceTimersByTimeAsync(100);
  });
  expect(detailFetches).toBe(1);
  expect(traceFetches).toBe(1);
  expect(screen.getByTestId("fallback-trace-steps").textContent).toBe("tool_1");

  stepCount = 2;
  await act(async () => {
    await vi.advanceTimersByTimeAsync(2_000);
  });
  expect(detailFetches).toBe(2);
  expect(traceFetches).toBe(1);
  expect(screen.getByTestId("fallback-trace-steps").textContent).toBe("tool_1");

  await act(async () => {
    await vi.advanceTimersByTimeAsync(13_000);
  });
  expect(traceFetches).toBe(2);
  expect(screen.getByTestId("fallback-trace-steps").textContent).toBe("tool_1,tool_2");

  stepCount = 5;
  await act(async () => {
    await vi.advanceTimersByTimeAsync(45_000);
  });
  expect(traceFetches).toBe(5);
  expect(screen.getByTestId("fallback-trace-steps").textContent).toBe("tool_1,tool_2,tool_3,tool_4,tool_5");
});

it("useRunDetail and standalone useRunTrace do not poll while document is hidden", async () => {
  let detailFetches = 0;
  let traceFetches = 0;

  mockRequest("GET", (requested) => {
    if (requested === "/api/v1/runs/run_bg_1") {
      detailFetches += 1;
      return { data: { code: "ok", data: makeRunDetail({ id: "run_bg_1" }) }, response: new Response(null) };
    }
    if (requested === "/api/v1/runs/run_bg_1/trace") {
      traceFetches += 1;
      return { data: { code: "ok", data: makeRunTrace({ run: { id: "run_bg_1" } }) }, response: new Response(null) };
    }
    throw new Error(`Unexpected GET ${requested}`);
  });

  function StandaloneHarness() {
    const run = useRunDetail("run_bg_1");
    useRunTrace("run_bg_1", isActiveStatus(run.data?.status));
    return null;
  }

  const queryClient = createProdLikeQueryClient();
  render(
    <QueryClientProvider client={queryClient}>
      <StandaloneHarness />
    </QueryClientProvider>,
  );

  await act(async () => {
    await vi.advanceTimersByTimeAsync(100);
  });
  expect(detailFetches).toBe(1);
  expect(traceFetches).toBe(1);

  await act(async () => {
    setDocumentVisibility("hidden");
    await vi.advanceTimersByTimeAsync(20_000);
  });
  expect(detailFetches).toBe(1);
  expect(traceFetches).toBe(1);
});

it("pauses trace fallback while hidden, refreshes trace on tab return even if summary is unchanged, and stops on partial terminal", async () => {
  let detailFetches = 0;
  let traceFetches = 0;
  let currentDetail = makeRunDetail({ id: "run_partial_1" });
  let currentTrace = makeRunTrace({
    run: { id: "run_partial_1" },
    timeline: [{ id: "tool_1", kind: "tool", name: "message.read", status: "succeeded" }],
  });

  mockRequest("GET", (requested) => {
    if (requested === "/api/v1/runs/run_partial_1") {
      detailFetches += 1;
      return { data: { code: "ok", data: currentDetail }, response: new Response(null) };
    }
    if (requested === "/api/v1/runs/run_partial_1/trace") {
      traceFetches += 1;
      return { data: { code: "ok", data: currentTrace }, response: new Response(null) };
    }
    throw new Error(`Unexpected GET ${requested}`);
  });

  function Harness() {
    const run = useRunDetail("run_partial_1");
    const trace = useRunTrace("run_partial_1", { active: isActiveStatus(run.data?.status), detail: run.data });
    const ids = (trace.data?.timeline ?? []).map((node) => node.id).join(",");
    return (
      <>
        <div data-testid="trace-status">{trace.data?.run?.status ?? "loading"}</div>
        <div data-testid="trace-steps">{ids}</div>
      </>
    );
  }

  const queryClient = createProdLikeQueryClient();
  render(
    <QueryClientProvider client={queryClient}>
      <Harness />
    </QueryClientProvider>,
  );

  await act(async () => {
    await vi.advanceTimersByTimeAsync(100);
  });
  expect(detailFetches).toBe(1);
  expect(traceFetches).toBe(1);
  expect(screen.getByTestId("trace-status").textContent).toBe("running");
  expect(screen.getByTestId("trace-steps").textContent).toBe("tool_1");

  currentTrace = makeRunTrace({
    run: { id: "run_partial_1" },
    timeline: [
      { id: "tool_1", kind: "tool", name: "message.read", status: "succeeded" },
      { id: "tool_2", kind: "tool", name: "table.query", status: "succeeded" },
    ],
  });

  await act(async () => {
    setDocumentVisibility("hidden");
    await vi.advanceTimersByTimeAsync(30_000);
  });
  expect(detailFetches).toBe(1);
  expect(traceFetches).toBe(1);

  await act(async () => {
    setDocumentVisibility("visible");
    await vi.advanceTimersByTimeAsync(100);
  });
  expect(detailFetches).toBe(2);
  expect(traceFetches).toBe(2);
  expect(screen.getByTestId("trace-steps").textContent).toBe("tool_1,tool_2");

  currentDetail = makeRunDetail({
    id: "run_partial_1",
    status: "partial",
    stage: "completed",
    finishedAt: "2026-12-29T10:00:40Z",
    error: "tool call limit reached",
  });
  currentTrace = makeRunTrace({
    run: {
      id: "run_partial_1",
      status: "partial",
      stage: "completed",
      finishedAt: "2026-12-29T10:00:40Z",
      error: "tool call limit reached",
    },
    timeline: [
      { id: "tool_1", kind: "tool", name: "message.read", status: "succeeded" },
      { id: "tool_2", kind: "tool", name: "table.query", status: "succeeded" },
    ],
  });

  await act(async () => {
    await vi.advanceTimersByTimeAsync(2_100);
  });
  expect(detailFetches).toBe(3);
  expect(traceFetches).toBe(3);
  expect(screen.getByTestId("trace-status").textContent).toBe("partial");

  await act(async () => {
    await vi.advanceTimersByTimeAsync(30_000);
  });
  expect(detailFetches).toBe(3);
  expect(traceFetches).toBe(3);
});

it("syncs stale active trace once when initial mount receives terminal detail alongside older running trace", async () => {
  let traceFetches = 0;

  mockRequest("GET", (requested) => {
    if (requested === "/api/v1/runs/run_race_1") {
      return {
        data: {
          code: "ok",
          data: makeRunDetail({
            id: "run_race_1",
            status: "failed",
            stage: "completed",
            finishedAt: "2026-12-29T10:00:05Z",
            error: "upstream error",
          }),
        },
        response: new Response(null),
      };
    }
    if (requested === "/api/v1/runs/run_race_1/trace") {
      traceFetches += 1;
      const status = traceFetches === 1 ? "running" : "failed";
      return {
        data: {
          code: "ok",
          data: makeRunTrace({
            run: {
              id: "run_race_1",
              status,
              stage: status === "failed" ? "completed" : "reading",
              error: status === "failed" ? "upstream error" : "",
            },
          }),
        },
        response: new Response(null),
      };
    }
    throw new Error(`Unexpected GET ${requested}`);
  });

  function Harness() {
    const run = useRunDetail("run_race_1");
    const trace = useRunTrace("run_race_1", { active: isActiveStatus(run.data?.status), detail: run.data });
    return <div data-testid="race-status">{trace.data?.run?.status ?? "loading"}</div>;
  }

  const queryClient = createProdLikeQueryClient();
  render(
    <QueryClientProvider client={queryClient}>
      <Harness />
    </QueryClientProvider>,
  );

  await act(async () => {
    await vi.advanceTimersByTimeAsync(100);
  });
  expect(traceFetches).toBe(2);
  expect(screen.getByTestId("race-status").textContent).toBe("failed");

  await act(async () => {
    await vi.advanceTimersByTimeAsync(30_000);
  });
  expect(traceFetches).toBe(2);
});

it("runDetailTraceFingerprint reflects step, cursor, usage, and status changes", () => {
  const base = makeRunDetail() as Parameters<typeof runDetailTraceFingerprint>[0];
  const baseFp = runDetailTraceFingerprint(base);
  expect(baseFp).toBe(runDetailTraceFingerprint(makeRunDetail() as Parameters<typeof runDetailTraceFingerprint>[0]));
  expect(
    runDetailTraceFingerprint(makeRunDetail({ usage: { input: 100, output: 50, total: 150 } }) as Parameters<typeof runDetailTraceFingerprint>[0]),
  ).not.toBe(baseFp);
  expect(
    runDetailTraceFingerprint(makeRunDetail({ stepsPagination: { has_more_after: true, after_cursor: "cur_200" } }) as Parameters<typeof runDetailTraceFingerprint>[0]),
  ).not.toBe(baseFp);
});

it("rereads trace once when summary advances while initial slow trace request is still in flight", async () => {
  let detailFetches = 0;
  let traceFetches = 0;
  let releaseFirstTrace: (() => void) | undefined;
  let currentDetail = makeRunDetail({
    id: "run_slow_1",
    status: "running",
    stage: "reading",
    completedSteps: 1,
    steps: [{ id: "step_1", runID: "run_slow_1", name: "read", status: "running", error: "" }],
  });

  mockRequest("GET", (requested) => {
    if (requested === "/api/v1/runs/run_slow_1") {
      detailFetches += 1;
      return { data: { code: "ok", data: currentDetail }, response: new Response(null) };
    }
    if (requested === "/api/v1/runs/run_slow_1/trace") {
      traceFetches += 1;
      if (traceFetches === 1) {
        return new Promise((resolve) => {
          releaseFirstTrace = () =>
            resolve({
              data: {
                code: "ok",
                data: makeRunTrace({
                  run: { id: "run_slow_1", status: "running", stage: "reading", completedSteps: 1 },
                  timeline: [{ id: "step_1", kind: "step", name: "read", status: "running" }],
                }),
              },
              response: new Response(null),
            });
        });
      }
      return {
        data: {
          code: "ok",
          data: makeRunTrace({
            run: { id: "run_slow_1", status: "running", stage: "processing", completedSteps: 2 },
            timeline: [
              { id: "step_1", kind: "step", name: "read", status: "succeeded" },
              { id: "step_2", kind: "step", name: "analyze", status: "running" },
            ],
          }),
        },
        response: new Response(null),
      };
    }
    throw new Error(`Unexpected GET ${requested}`);
  });

  function Harness() {
    const run = useRunDetail("run_slow_1");
    const trace = useRunTrace("run_slow_1", { active: isActiveStatus(run.data?.status), detail: run.data });
    const stepIDs = (trace.data?.timeline ?? []).map((node) => node.id).join(",");
    return <div data-testid="slow-trace-steps">{stepIDs || "loading"}</div>;
  }

  const queryClient = createProdLikeQueryClient();
  render(
    <QueryClientProvider client={queryClient}>
      <Harness />
    </QueryClientProvider>,
  );

  await act(async () => {
    await vi.advanceTimersByTimeAsync(100);
  });
  expect(detailFetches).toBe(1);
  expect(traceFetches).toBe(1);
  expect(releaseFirstTrace).toBeDefined();
  expect(screen.getByTestId("slow-trace-steps").textContent).toBe("loading");

  currentDetail = makeRunDetail({
    id: "run_slow_1",
    status: "running",
    stage: "processing",
    completedSteps: 2,
    steps: [
      { id: "step_1", runID: "run_slow_1", name: "read", status: "succeeded", error: "", finishedAt: "2026-12-29T10:00:02Z" },
      { id: "step_2", runID: "run_slow_1", name: "analyze", status: "running", error: "" },
    ],
  });

  await act(async () => {
    await vi.advanceTimersByTimeAsync(2_100);
  });
  expect(detailFetches).toBe(2);
  expect(traceFetches).toBe(1);

  await act(async () => {
    releaseFirstTrace?.();
    await vi.advanceTimersByTimeAsync(100);
  });
  expect(traceFetches).toBe(2);
  expect(screen.getByTestId("slow-trace-steps").textContent).toBe("step_1,step_2");

  await act(async () => {
    await vi.advanceTimersByTimeAsync(6_000);
  });
  expect(detailFetches).toBe(5);
  expect(traceFetches).toBe(2);
});
