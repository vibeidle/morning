// @vitest-environment jsdom
import { QueryClient, QueryClientProvider, useInfiniteQuery } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { useMemo, type ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { client, unwrap, type EventLogPage, type EventLogSummary } from "./api";
import { events, type CloudEvent } from "./events";
import { isLiveTimeRange, useEventsHubLive } from "./events-hub";

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

function makeSummary(eventID: string, status: string, seq = 1): EventLogSummary {
  return {
    sequence: seq,
    eventID,
    channelID: "ch_a",
    type: "message.created",
    domain: "channel",
    time: "2026-12-25T06:00:00Z",
    admittedAt: "2026-12-25T06:00:00Z",
    automations: [{ automationID: "atm_1", name: "Rule 1", status }],
    webhooks: [],
  };
}

function createWrapper() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  qc.setQueryData(["me"], { kind: "apikey", admin: true });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={qc}>{children}</QueryClientProvider>
  );
  return { qc, wrapper };
}

describe("useEventsHubLive (Wave 3 F4/M8 & F5/M9)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.useRealTimers();
  });

  it("F4 (M8): guards against out-of-order GET responses, clears stale patches on reconnect, and chunks >200 IDs on gap", async () => {
    const streamListeners = new Set<(ev: CloudEvent) => void>();
    const resyncListeners = new Set<() => void>();
    const gapListeners = new Set<(ev: CloudEvent) => void>();

    vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      streamListeners.add(fn);
      return () => streamListeners.delete(fn);
    });
    vi.spyOn(events, "onResync").mockImplementation((fn) => {
      resyncListeners.add(fn);
      return () => resyncListeners.delete(fn);
    });
    vi.spyOn(events, "onGap").mockImplementation((fn) => {
      gapListeners.add(fn);
      return () => gapListeners.delete(fn);
    });

    type Deferred = { resolve: (v: unknown) => void };
    const pendingGets: Array<{ ids: string[]; deferred: Deferred }> = [];
    vi.spyOn(client, "GET").mockImplementation(((_path: string, opts?: { params?: { query?: { ids?: string } } }) => {
      const ids = String(opts?.params?.query?.ids ?? "").split(",").filter(Boolean);
      return new Promise((resolve) => {
        pendingGets.push({ ids, deferred: { resolve } });
      });
    }) as never);

    const visible250 = Array.from({ length: 250 }, (_, i) => `evt_${i + 1}`);
    const refetchLog = vi.fn().mockResolvedValue({ data: { pages: [] } });
    const scrollRef = { current: { scrollTop: 0 } as HTMLDivElement };
    const { wrapper } = createWrapper();

    const { result } = renderHook(
      () =>
        useEventsHubLive({
          enabled: true,
          view: "acted",
          channelID: "",
          selectedTypes: [],
          queryKeyToken: "acted||",
          visibleIDs: visible250,
          selectedEventID: "",
          scrollRef,
          refetchLog,
        }),
      { wrapper },
    );

    await act(async () => {
      for (const fn of streamListeners) {
        fn({ id: "o1", source: "/", type: "event.outcome_updated", time: "2026-12-25T06:00:01Z", data: { eventIDs: ["evt_1"] } });
        fn({ id: "o2", source: "/", type: "event.outcome_updated", time: "2026-12-25T06:00:02Z", data: { eventIDs: ["evt_1"] } });
      }
    });
    expect(pendingGets).toHaveLength(2);

    await act(async () => {
      pendingGets[1].deferred.resolve(ok({ items: [makeSummary("evt_1", "succeeded")], hasMore: false } satisfies EventLogPage));
    });
    expect(result.current.patchedByID["evt_1"]?.automations[0].status).toBe("succeeded");

    await act(async () => {
      pendingGets[0].deferred.resolve(ok({ items: [makeSummary("evt_1", "running")], hasMore: false } satisfies EventLogPage));
    });
    expect(result.current.patchedByID["evt_1"]?.automations[0].status).toBe("succeeded");

    await act(async () => {
      for (const fn of resyncListeners) fn();
    });
    await waitFor(() => expect(result.current.patchedByID["evt_1"]).toBeUndefined());
    expect(refetchLog).toHaveBeenCalledTimes(1);

    pendingGets.length = 0;
    await act(async () => {
      for (const fn of gapListeners) {
        fn({ id: "gap_1", source: "/", type: "morning.events.gap", time: "2026-12-25T06:00:03Z", data: { dropped: 5 } });
      }
    });
    await waitFor(() => expect(pendingGets.length).toBeGreaterThanOrEqual(1));
    expect(pendingGets[0].ids).toHaveLength(200);
    await act(async () => {
      pendingGets[0].deferred.resolve(ok({ items: [], hasMore: false }));
    });
    await waitFor(() => expect(pendingGets.length).toBe(2));
    expect(pendingGets[1].ids).toHaveLength(50);
    expect(pendingGets[1].ids).toContain("evt_250");
    await act(async () => {
      pendingGets[1].deferred.resolve(ok({ items: [makeSummary("evt_250", "failed", 250)], hasMore: false }));
    });
    expect(result.current.patchedByID["evt_250"]?.automations[0].status).toBe("failed");
  });

  it("F5 (M9): excludes non-durable events, verifies filtered arrivals server-side, treats future custom to as live, and preserves debounce buffer when drawer opens", async () => {
    const streamListeners = new Set<(ev: CloudEvent) => void>();
    vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      streamListeners.add(fn);
      return () => streamListeners.delete(fn);
    });
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(events, "onGap").mockImplementation(() => () => {});

    const futureISO = new Date(Date.now() + 3600_000).toISOString();
    const pastISO = new Date(Date.now() - 3600_000).toISOString();
    expect(isLiveTimeRange(undefined)).toBe(true);
    expect(isLiveTimeRange(futureISO)).toBe(true);
    expect(isLiveTimeRange(pastISO)).toBe(false);

    const getQueries: Array<Record<string, unknown>> = [];
    vi.spyOn(client, "GET").mockImplementation((async (_path: string, opts?: { params?: { query?: Record<string, unknown> } }) => {
      const q = opts?.params?.query ?? {};
      getQueries.push(q);
      const ids = String(q.ids ?? "").split(",");
      const items: EventLogSummary[] = [];
      if (ids.includes("evt_ok")) items.push(makeSummary("evt_ok", "succeeded"));
      if (ids.includes("evt_match")) items.push(makeSummary("evt_match", "failed"));
      return ok({ items, hasMore: false });
    }) as never);

    const scrollRef = { current: { scrollTop: 0 } as HTMLDivElement };
    const { wrapper } = createWrapper();

    const { result, rerender } = renderHook(
      ({ selectedEventID }: { selectedEventID: string }) =>
        useEventsHubLive({
          enabled: true,
          view: "any",
          outcome: "any",
          channelID: "ch_a",
          selectedTypes: ["slack.*"],
          to: futureISO,
          queryKeyToken: `any|ch_a|slack.*|${futureISO}`,
          visibleIDs: ["evt_existing"],
          selectedEventID,
          scrollRef,
          refetchLog: vi.fn().mockResolvedValue({ data: { pages: [] } }),
        }),
      { wrapper, initialProps: { selectedEventID: "" } },
    );

    await act(async () => {
      for (const fn of streamListeners) {
        fn({ id: "evt_status", source: "/channels/ch_a", type: "channel.status", time: new Date().toISOString(), data: { online: true } });
        fn({ id: "evt_other_ch", source: "/channels/ch_b", type: "slack.alert", time: new Date().toISOString(), data: {} });
        fn({ id: "evt_ok", source: "/channels/ch_a", type: "slack.alert", time: new Date().toISOString(), data: {} });
      }
    });

    await waitFor(() => expect(getQueries.some((q) => String(q.ids ?? "").includes("evt_ok"))).toBe(true));
    rerender({ selectedEventID: "evt_existing" });
    await waitFor(() => expect(result.current.pendingCount).toBe(1));

    const { result: actedResult } = renderHook(
      () =>
        useEventsHubLive({
          enabled: true,
          view: "acted",
          outcome: "acted",
          channelID: "ch_a",
          selectedTypes: ["slack.*"],
          queryKeyToken: "acted|ch_a|slack.*",
          visibleIDs: ["evt_existing"],
          selectedEventID: "evt_existing",
          scrollRef,
          refetchLog: vi.fn().mockResolvedValue({ data: { pages: [] } }),
        }),
      { wrapper },
    );

    await act(async () => {
      for (const fn of streamListeners) {
        fn({ id: "o_unmatched", source: "/", type: "event.outcome_updated", time: new Date().toISOString(), data: { eventIDs: ["evt_wrong_ch"] } });
      }
    });
    await waitFor(() => expect(getQueries.some((q) => String(q.ids ?? "").includes("evt_wrong_ch"))).toBe(true));
    expect(actedResult.current.pendingCount).toBe(0);

    await act(async () => {
      for (const fn of streamListeners) {
        fn({ id: "o_matched", source: "/", type: "event.outcome_updated", time: new Date().toISOString(), data: { eventIDs: ["evt_match"] } });
      }
    });
    await waitFor(() => expect(actedResult.current.pendingCount).toBe(1));
  });

  it("Wave 3 M3: fetchNextPage before and after outcome GET preserves page-1 succeeded dot without reverting to running", async () => {
    const streamListeners = new Set<(ev: CloudEvent) => void>();
    vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      streamListeners.add(fn);
      return () => streamListeners.delete(fn);
    });
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(events, "onGap").mockImplementation(() => () => {});

    let resolveDelayedOutcome: ((v: unknown) => void) | undefined;
    vi.spyOn(client, "GET").mockImplementation(((_path: string, opts?: { params?: { query?: { ids?: string; after?: string } } }) => {
      const q = opts?.params?.query ?? {};
      if (q.ids === "evt_p1_a") {
        return Promise.resolve(ok({ items: [makeSummary("evt_p1_a", "succeeded", 20)], hasMore: false }));
      }
      if (q.ids === "evt_p1_b") {
        return new Promise((resolve) => {
          resolveDelayedOutcome = resolve;
        });
      }
      if (!q.after) {
        return Promise.resolve(
          ok({
            items: [makeSummary("evt_p1_a", "running", 20), makeSummary("evt_p1_b", "running", 19)],
            hasMore: true,
            nextCursor: "19",
          } satisfies EventLogPage),
        );
      }
      if (q.after === "19") {
        return Promise.resolve(
          ok({
            items: [makeSummary("evt_p2", "succeeded", 18)],
            hasMore: true,
            nextCursor: "18",
          } satisfies EventLogPage),
        );
      }
      return Promise.resolve(
        ok({
          items: [makeSummary("evt_p3", "succeeded", 17)],
          hasMore: false,
        } satisfies EventLogPage),
      );
    }) as never);

    const scrollRef = { current: { scrollTop: 0 } as HTMLDivElement };
    const { wrapper } = createWrapper();

    const { result } = renderHook(
      () => {
        const logQuery = useInfiniteQuery({
          queryKey: ["events-log", "m3"],
          initialPageParam: undefined as string | undefined,
          queryFn: ({ pageParam }) =>
            unwrap<EventLogPage>(
              client.GET("/api/v1/events/log", {
                params: { query: { outcome: "acted", limit: 2, ...(pageParam ? { after: pageParam } : {}) } as never },
              }),
            ),
          getNextPageParam: (last) => (last.hasMore && last.nextCursor ? last.nextCursor : undefined),
        });
        const visibleIDs = useMemo(
          () => (logQuery.data?.pages ?? []).flatMap((p) => p.items.map((i) => i.eventID)),
          [logQuery.data],
        );
        const live = useEventsHubLive({
          enabled: true,
          view: "acted",
          outcome: "acted",
          channelID: "",
          selectedTypes: [],
          queryKeyToken: "acted|m3",
          baseDataUpdatedAt: logQuery.dataUpdatedAt,
          firstPage: logQuery.data?.pages?.[0],
          pageCount: logQuery.data?.pages?.length ?? 0,
          visibleIDs,
          selectedEventID: "",
          scrollRef,
          refetchLog: () => logQuery.refetch(),
        });
        const mergedItems = useMemo(
          () =>
            (logQuery.data?.pages ?? []).flatMap((p) =>
              p.items.map((item) => live.patchedByID[item.eventID] ?? item),
            ),
          [live.patchedByID, logQuery.data],
        );
        return { logQuery, mergedItems };
      },
      { wrapper },
    );

    await waitFor(() => expect(result.current.mergedItems).toHaveLength(2));
    expect(result.current.mergedItems[0].automations[0].status).toBe("running");

    await act(async () => {
      for (const fn of streamListeners) {
        fn({ id: "o_a", source: "/", type: "event.outcome_updated", time: "2026-12-25T06:00:01Z", data: { eventIDs: ["evt_p1_a"] } });
      }
    });
    await waitFor(() => expect(result.current.mergedItems[0].automations[0].status).toBe("succeeded"));

    await act(async () => {
      await result.current.logQuery.fetchNextPage();
    });
    await waitFor(() => expect(result.current.mergedItems).toHaveLength(3));
    expect(result.current.mergedItems[0].automations[0].status).toBe("succeeded");

    await act(async () => {
      for (const fn of streamListeners) {
        fn({ id: "o_b", source: "/", type: "event.outcome_updated", time: "2026-12-25T06:00:02Z", data: { eventIDs: ["evt_p1_b"] } });
      }
    });
    await waitFor(() => expect(resolveDelayedOutcome).toBeDefined());
    await act(async () => {
      await result.current.logQuery.fetchNextPage();
    });
    await waitFor(() => expect(result.current.mergedItems).toHaveLength(4));
    await act(async () => {
      resolveDelayedOutcome?.(ok({ items: [makeSummary("evt_p1_b", "succeeded", 19)], hasMore: false }));
    });
    await waitFor(() => expect(result.current.mergedItems[1].automations[0].status).toBe("succeeded"));
    expect(result.current.mergedItems[0].automations[0].status).toBe("succeeded");
  });

  it("Wave 3 M4: handles late-reported source time, excludes Link-only frames, applies dynamic 15m preset from, and counts all+automationID delayed hits", async () => {
    const streamListeners = new Set<(ev: CloudEvent) => void>();
    vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      streamListeners.add(fn);
      return () => streamListeners.delete(fn);
    });
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(events, "onGap").mockImplementation(() => () => {});

    const nowMs = Date.now();
    const from13 = new Date(nowMs - 3600_000).toISOString();
    const to15 = new Date(nowMs + 3600_000).toISOString();
    const olderSourceTime = new Date(nowMs - 5400_000).toISOString();
    const preset15mFrom = new Date(nowMs - 15 * 60_000).toISOString();

    let automationMatchedYet = false;
    const seenQueries: Array<Record<string, unknown>> = [];
    vi.spyOn(client, "GET").mockImplementation((async (_path: string, opts?: { params?: { query?: Record<string, unknown> } }) => {
      const q = opts?.params?.query ?? {};
      seenQueries.push(q);
      const ids = String(q.ids ?? "").split(",");
      const items: EventLogSummary[] = [];
      if (ids.includes("evt_late_durable")) {
        items.push(makeSummary("evt_late_durable", "succeeded"));
      }
      if (ids.includes("evt_delayed_auto") && q.automationID === "atm_target" && automationMatchedYet) {
        items.push(makeSummary("evt_delayed_auto", "succeeded"));
      }
      return ok({ items, hasMore: false });
    }) as never);

    const scrollRef = { current: { scrollTop: 0 } as HTMLDivElement };
    const { wrapper } = createWrapper();

    const { result: customRes } = renderHook(
      () =>
        useEventsHubLive({
          enabled: true,
          view: "any",
          outcome: "any",
          channelID: "ch_a",
          selectedTypes: [],
          resolveTimeBounds: () => ({ from: from13, to: to15 }),
          queryKeyToken: `any|ch_a|${from13}|${to15}`,
          visibleIDs: ["evt_existing"],
          selectedEventID: "evt_existing",
          scrollRef,
          refetchLog: vi.fn().mockResolvedValue({ data: { pages: [] } }),
        }),
      { wrapper },
    );

    await act(async () => {
      for (const fn of streamListeners) {
        fn({ id: "evt_late_durable", source: "/channels/ch_a", type: "rpa.tick", time: olderSourceTime, data: {} });
        fn({ id: "evt_link_volatile", source: "/channels/ch_a", type: "rpa.tick", time: new Date().toISOString(), data: {} });
      }
    });
    await waitFor(() => expect(customRes.current.pendingCount).toBe(1));

    const { result: presetRes } = renderHook(
      () =>
        useEventsHubLive({
          enabled: true,
          view: "acted",
          outcome: "acted",
          channelID: "",
          selectedTypes: [],
          resolveTimeBounds: () => ({ from: preset15mFrom }),
          queryKeyToken: "acted|15m",
          visibleIDs: ["evt_existing"],
          selectedEventID: "evt_existing",
          scrollRef,
          refetchLog: vi.fn().mockResolvedValue({ data: { pages: [] } }),
        }),
      { wrapper },
    );

    await act(async () => {
      for (const fn of streamListeners) {
        fn({ id: "o_old_redeliver", source: "/", type: "event.outcome_updated", time: new Date().toISOString(), data: { eventIDs: ["evt_hour_old"] } });
      }
    });
    await waitFor(() =>
      expect(seenQueries.some((q) => String(q.ids ?? "").includes("evt_hour_old") && q.from === preset15mFrom)).toBe(true),
    );
    expect(presetRes.current.pendingCount).toBe(0);

    const { result: autoRes } = renderHook(
      () =>
        useEventsHubLive({
          enabled: true,
          view: "any",
          outcome: "any",
          channelID: "",
          selectedTypes: [],
          automationID: "atm_target",
          queryKeyToken: "any|atm_target",
          visibleIDs: ["evt_existing"],
          selectedEventID: "evt_existing",
          scrollRef,
          refetchLog: vi.fn().mockResolvedValue({ data: { pages: [] } }),
        }),
      { wrapper },
    );

    await act(async () => {
      for (const fn of streamListeners) {
        fn({ id: "evt_delayed_auto", source: "/channels/ch_a", type: "rpa.tick", time: new Date().toISOString(), data: {} });
      }
    });
    await waitFor(() =>
      expect(seenQueries.some((q) => String(q.ids ?? "").includes("evt_delayed_auto") && q.automationID === "atm_target")).toBe(true),
    );
    expect(autoRes.current.pendingCount).toBe(0);

    automationMatchedYet = true;
    await act(async () => {
      for (const fn of streamListeners) {
        fn({ id: "o_delayed_auto", source: "/", type: "event.outcome_updated", time: new Date().toISOString(), data: { eventIDs: ["evt_delayed_auto"] } });
      }
    });
    await waitFor(() => expect(autoRes.current.pendingCount).toBe(1));
  });

  it("M1: verifies channel-less plugin.<pkg>.<name> WS arrivals when no channel filter is set and ignores them when a channel filter is active", async () => {
    const streamListeners = new Set<(ev: CloudEvent) => void>();
    vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      streamListeners.add(fn);
      return () => streamListeners.delete(fn);
    });
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(events, "onGap").mockImplementation(() => () => {});

    const seenQueries: Array<Record<string, unknown>> = [];
    vi.spyOn(client, "GET").mockImplementation((async (_path: string, opts?: { params?: { query?: Record<string, unknown> } }) => {
      const q = opts?.params?.query ?? {};
      seenQueries.push(q);
      const ids = String(q.ids ?? "").split(",");
      const items: EventLogSummary[] = [];
      for (const id of ids) {
        if (id.startsWith("evt_plugin_")) {
          items.push({ ...makeSummary(id, "succeeded"), channelID: "", type: "plugin.cycle-guard.ping" });
        }
      }
      return ok({ items, hasMore: false });
    }) as never);

    const scrollRef = { current: { scrollTop: 0 } as HTMLDivElement };
    const { wrapper } = createWrapper();

    const { result: allUnfiltered } = renderHook(
      () =>
        useEventsHubLive({
          enabled: true,
          view: "any",
          outcome: "any",
          channelID: "",
          selectedTypes: [],
          queryKeyToken: "any|all|unfiltered",
          visibleIDs: ["evt_existing"],
          selectedEventID: "evt_existing",
          scrollRef,
          refetchLog: vi.fn().mockResolvedValue({ data: { pages: [] } }),
        }),
      { wrapper },
    );

    const { result: exactType } = renderHook(
      () =>
        useEventsHubLive({
          enabled: true,
          view: "any",
          outcome: "any",
          channelID: "",
          selectedTypes: ["plugin.cycle-guard.ping"],
          queryKeyToken: "any|all|plugin.cycle-guard.ping",
          visibleIDs: ["evt_existing"],
          selectedEventID: "evt_existing",
          scrollRef,
          refetchLog: vi.fn().mockResolvedValue({ data: { pages: [] } }),
        }),
      { wrapper },
    );

    const { result: channelFiltered } = renderHook(
      () =>
        useEventsHubLive({
          enabled: true,
          view: "any",
          outcome: "any",
          channelID: "ch_a",
          selectedTypes: [],
          queryKeyToken: "any|ch_a|unfiltered",
          visibleIDs: ["evt_existing"],
          selectedEventID: "evt_existing",
          scrollRef,
          refetchLog: vi.fn().mockResolvedValue({ data: { pages: [] } }),
        }),
      { wrapper },
    );

    await act(async () => {
      for (const fn of streamListeners) {
        fn({ id: "evt_plugin_lifecycle", source: "/plugins/cycle-guard", type: "plugin.changed", time: new Date().toISOString(), data: { name: "cycle-guard" } });
        fn({ id: "evt_plugin_1", source: "/", type: "plugin.cycle-guard.ping", time: new Date().toISOString(), data: { step: 0 } });
      }
    });

    await waitFor(() => {
      expect(allUnfiltered.current.pendingCount).toBe(1);
      expect(exactType.current.pendingCount).toBe(1);
    });
    expect(seenQueries.some((q) => String(q.ids ?? "").includes("evt_plugin_lifecycle"))).toBe(false);
    expect(seenQueries.some((q) => q.channelID === "ch_a" && String(q.ids ?? "").includes("evt_plugin_1"))).toBe(false);
    expect(channelFiltered.current.pendingCount).toBe(0);
  });
});
