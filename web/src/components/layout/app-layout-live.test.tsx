// @vitest-environment jsdom
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, render } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { attentionKeys } from "@/lib/attention";
import { events, type CloudEvent } from "@/lib/events";
import { RUN_LIVE_COALESCE_MS, runKeys } from "@/lib/runs";
import { chooseLocale } from "@/locales/locale-state";
import { AppLayout } from "./app-layout";

vi.hoisted(() => {
  window.scrollTo = () => {};
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;
});

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-18T10:00:00Z"));
  chooseLocale("zh-Hans");
});

afterEach(() => {
  cleanup();
  chooseLocale("");
  vi.restoreAllMocks();
  vi.useRealTimers();
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;

it("Wave 4 M5: AppLayout coalesces 100 pending_action.updated frames into <=2 attention GETs and refreshes affected terminal Run list & detail", async () => {
  const listeners = new Set<(event: CloudEvent) => void>();
  vi.spyOn(events, "subscribe").mockImplementation((fn) => {
    listeners.add(fn);
    return () => {
      listeners.delete(fn);
    };
  });

  let serverPendingCount = 1;
  let attentionGets = 0;
  let runListGets = 0;
  let runDetailGets = 0;
  let directActionGets = 0;

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/attention") {
      attentionGets += 1;
      return ok({
        counts: { all: serverPendingCount, outbox: 0, action: serverPendingCount, question: 0, attention: 0 },
        truncated: false,
        items: [],
      });
    }
    return ok({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });

  function ActiveRunsObserver() {
    useQuery({
      queryKey: runKeys.list({ view: "all" }),
      queryFn: async () => {
        runListGets += 1;
        return {
          runs: [{ id: "run_term_1", status: "succeeded", producedAttentionCount: serverPendingCount }],
          queued: [],
          unrecordedTerminals: [],
        };
      },
    });
    useQuery({
      queryKey: runKeys.detail("run_term_1"),
      queryFn: async () => {
        runDetailGets += 1;
        return {
          id: "run_term_1",
          status: "succeeded",
          producedAttention:
            serverPendingCount > 0
              ? [{ kind: "pending_action", id: "act_1", title: "待批动作", status: "pending", bucket: "action" }]
              : [],
        };
      },
    });
    useQuery({
      queryKey: attentionKeys.directAction("act_1"),
      queryFn: async () => {
        directActionGets += 1;
        return {
          id: "act_1",
          runID: "run_term_1",
          state: serverPendingCount > 0 ? "pending" : "succeeded",
        };
      },
    });
    return <div data-testid="observer-mounted">ok</div>;
  }

  const root = createRootRoute({ component: AppLayout });
  const page = createRoute({
    getParentRoute: () => root,
    path: "/runs",
    component: ActiveRunsObserver,
  });
  const router = createRouter({
    routeTree: root.addChildren([page]),
    history: createMemoryHistory({ initialEntries: ["/runs"] }),
  });

  render(
    <QueryClientProvider client={query}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );

  for (let i = 0; i < 6; i += 1) {
    await act(async () => {
      await Promise.resolve();
    });
  }

  expect(attentionGets).toBeGreaterThanOrEqual(1);
  expect(runListGets).toBe(1);
  expect(runDetailGets).toBe(1);
  expect(directActionGets).toBe(1);
  expect(listeners.size).toBeGreaterThan(0);

  const attentionBefore = attentionGets;
  const listBefore = runListGets;
  const detailBefore = runDetailGets;
  const directBefore = directActionGets;

  serverPendingCount = 0;

  for (let i = 1; i <= 100; i += 1) {
    await act(async () => {
      vi.advanceTimersByTime(5);
      const evt: CloudEvent = {
        id: `pa_evt_${i}`,
        source: `/pending-actions/act_${i}`,
        type: "pending_action.updated",
        data: {
          actionID: `act_${i}`,
          state: "succeeded",
          runID: i === 1 ? "run_term_1" : `run_other_${i}`,
        },
      };
      for (const fn of listeners) fn(evt);
      await Promise.resolve();
      await Promise.resolve();
    });
  }

  await act(async () => {
    vi.advanceTimersByTime(2500);
    await Promise.resolve();
    await Promise.resolve();
  });

  const attentionDelta = attentionGets - attentionBefore;
  expect(attentionDelta).toBeGreaterThanOrEqual(1);
  expect(attentionDelta).toBeLessThanOrEqual(2);

  expect(runListGets - listBefore).toBeGreaterThanOrEqual(1);
  expect(runListGets - listBefore).toBeLessThanOrEqual(2);
  expect(runDetailGets - detailBefore).toBeGreaterThanOrEqual(1);
  expect(runDetailGets - detailBefore).toBeLessThanOrEqual(2);
  expect(directActionGets - directBefore).toBeGreaterThanOrEqual(1);
  expect(directActionGets - directBefore).toBeLessThanOrEqual(2);

  const listData = query.getQueryData<{ runs: Array<{ producedAttentionCount: number }> }>(runKeys.list({ view: "all" }));
  const detailData = query.getQueryData<{ producedAttention: unknown[] }>(runKeys.detail("run_term_1"));
  const directData = query.getQueryData<{ state: string }>(attentionKeys.directAction("act_1"));
  expect(listData?.runs[0].producedAttentionCount).toBe(0);
  expect(detailData?.producedAttention).toEqual([]);
  expect(directData?.state).toBe("succeeded");

  const attAfter = attentionGets;
  const listAfter = runListGets;
  const detailAfter = runDetailGets;
  const directAfter = directActionGets;
  await act(async () => {
    vi.advanceTimersByTime(RUN_LIVE_COALESCE_MS * 2);
    for (let i = 1; i <= 10; i += 1) {
      const evt: CloudEvent = {
        id: `pa_replay_${i}`,
        source: `/pending-actions/act_${i}`,
        type: "pending_action.updated",
        data: {
          actionID: `act_${i}`,
          state: "succeeded",
          runID: i === 1 ? "run_term_1" : `run_other_${i}`,
        },
      };
      for (const fn of listeners) fn(evt);
    }
    vi.advanceTimersByTime(RUN_LIVE_COALESCE_MS * 2);
    await Promise.resolve();
    await Promise.resolve();
  });
  expect(attentionGets).toBe(attAfter);
  expect(runListGets).toBe(listAfter);
  expect(runDetailGets).toBe(detailAfter);
  expect(directActionGets).toBe(directAfter);
});
