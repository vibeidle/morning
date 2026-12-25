// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { client, type EventDetail, type EventLogSummary } from "@/lib/api";
import { events, type CloudEvent } from "@/lib/events";
import { chooseLocale } from "@/locales/locale-state";
import { eventsText } from "@/locales/events";
import EventsPage from "./events";

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = ((query: string) => ({
    matches: query.includes("min-width"),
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

const sampleEvents: EventLogSummary[] = [
  {
    sequence: 102,
    eventID: "evt_msg_1",
    channelID: "ch_dc",
    type: "message.created",
    domain: "channel",
    sessionID: "s1",
    messageID: "msg_1",
    senderID: "王磊",
    isMentionSelf: true,
    time: "2026-12-25T06:34:12.000Z",
    admittedAt: "2026-12-25T06:34:12.000Z",
    automations: Array.from({ length: 13 }, (_, idx) => ({
      automationID: `atm_${idx}`,
      name: `规则 ${idx + 1}`,
      status: idx === 11 || idx === 12 ? "failed" : idx === 0 ? "running" : "succeeded",
    })),
    webhooks: [
      { webhookID: "wh_1", name: "工单系统同步", status: "succeeded", statusCode: 200 },
    ],
  },
  {
    sequence: 101,
    eventID: "evt_custom_1",
    channelID: "ch_sl",
    type: "slack.database.changed",
    domain: "channel",
    time: "2026-12-25T06:31:40.000Z",
    admittedAt: "2026-12-25T06:31:40.000Z",
    automations: [],
    webhooks: [
      { webhookID: "wh_1", name: "工单系统同步", status: "failed", statusCode: 0, possiblyDropped: true },
    ],
  },
];

const sampleDetail: EventDetail = {
  eventID: "evt_msg_1",
  evaluation: "recorded",
  sequence: 102,
  channelID: "ch_dc",
  type: "message.created",
  domain: "channel",
  sessionID: "s1",
  messageID: "msg_1",
  senderID: "王磊",
  isMentionSelf: true,
  time: "2026-12-25T06:34:12.000Z",
  admittedAt: "2026-12-25T06:34:12.000Z",
  coverageFrom: "2026-12-20T06:00:00.000Z",
  executions: [
    {
      sequence: 102,
      automationID: "atm_1",
      automationName: "客户问题分诊",
      status: "coalesced",
      coalesce: "latest",
      coalescedToSeq: 103,
      finalRunID: "run_final_1",
      finalRunAt: "2026-12-25T06:35:00.000Z",
      attempts: [],
      updatedAt: "2026-12-25T06:34:13.000Z",
    },
  ],
  webhookCalls: [
    {
      id: "whc_1",
      attemptNo: 1,
      webhookID: "wh_1",
      eventID: "evt_msg_1",
      eventType: "message.created",
      url: "https://hooks.example.com/events",
      status: "failed",
      statusCode: 503,
      error: "HTTP 503",
      durationMs: 312,
      startedAt: "2026-12-25T06:34:12.000Z",
      finishedAt: "2026-12-25T06:34:12.312Z",
    },
  ],
  possibleWebhookDrops: [
    {
      webhookID: "wh_1",
      webhookName: "工单系统同步",
      dropID: "whd_1",
      startedAt: "2026-12-25T06:02:00.000Z",
      endedAt: "2026-12-25T06:05:00.000Z",
      dropped: 279,
    },
  ],
};

function mountEvents(initialPath = "/events") {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app" });
  const eventsRoute = createRoute({
    getParentRoute: () => app,
    path: "/events",
    validateSearch: (s: Record<string, unknown>) => s,
    component: EventsPage,
  });
  const stub = (path: string) =>
    createRoute({ getParentRoute: () => app, path, component: () => null });
  const router = createRouter({
    routeTree: root.addChildren([
      app.addChildren([
        eventsRoute,
        stub("/attention"),
        stub("/outbox"),
        stub("/bots"),
        stub("/automations"),
        stub("/runs"),
        stub("/runs/$runID"),
        stub("/chat/$channelID/$sessionID"),
        stub("/webhooks/$webhookID"),
      ]),
    ]),
    history: createMemoryHistory({ initialEntries: [initialPath] }),
  });
  return render(
    <QueryClientProvider client={query}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

describe("EventsPage", () => {
  beforeEach(() => {
    chooseLocale("zh-Hans");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("renders column order, translated vs raw event names, 3x3 overflow dot matrix, and drawer 3-section chain with diagnose & redeliver", async () => {
    const logQueries: Array<Record<string, unknown>> = [];
    const postCalls: string[] = [];

    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(client, "GET").mockImplementation((async (
      path: string,
      opts?: { params?: { query?: Record<string, unknown> } },
    ) => {
      if (path === "/api/v1/events/log") {
        logQueries.push(opts?.params?.query ?? {});
        return ok({
          items: sampleEvents,
          hasMore: false,
          coverageFrom: "2026-12-20T06:00:00.000Z",
        });
      }
      if (path === "/api/v1/events/log/{eventID}") {
        return ok(sampleDetail);
      }
      if (path === "/api/v1/events/types") {
        return ok({
          items: [
            { type: "message.created", builtin: true, domain: "channel", durable: true, webhookEligible: true, automationEligible: false },
            { type: "message.updated", builtin: true, domain: "channel", durable: false, webhookEligible: true, automationEligible: false },
            { type: "message.removed", builtin: true, domain: "channel", durable: false, webhookEligible: true, automationEligible: false },
            { type: "subsession.updated", builtin: true, domain: "channel", durable: true, webhookEligible: true, automationEligible: true },
            { type: "channel.updated", builtin: true, domain: "channel", durable: true, webhookEligible: true, automationEligible: true },
            { type: "channel.status", builtin: true, domain: "channel", durable: false, webhookEligible: true, automationEligible: false },
            { type: "run.finished", builtin: true, domain: "automation", durable: false, webhookEligible: true, automationEligible: false },
            { type: "pending_action.updated", builtin: true, domain: "automation", durable: false, webhookEligible: true, automationEligible: false },
            { type: "outbox.drafted", builtin: true, domain: "automation", durable: false, webhookEligible: true, automationEligible: false },
            { type: "outbox.finished", builtin: true, domain: "automation", durable: false, webhookEligible: true, automationEligible: false },
            { type: "bot.updated", builtin: true, domain: "system", durable: false, webhookEligible: true, automationEligible: false },
            { type: "plugin.changed", builtin: true, domain: "system", durable: false, webhookEligible: true, automationEligible: false },
            { type: "plugin.config_changed", builtin: true, domain: "system", durable: false, webhookEligible: true, automationEligible: false },
            { type: "plugin.view_event", builtin: true, domain: "system", durable: false, webhookEligible: false, automationEligible: false },
            { type: "slack.database.changed", builtin: false, domain: "channel", durable: true, webhookEligible: true, automationEligible: true },
            { type: "rpa.invoice.failed", builtin: false, domain: "channel", durable: true, webhookEligible: true, automationEligible: true },
          ],
        });
      }
      if (path === "/api/v1/events/health") {
        return ok({
          coverageFrom: "2026-12-20T06:00:00.000Z",
          channels: [
            { channelID: "ch_dc", channelType: "discord", name: "Discord · Alice", online: true, lastEventAt: "2026-12-25T06:34:12.000Z" },
            { channelID: "ch_sl", channelType: "slack", name: "Slack 工作区", online: false },
          ],
          consumer: { lag: 0, tailSeq: 102, floorSeq: 1, consumerSeq: 102, gapsCount: 0 },
          drops: { hubSubDropped: 0, hubObserverDropped: 0, hubWSDropped: 0, webhookUnackedDrops: 279 },
        });
      }
      if (path === "/api/v1/channels") {
        return ok({
          items: [
            { id: "ch_dc", type: "discord", name: "Discord · Alice", online: true },
            { id: "ch_sl", type: "slack", name: "Slack 工作区", online: false },
          ],
          pagination: {},
        });
      }
      if (path === "/api/v1/webhooks") {
        return ok({
          items: [
            {
              id: "wh_1",
              name: "工单系统同步",
              url: "https://hooks.example.com/events",
              secret: "whsec_1234567890",
              scope: {},
              events: ["message.created"],
              status: "enabled",
              metadata: {},
              delivered24h: 10,
              delivered24hCapped: false,
              failed24h: 1,
              unackedDrops: 279,
              drops: [],
              createdAt: "2026-12-20T00:00:00Z",
              updatedAt: "2026-12-25T00:00:00Z",
            },
          ],
        });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      postCalls.push(path);
      if (path === "/api/v1/events/log/{eventID}/diagnose") {
        return ok({
          eventID: "evt_msg_1",
          items: [
            {
              automationID: "atm_1",
              name: "客户情绪标注",
              enabled: true,
              ruleUpdatedAt: "2026-12-25T06:35:00Z",
              ruleUpdatedAfterEvent: true,
              matched: false,
              reason: "sender_not_allowed",
            },
          ],
        });
      }
      if (path === "/api/v1/webhooks/{webhookID}/calls/{callID}/redeliver") {
        return ok({ id: "whc_2", attemptNo: 2, status: "succeeded", statusCode: 200 });
      }
      return ok({});
    }) as never);

    const { container } = mountEvents("/events");

    const header = await waitFor(() => {
      const el = container.querySelector("[data-events-header]");
      expect(el).not.toBeNull();
      return el!;
    });
    const headerCols = [...header.querySelectorAll("span")].map((s) => s.textContent?.trim());
    expect(headerCols).toEqual(["事件", "自动化", "Webhook", "来源", "时间"]);

    expect(await screen.findByText("新消息")).toBeTruthy();
    expect(screen.getByText("slack.database.changed")).toBeTruthy();

    expect(screen.getByText("+5")).toBeTruthy();

    expect(container.querySelector("[data-events-floor]")?.textContent).toContain("保留自");

    fireEvent.click(screen.getByRole("button", { name: eventsText.typeFilterAria }));
    const typeInput = screen.getByRole("textbox", { name: eventsText.typeSearchAria });
    fireEvent.change(typeInput, { target: { value: "slack.*" } });
    expect(await screen.findByText("匹配 1 种")).toBeTruthy();
    fireEvent.keyDown(typeInput, { key: "Enter" });
    await waitFor(() =>
      expect(logQueries.some((q) => q.type === "slack.*")).toBe(true),
    );
    fireEvent.keyDown(typeInput, { key: "Escape" });

    const firstRow = container.querySelector('[data-ev="evt_msg_1"]')!;
    fireEvent.click(firstRow.querySelector("button")!);

    const drawer = await waitFor(() => {
      const el = container.querySelector('[data-event-drawer="evt_msg_1"]');
      expect(el).not.toBeNull();
      return el as HTMLElement;
    });

    expect(await within(drawer).findByText("message.created")).toBeTruthy();
    expect(within(drawer).getByRole("link", { name: eventsText.viewOriginalMessage })).toBeTruthy();

    expect(within(drawer).getByText("客户问题分诊")).toBeTruthy();
    fireEvent.click(within(drawer).getByRole("button", { name: eventsText.checkWithCurrentRules }));
    await waitFor(() => expect(postCalls).toContain("/api/v1/events/log/{eventID}/diagnose"));
    expect(await within(drawer).findByText(eventsText.checkedAgainstCurrentRules)).toBeTruthy();
    expect(within(drawer).getByText(eventsText.ruleModified)).toBeTruthy();
    expect(within(drawer).getByText(eventsText.diagSenderNotAllowed)).toBeTruthy();

    expect(within(drawer).getByText(/队列满，丢弃 279 条/)).toBeTruthy();
    fireEvent.click(within(drawer).getByRole("button", { name: eventsText.redeliver }));
    const confirmPop = await screen.findByRole("dialog", { name: eventsText.redeliver });
    expect(within(confirmPop).getByText(eventsText.redeliverConfirm)).toBeTruthy();
    fireEvent.click(within(confirmPop).getByRole("button", { name: eventsText.redeliver }));
    await waitFor(() =>
      expect(postCalls).toContain("/api/v1/webhooks/{webhookID}/calls/{callID}/redeliver"),
    );
  });

  it("Wave 3 F7/F8/F9/F13: guards stale diagnose across A->B switches, maps webhook & pending_action sources, sends server-side q, and preserves 64-bit ints", async () => {
    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(events, "onGap").mockImplementation(() => () => {});

    const logQueries: Array<Record<string, unknown>> = [];
    const bigIntRaw = `{"code":"ok","data":{"eventID":"evt_a","evaluation":"recorded","sequence":10,"channelID":"ch_dc","type":"slack.custom","domain":"channel","time":"2026-12-25T06:00:00Z","admittedAt":"2026-12-25T06:00:00Z","data":{"sourceSeq":9007199254740993},"executions":[],"webhookCalls":[],"possibleWebhookDrops":[]}}`;

    const respond = async (request: Request) => {
      const u = new URL(request.url);
      if (u.pathname === "/api/v1/events/log/evt_a") {
        return new Response(bigIntRaw, { headers: { "Content-Type": "application/json" } });
      }
      if (u.pathname === "/api/v1/events/log/evt_b") {
        return Response.json({
          code: "ok",
          data: {
            eventID: "evt_b",
            evaluation: "non_durable",
            type: "webhook.test",
            domain: "channel",
            time: "2026-12-25T06:01:00Z",
            sourceResource: { kind: "webhook", id: "wh_99" },
            executions: [],
            webhookCalls: [],
            possibleWebhookDrops: [],
          },
        });
      }
      return Response.json({ code: "ok", data: { items: [] } });
    };

    vi.spyOn(client, "GET").mockImplementation(((path: string, opts?: Record<string, unknown>) => {
      if (path === "/api/v1/events/log/{eventID}") {
        return client.request("get", path as never, { ...(opts ?? {}), baseUrl: "http://127.0.0.1", fetch: respond } as never);
      }
      if (path === "/api/v1/events/log") {
        const q = (opts as { params?: { query?: Record<string, unknown> } } | undefined)?.params?.query ?? {};
        logQueries.push(q);
        return Promise.resolve(
          ok({
            items: [
              { sequence: 10, eventID: "evt_a", channelID: "ch_dc", type: "slack.custom", domain: "channel", time: "2026-12-25T06:00:00Z", admittedAt: "2026-12-25T06:00:00Z", automations: [], webhooks: [] },
              { sequence: 9, eventID: "evt_b", channelID: "ch_dc", type: "webhook.test", domain: "channel", time: "2026-12-25T06:01:00Z", admittedAt: "2026-12-25T06:01:00Z", automations: [], webhooks: [] },
            ],
            hasMore: false,
          }),
        );
      }
      if (path === "/api/v1/events/health") {
        return Promise.resolve(ok({ channels: [], consumer: { lag: 0, tailSeq: 10, floorSeq: 1, consumerSeq: 10, gapsCount: 0 }, drops: { hubSubDropped: 0, hubObserverDropped: 0, hubWSDropped: 0, webhookUnackedDrops: 0 } }));
      }
      if (path === "/api/v1/webhooks") {
        return Promise.resolve(ok({ items: [{ id: "wh_99", name: "测试目标 Hook", url: "https://example.com", secret: "whsec_1234567890", scope: {}, events: ["*"], status: "enabled", metadata: {}, delivered24h: 0, delivered24hCapped: false, failed24h: 0, failed24hCapped: false, unackedDrops: 0, drops: [], createdAt: "2026-12-20T00:00:00Z", updatedAt: "2026-12-25T00:00:00Z" }] }));
      }
      return Promise.resolve(ok({ items: [], pagination: {} }));
    }) as never);

    let resolveDiagA: ((v: unknown) => void) | undefined;
    vi.spyOn(client, "POST").mockImplementation(((path: string) => {
      if (path === "/api/v1/events/log/{eventID}/diagnose") {
        return new Promise((resolve) => {
          resolveDiagA = resolve;
        });
      }
      return Promise.resolve(ok({}));
    }) as never);

    const { container } = mountEvents("/events?view=any&eventID=evt_a");

    expect(await screen.findByText(/9007199254740993/)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: eventsText.checkWithCurrentRules }));
    const rowB = container.querySelector('[data-ev="evt_b"]')!;
    fireEvent.click(rowB.querySelector("button")!);

    const whLink = await screen.findByRole("link", { name: /测试目标 Hook/ });
    expect(whLink.getAttribute("href")).toBe("/webhooks/wh_99");
    expect(screen.queryByText(eventsText.sourcePluginCard)).toBeNull();

    await act(async () => {
      resolveDiagA?.(
        ok({
          eventID: "evt_a",
          items: [{ automationID: "atm_stale", name: "Stale Rule A", enabled: true, ruleUpdatedAt: "2026-12-25T06:00:00Z", ruleUpdatedAfterEvent: false, matched: false, reason: "filter_mismatch" }],
        }),
      );
    });
    expect(screen.queryByText("Stale Rule A")).toBeNull();

    const searchInput = screen.getByRole("searchbox", { name: eventsText.searchAria });
    fireEvent.change(searchInput, { target: { value: "needle_51" } });
    fireEvent.keyDown(searchInput, { key: "Enter" });
    await waitFor(() => expect(logQueries.some((q) => q.q === "needle_51")).toBe(true));
  });

  it("Wave 3 M5: renders collapsible source payload preserving large integers for a local channel custom event", async () => {
    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(events, "onGap").mockImplementation(() => () => {});

    const rawDetail = `{"code":"ok","data":{"eventID":"evt_ch_custom_1","evaluation":"recorded","sequence":55,"channelID":"ch_dc","type":"rpa.custom_event","domain":"channel","time":"2026-12-25T06:00:00Z","admittedAt":"2026-12-25T06:00:00Z","data":{"sourceSeq":9007199254740993,"origin":"local"},"executions":[],"webhookCalls":[],"possibleWebhookDrops":[]}}`;
    const respond = async (request: Request) => {
      if (new URL(request.url).pathname === "/api/v1/events/log/evt_ch_custom_1") {
        return new Response(rawDetail, { headers: { "Content-Type": "application/json" } });
      }
      return Response.json({ code: "ok", data: { items: [] } });
    };

    vi.spyOn(client, "GET").mockImplementation(((path: string, opts?: Record<string, unknown>) => {
      if (path === "/api/v1/events/log/{eventID}") {
        return client.request("get", path as never, { ...(opts ?? {}), baseUrl: "http://127.0.0.1", fetch: respond } as never);
      }
      if (path === "/api/v1/events/log") {
        return Promise.resolve(
          ok({
            items: [
              { sequence: 55, eventID: "evt_ch_custom_1", channelID: "ch_dc", type: "rpa.custom_event", domain: "channel", time: "2026-12-25T06:00:00Z", admittedAt: "2026-12-25T06:00:00Z", automations: [], webhooks: [] },
            ],
            hasMore: false,
          }),
        );
      }
      if (path === "/api/v1/events/health") {
        return Promise.resolve(ok({ channels: [], consumer: { lag: 0, tailSeq: 55, floorSeq: 1, consumerSeq: 55, gapsCount: 0 }, drops: { hubSubDropped: 0, hubObserverDropped: 0, hubWSDropped: 0, webhookUnackedDrops: 0 } }));
      }
      return Promise.resolve(ok({ items: [], pagination: {} }));
    }) as never);

    mountEvents("/events?view=any&eventID=evt_ch_custom_1");
    expect(await screen.findByText(/9007199254740993/)).toBeTruthy();
    expect(screen.getByRole("button", { name: eventsText.payloadToggle })).toBeTruthy();
  });

  it("folds consecutive plugin.view_event frames in Live Debug view and handles in-place outcome_updated refresh", async () => {
    const listeners = new Set<(ev: CloudEvent) => void>();
    vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      listeners.add(fn);
      return () => {
        listeners.delete(fn);
      };
    });
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/events/types") return ok({ items: [] });
      if (path === "/api/v1/events/health") {
        return ok({ channels: [], consumer: { lag: 0, tailSeq: 0, floorSeq: 0, consumerSeq: 0, gapsCount: 0 }, drops: { hubSubDropped: 0, hubObserverDropped: 0, hubWSDropped: 0, webhookUnackedDrops: 0 } });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    mountEvents("/events?view=live");
    expect(await screen.findByText(eventsText.liveWaiting)).toBeTruthy();

    await act(async () => {
      for (const fn of listeners) {
        fn({ id: "f1", source: "/", type: "plugin.view_event", time: "2026-12-25T06:34:00Z", data: { tick: 1 } });
        fn({ id: "f2", source: "/", type: "plugin.view_event", time: "2026-12-25T06:34:01Z", data: { tick: 2 } });
        fn({ id: "f3", source: "/", type: "plugin.view_event", time: "2026-12-25T06:34:02Z", data: { tick: 3 } });
        fn({ id: "f4", source: "/channels/ch_dc", type: "message.created", time: "2026-12-25T06:34:03Z", data: { id: "m1" } });
      }
    });

    expect(screen.getByText("× 3")).toBeTruthy();
    expect(screen.getByText("message.created")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: eventsText.livePause }));
    await act(async () => {
      for (const fn of listeners) {
        fn({ id: "f5", source: "/channels/ch_dc", type: "slack.alert", time: "2026-12-25T06:34:04Z", data: {} });
      }
    });
    expect(screen.queryByText("slack.alert")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /继续/ }));
    expect(await screen.findByText("slack.alert")).toBeTruthy();
  });

  it("Final Gate MUST-1 & Cleanup #3: shows sessionName/senderName on cold open (list, session layout, drawer), falls back to ID when absent, and sorts matched diagnose rules first", async () => {
    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(events, "onGap").mockImplementation(() => () => {});

    const namedRow = {
      sequence: 101,
      eventID: "evt_dc_named",
      channelID: "ch_dc",
      type: "message.created",
      domain: "channel" as const,
      sessionID: "room_team_alpha",
      sessionName: "2026 Q4 核心客户交付群",
      messageID: "msg_dc_1",
      senderID: "user_k3j9x8q2m1n022",
      senderName: "王磊",
      time: "2026-12-25T06:34:12Z",
      admittedAt: "2026-12-25T06:34:12Z",
      automations: [],
      webhooks: [],
    };
    const fallbackRow = {
      sequence: 100,
      eventID: "evt_dc_raw",
      channelID: "ch_dc",
      type: "message.created",
      domain: "channel" as const,
      sessionID: "room_raw_99",
      messageID: "msg_dc_2",
      senderID: "user_raw_only",
      time: "2026-12-25T06:33:00Z",
      admittedAt: "2026-12-25T06:33:00Z",
      automations: [],
      webhooks: [],
    };

    const detailRespond = async (request: Request) => {
      const path = new URL(request.url).pathname;
      if (path === "/api/v1/events/log/evt_dc_named") {
        return Response.json({
          code: "ok",
          data: {
            ...namedRow,
            evaluation: "not_recorded",
            executions: [],
            webhookCalls: [],
            possibleWebhookDrops: [],
          },
        });
      }
      return Response.json({ code: "ok", data: {} });
    };

    vi.spyOn(client, "GET").mockImplementation(((path: string, opts?: Record<string, unknown>) => {
      if (path === "/api/v1/events/log/{eventID}") {
        return client.request("get", path as never, { ...(opts ?? {}), baseUrl: "http://127.0.0.1", fetch: detailRespond } as never);
      }
      if (path === "/api/v1/events/log") {
        return Promise.resolve(ok({ items: [namedRow, fallbackRow], hasMore: false }));
      }
      if (path === "/api/v1/channels") {
        return Promise.resolve(ok({ items: [{ id: "ch_dc", type: "discord", name: "Alice", online: true }], pagination: {} }));
      }
      if (path === "/api/v1/events/health") {
        return Promise.resolve(ok({ channels: [], consumer: { lag: 0, tailSeq: 101, floorSeq: 1, consumerSeq: 101, gapsCount: 0 }, drops: { hubSubDropped: 0, hubObserverDropped: 0, hubWSDropped: 0, webhookUnackedDrops: 0 } }));
      }
      return Promise.resolve(ok({ items: [], pagination: {} }));
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/events/log/{eventID}/diagnose") {
        return ok({
          eventID: "evt_dc_named",
          items: [
            { automationID: "atm_u1", name: "未命中规则A", enabled: true, ruleUpdatedAt: "2026-12-25T05:00:00Z", ruleUpdatedAfterEvent: false, matched: false, reason: "sender_not_allowed" },
            { automationID: "atm_m1", name: "命中规则B", enabled: true, ruleUpdatedAt: "2026-12-25T05:00:00Z", ruleUpdatedAfterEvent: false, matched: true, reason: "matched" },
            { automationID: "atm_u2", name: "未命中规则C", enabled: true, ruleUpdatedAt: "2026-12-25T05:00:00Z", ruleUpdatedAfterEvent: false, matched: false, reason: "disabled" },
            { automationID: "atm_m2", name: "命中规则D", enabled: true, ruleUpdatedAt: "2026-12-25T05:00:00Z", ruleUpdatedAfterEvent: false, matched: true, reason: "matched" },
          ],
        });
      }
      return ok({});
    }) as never);

    const { container } = mountEvents("/events?view=any");

    expect(await screen.findByPlaceholderText(eventsText.searchPlaceholder)).toBeTruthy();
    expect(eventsText.searchPlaceholder).toBe("会话、发送人或消息 ID");

    const rowEl = await waitFor(() => {
      const el = container.querySelector('[data-ev="evt_dc_named"]');
      expect(el).not.toBeNull();
      return el as HTMLElement;
    });
    expect(rowEl.textContent).toContain("2026 Q4 核心客户交付群");
    expect(rowEl.textContent).toContain("王磊");
    expect(rowEl.textContent).not.toContain("room_team_alpha");
    expect(rowEl.textContent).not.toContain("user_k3j9x8q2m1n022");

    const rawRowEl = container.querySelector('[data-ev="evt_dc_raw"]') as HTMLElement;
    expect(rawRowEl.textContent).toContain("room_raw_99");
    expect(rawRowEl.textContent).toContain("user_raw_only");

    fireEvent.click(screen.getByRole("button", { name: eventsText.layoutSession }));
    expect(await screen.findByText("2026 Q4 核心客户交付群")).toBeTruthy();
    expect(screen.queryByText("room_team_alpha")).toBeNull();
    expect(screen.queryByText("user_k3j9x8q2m1n022")).toBeNull();

    const groupedNamedRow = container.querySelector('[data-ev="evt_dc_named"]') as HTMLElement;
    fireEvent.click(groupedNamedRow.querySelector("button")!);
    const drawer = await waitFor(() => {
      const el = container.querySelector('[data-event-drawer="evt_dc_named"]');
      expect(el).not.toBeNull();
      return el as HTMLElement;
    });
    expect(await within(drawer).findByText("2026 Q4 核心客户交付群")).toBeTruthy();
    expect(drawer.textContent).toContain("王磊");
    expect(drawer.textContent).not.toContain("room_team_alpha");
    expect(drawer.textContent).not.toContain("user_k3j9x8q2m1n022");

    fireEvent.click(within(drawer).getByRole("button", { name: eventsText.checkWithCurrentRules }));
    const diagBox = await waitFor(() => {
      const el = drawer.querySelector("[data-event-diagnostics]");
      expect(el).not.toBeNull();
      return el as HTMLElement;
    });
    const text = diagBox.textContent ?? "";
    expect(text.indexOf("命中规则B")).toBeLessThan(text.indexOf("命中规则D"));
    expect(text.indexOf("命中规则D")).toBeLessThan(text.indexOf("未命中规则A"));
    expect(text.indexOf("未命中规则A")).toBeLessThan(text.indexOf("未命中规则C"));
  });
});
