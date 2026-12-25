// @vitest-environment jsdom
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, render } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { useAttentionLiveRefresh, attentionKeys } from "./attention";
import { events, type CloudEvent } from "./events";
import { RUN_LIVE_COALESCE_MS, runKeys, useRunEvents } from "./runs";

vi.mock("./auth", () => ({
  useSession: () => ({ user: { admin: true }, isAdmin: true }),
}));

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-18T10:00:00Z"));
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

it("S-7: coalesces 100 burst run.finished frames into <=2 list refreshes per 1200ms window and deduplicates duplicate terminal versions", async () => {
  let listener: ((event: CloudEvent) => void) | undefined;
  vi.spyOn(events, "subscribe").mockImplementation((fn) => {
    listener = fn;
    return () => {
      listener = undefined;
    };
  });

  let listFetches = 0;
  let targetDetailFetches = 0;
  let otherDetailFetches = 0;

  function Harness() {
    useRunEvents(RUN_LIVE_COALESCE_MS);
    useQuery({
      queryKey: runKeys.list({ view: "all" }),
      queryFn: async () => {
        listFetches += 1;
        return { runs: [], queued: [], unrecordedTerminals: [] };
      },
    });
    useQuery({
      queryKey: runKeys.detail("run_burst_1"),
      queryFn: async () => {
        targetDetailFetches += 1;
        return { id: "run_burst_1", status: "running" };
      },
    });
    useQuery({
      queryKey: runKeys.detail("run_unrelated"),
      queryFn: async () => {
        otherDetailFetches += 1;
        return { id: "run_unrelated", status: "succeeded" };
      },
    });
    return null;
  }

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <Harness />
    </QueryClientProvider>,
  );

  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
  expect(listFetches).toBe(1);
  expect(targetDetailFetches).toBe(1);
  expect(otherDetailFetches).toBe(1);
  expect(listener).toBeDefined();

  await act(async () => {
    for (let i = 1; i <= 100; i += 1) {
      vi.advanceTimersByTime(5);
      listener!({
        id: `evt_${i}`,
        source: `/runs/run_burst_${i}`,
        type: "run.finished",
        data: { runID: `run_burst_${i}`, status: "succeeded", finishedAt: "2026-12-18T10:00:01Z" },
      });
    }
    await Promise.resolve();
    await Promise.resolve();
  });

  expect(listFetches).toBe(2);
  expect(targetDetailFetches).toBe(2);
  expect(otherDetailFetches).toBe(1);

  await act(async () => {
    vi.advanceTimersByTime(RUN_LIVE_COALESCE_MS);
    await Promise.resolve();
    await Promise.resolve();
  });
  expect(listFetches).toBe(3);
  expect(targetDetailFetches).toBe(2);
  expect(otherDetailFetches).toBe(1);

  await act(async () => {
    vi.advanceTimersByTime(RUN_LIVE_COALESCE_MS * 2);
    for (let i = 1; i <= 20; i += 1) {
      listener!({
        id: `dup_${i}`,
        source: `/runs/run_burst_${i}`,
        type: "run.finished",
        data: { runID: `run_burst_${i}`, status: "succeeded", finishedAt: "2026-12-18T10:00:01Z" },
      });
    }
    vi.advanceTimersByTime(RUN_LIVE_COALESCE_MS * 2);
    await Promise.resolve();
    await Promise.resolve();
  });
  expect(listFetches).toBe(3);
  expect(targetDetailFetches).toBe(2);
});

it("S-7: coalesces 100 burst attention/outbox events per exact active queryKey without request storm or count drift", async () => {
  let listener: ((event: CloudEvent) => void) | undefined;
  vi.spyOn(events, "subscribe").mockImplementation((fn) => {
    listener = fn;
    return () => {
      listener = undefined;
    };
  });

  let attentionFetches = 0;
  function AttentionHarness() {
    useAttentionLiveRefresh(RUN_LIVE_COALESCE_MS);
    useQuery({
      queryKey: attentionKeys.bucket("all", "", ""),
      queryFn: async () => {
        attentionFetches += 1;
        return { items: [], counts: { all: attentionFetches } };
      },
    });
    return null;
  }

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <AttentionHarness />
    </QueryClientProvider>,
  );

  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
  expect(attentionFetches).toBe(1);

  await act(async () => {
    for (let i = 1; i <= 100; i += 1) {
      vi.advanceTimersByTime(5);
      listener!({
        id: `att_evt_${i}`,
        source: `/outbox/obx_${i}`,
        type: "outbox.drafted",
        data: { outboxID: `obx_${i}`, status: "draft", revision: 1 },
      });
    }
    await Promise.resolve();
    await Promise.resolve();
  });
  expect(attentionFetches).toBe(2);

  await act(async () => {
    vi.advanceTimersByTime(RUN_LIVE_COALESCE_MS);
    await Promise.resolve();
    await Promise.resolve();
  });
  expect(attentionFetches).toBe(3);
});

it("refreshes attention and runs on outbox.updated without swallowing distinct non-terminal edits", async () => {
  let listener: ((event: CloudEvent) => void) | undefined;
  vi.spyOn(events, "subscribe").mockImplementation((fn) => {
    listener = fn;
    return () => {
      listener = undefined;
    };
  });

  let attentionFetches = 0;
  function OutboxUpdatedHarness() {
    useAttentionLiveRefresh(RUN_LIVE_COALESCE_MS);
    useQuery({
      queryKey: attentionKeys.bucket("all", "", ""),
      queryFn: async () => {
        attentionFetches += 1;
        return { items: [], counts: { all: attentionFetches } };
      },
    });
    return null;
  }

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <OutboxUpdatedHarness />
    </QueryClientProvider>,
  );

  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
  expect(attentionFetches).toBe(1);

  await act(async () => {
    listener!({
      id: "evt_ob_upd_1",
      source: "/outbox/obx_sched",
      type: "outbox.updated",
      data: { outboxID: "obx_sched", status: "scheduled", revision: 2 },
    });
    await Promise.resolve();
    await Promise.resolve();
  });
  expect(attentionFetches).toBe(2);

  await act(async () => {
    vi.advanceTimersByTime(RUN_LIVE_COALESCE_MS * 2);
    listener!({
      id: "evt_ob_upd_2",
      source: "/outbox/obx_sched",
      type: "outbox.updated",
      data: { outboxID: "obx_sched", status: "scheduled", revision: 2 },
    });
    await Promise.resolve();
    await Promise.resolve();
  });
  expect(attentionFetches).toBe(3);
});
