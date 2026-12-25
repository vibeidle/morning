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
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { webhooksText } from "@/locales/webhooks";
import { mockRequest, unexpectedRequest } from "@/test/api-fixture";
import WebhookDetailPage from "./webhook-detail";
import WebhooksPage from "./webhooks";

beforeEach(() => chooseLocale("zh-Hans"));

vi.hoisted(() => {
  window.matchMedia = (() => ({ matches: false, addEventListener() {}, removeEventListener() {} })) as never;
  window.scrollTo = () => {};
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const url = "http://127.0.0.1:9/hook";
const webhook = {
  id: "wh_test",
  name: "工单系统同步",
  url,
  secret: "whsec_testsecret1234567890",
  events: ["message.created", "run.finished"],
  scope: {},
  status: "enabled",
  metadata: {},
  delivered24h: 500,
  delivered24hCapped: true,
  failed24h: 2,
  failed24hCapped: false,
  unackedDrops: 279,
  unackedDropsUntil: "2026-12-25T06:05:00Z",
  drops: [
    {
      id: "whd_1",
      webhookID: "wh_test",
      startedAt: "2026-12-25T06:02:00Z",
      endedAt: "2026-12-25T06:05:00Z",
      dropped: 279,
    },
  ],
  createdAt: "2026-12-20T00:00:00Z",
  updatedAt: "2026-12-25T00:00:00Z",
};
const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() });

function mockWebhook() {
  mockRequest("GET", (path) => {
    if (path === "/api/v1/webhooks/wh_test") return ok(webhook);
    if (path === "/api/v1/webhooks/wh_test/calls") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/webhooks/wh_test/drops") return ok({ items: webhook.drops });
    if (path === "/api/v1/events/types") return ok({ items: [] });
    if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
    return unexpectedRequest("GET", path);
  });
}

function openWebhook() {
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app" });
  const settings = createRoute({ getParentRoute: () => app, id: "settings" });
  const detail = createRoute({
    getParentRoute: () => settings,
    path: "/webhooks/$webhookID",
    component: WebhookDetailPage,
  });
  const list = createRoute({ getParentRoute: () => app, path: "/webhooks", component: () => null });
  const eventsRoute = createRoute({ getParentRoute: () => app, path: "/events", component: () => null });
  const router = createRouter({
    routeTree: root.addChildren([app.addChildren([settings.addChildren([detail]), list, eventsRoute])]),
    history: createMemoryHistory({ initialEntries: ["/webhooks/wh_test"] }),
  });
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 15_000 } } })}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

it("copies the delivery event exactly as returned on the wire and links event name to /events?eventID=...", async () => {
  const event = String.raw`{"type":"message.created", "data":{"payload":{"sourceSeq":9007199254740993,"text":"a\u0062","event":{"nested":true}}}}`;
  let latest = event;
  const respond = async (request: Request) => {
    const path = new URL(request.url).pathname;
    if (path === "/api/v1/webhooks/wh_test") return Response.json({ code: "ok", data: webhook });
    if (path === "/api/v1/webhooks/wh_test/drops") return Response.json({ code: "ok", data: { items: [] } });
    if (path === "/api/v1/events/types" || path === "/api/v1/channels" || path === "/api/v1/bots" || path === "/api/v1/automations") {
      return Response.json({ code: "ok", data: { items: [], pagination: {} } });
    }
    if (path !== "/api/v1/webhooks/wh_test/calls") return unexpectedRequest("GET", path);
    return new Response(
      `{"code":"ok","data":{"items":[{"id":"${latest === event ? "first" : "second"}","attemptNo":1,"webhookID":"wh_test","eventID":"evt_wire_1","eventType":"${latest === event ? "message.created" : "message.updated"}","url":"${url}","status":"succeeded","statusCode":200,"responseBody":"ok","responseTruncated":false,"durationMs":42,"startedAt":"2026-12-25T06:30:00Z","finishedAt":"2026-12-25T06:30:00.042Z","event":${latest}}],"pagination":{}}}`,
      { headers: { "Content-Type": "application/json" } },
    );
  };
  vi.spyOn(client, "GET").mockImplementation(((path: string, options?: Record<string, unknown>) =>
    client.request("get", path as never, { ...(options ?? {}), baseUrl: "http://127.0.0.1", fetch: respond } as never)) as never);
  const writeText = vi.fn().mockResolvedValue(undefined);
  vi.stubGlobal("navigator", Object.assign(Object.create(navigator), { clipboard: { writeText } }));
  try {
    openWebhook();

    const eventLink = await screen.findByRole("link", { name: "新消息" });
    expect(eventLink.getAttribute("href")).toContain("/events?eventID=evt_wire_1");

    fireEvent.click(screen.getByRole("button", { name: /新消息/ }));
    fireEvent.click(await screen.findByRole("button", { name: webhooksText.copyRequest }));
    expect(writeText).toHaveBeenCalledWith(event);

    latest = event.replace("message.created", "message.updated").replace("9007199254740993", "9007199254740995");
    fireEvent.click(screen.getByRole("button", { name: webhooksText.refresh }));
    fireEvent.click(await screen.findByRole("button", { name: /消息更新/ }));
    fireEvent.click(await screen.findByRole("button", { name: webhooksText.copyRequest }));
    expect(writeText).toHaveBeenLastCalledWith(latest);
  } finally {
    vi.unstubAllGlobals();
  }
});

it("acknowledges unacked drop windows with POST /drops/ack and displays 500+ capped stat", async () => {
  mockWebhook();
  const ackBodies: unknown[] = [];
  vi.spyOn(client, "POST").mockImplementation((async (
    path: string,
    opts?: { body?: unknown },
  ) => {
    if (path === "/api/v1/webhooks/{webhookID}/drops/ack") {
      ackBodies.push(opts?.body);
      return ok({ acknowledged: 1 });
    }
    return unexpectedRequest("POST", path);
  }) as never);

  openWebhook();
  expect(await screen.findByText(/500\+ 送达/)).toBeTruthy();
  expect(screen.getByText(/队列满，丢弃 279 条/)).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: webhooksText.markHandled }));
  await waitFor(() => expect(ackBodies).toEqual([{ until: "2026-12-25T06:05:00Z" }]));
});

async function openDelete() {
  fireEvent.click(await screen.findByRole("button", { name: webhooksText.delete }));
}

it("names the webhook and delete action, leaving Enter on Cancel", async () => {
  mockWebhook();
  const deleted: string[] = [];
  mockRequest("DELETE", (path) => {
    deleted.push(path);
    return ok({});
  });
  const { container } = openWebhook();
  await openDelete();
  expect(container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");
  expect(container.querySelector("[data-page-content]")?.className).not.toContain("max-w-readable");
  const dialog = await screen.findByRole("alertdialog");
  expect(within(dialog).getByRole("heading").textContent).toBe("删除「工单系统同步」？");
  expect(within(dialog).getByRole("button", { name: webhooksText.delete })).toBeTruthy();
  const focused = document.activeElement as HTMLButtonElement;
  expect(focused).toBe(within(dialog).getByRole("button", { name: webhooksText.cancel }));
  if (fireEvent.keyDown(focused, { key: "Enter" })) fireEvent.click(focused);
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  expect(deleted).toEqual([]);
  await openDelete();
  fireEvent.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: webhooksText.delete }));
  await waitFor(() => expect(deleted).toEqual(["/api/v1/webhooks/wh_test"]));
});

it("keeps a refused webhook delete in its confirmation until explicit retry or cancel", async () => {
  mockWebhook();
  const attempts: string[] = [];
  mockRequest("DELETE", (path) => {
    attempts.push(path);
    return attempts.length < 3
      ? { response: new Response(null, { status: 403 }), error: { message: "Permission denied" } }
      : ok({});
  });
  openWebhook();
  await openDelete();
  let dialog = within(await screen.findByRole("alertdialog"));
  await act(async () => {
    fireEvent.click(dialog.getByRole("button", { name: webhooksText.delete }));
  });
  expect(attempts).toEqual(["/api/v1/webhooks/wh_test"]);
  expect(dialog.queryByRole("alert")?.textContent).toBe("Permission denied");
  fireEvent.click(dialog.getByRole("button", { name: webhooksText.cancel }));
  await openDelete();
  dialog = within(await screen.findByRole("alertdialog"));
  expect(dialog.queryByText("Permission denied")).toBeNull();
  fireEvent.click(dialog.getByRole("button", { name: webhooksText.delete }));
  await dialog.findByText("Permission denied");
  fireEvent.click(dialog.getByRole("button", { name: webhooksText.delete }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  expect(attempts).toEqual(Array(3).fill("/api/v1/webhooks/wh_test"));
});

it("Wave 3 F12 & V5: shows drops-only history when calls are empty, refreshes webhook+calls+drops together, and formats capped 500+ failures", async () => {
  let whGets = 0;
  let callsGets = 0;
  let dropsGets = 0;
  mockRequest("GET", (path) => {
    if (path === "/api/v1/webhooks/wh_test") {
      whGets += 1;
      return ok({ ...webhook, failed24h: 500, failed24hCapped: true });
    }
    if (path === "/api/v1/webhooks/wh_test/calls") {
      callsGets += 1;
      return ok({ items: [], pagination: {} });
    }
    if (path === "/api/v1/webhooks/wh_test/drops") {
      dropsGets += 1;
      return ok({ items: webhook.drops });
    }
    if (path === "/api/v1/events/types" || path === "/api/v1/channels" || path === "/api/v1/bots" || path === "/api/v1/automations") {
      return ok({ items: [], pagination: {} });
    }
    return unexpectedRequest("GET", path);
  });

  const { container } = openWebhook();
  expect(await screen.findByText(/500\+ 失败/)).toBeTruthy();
  await waitFor(() => expect(container.querySelector("[data-drop-history-row]")).not.toBeNull());
  expect(screen.queryByText(webhooksText.noDeliveries)).toBeNull();

  const beforeWh = whGets;
  const beforeCalls = callsGets;
  const beforeDrops = dropsGets;
  fireEvent.click(screen.getByRole("button", { name: webhooksText.refresh }));
  await waitFor(() => {
    expect(whGets).toBeGreaterThan(beforeWh);
    expect(callsGets).toBeGreaterThan(beforeCalls);
    expect(dropsGets).toBeGreaterThan(beforeDrops);
  });
});

it("Wave 3 V2: redeliver confirmation popover renders in Portal and fires POST redeliver on click", async () => {
  const redeliverCalls: string[] = [];
  const respond = async (request: Request) => {
    const path = new URL(request.url).pathname;
    if (path === "/api/v1/webhooks/wh_test") return Response.json({ code: "ok", data: webhook });
    if (path === "/api/v1/webhooks/wh_test/drops") return Response.json({ code: "ok", data: { items: [] } });
    if (path === "/api/v1/events/types" || path === "/api/v1/channels" || path === "/api/v1/bots" || path === "/api/v1/automations") {
      return Response.json({ code: "ok", data: { items: [], pagination: {} } });
    }
    if (path === "/api/v1/webhooks/wh_test/calls") {
      return new Response(
        `{"code":"ok","data":{"items":[{"id":"whc_1","attemptNo":1,"webhookID":"wh_test","eventID":"evt_redel_1","eventType":"slack.alert","url":"${url}","status":"failed","statusCode":503,"responseBody":"err","responseTruncated":false,"error":"HTTP 503","durationMs":12,"startedAt":"2026-12-25T06:30:00Z","finishedAt":"2026-12-25T06:30:00.012Z","event":{"type":"slack.alert","data":{}}}],"pagination":{}}}`,
        { headers: { "Content-Type": "application/json" } },
      );
    }
    return unexpectedRequest("GET", path);
  };
  vi.spyOn(client, "GET").mockImplementation(((path: string, options?: Record<string, unknown>) =>
    client.request("get", path as never, { ...(options ?? {}), baseUrl: "http://127.0.0.1", fetch: respond } as never)) as never);
  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    redeliverCalls.push(path);
    return ok({ id: "whc_2", attemptNo: 2, status: "succeeded", statusCode: 200 });
  }) as never);

  const { container } = openWebhook();
  const redeliverBtn = await screen.findByRole("button", { name: webhooksText.redeliver });
  fireEvent.click(redeliverBtn);

  const dialog = await screen.findByRole("dialog", { name: webhooksText.redeliver });
  expect(container.contains(dialog)).toBe(false);
  fireEvent.click(within(dialog).getByRole("button", { name: webhooksText.redeliver }));
  await waitFor(() =>
    expect(redeliverCalls).toContain("/api/v1/webhooks/{webhookID}/calls/{callID}/redeliver"),
  );
});

it("Final Gate MUST-1 & MUST-3: resolves scope sessionNames on cold open (detail + list) and filters failed calls server-side", async () => {
  const scopedWebhook = {
    ...webhook,
    scope: {
      channels: [{ channelID: "ch_dc", sessionIDs: ["room_team_alpha"] }],
    },
    sessionNames: {
      "ch_dc:room_team_alpha": "2026 Q4 核心客户交付群",
    },
    delivered24h: 60,
    delivered24hCapped: false,
    failed24h: 1,
    failed24hCapped: false,
    unackedDrops: 0,
    drops: [],
  };
  const requestedStatuses: Array<string | null> = [];
  let emptyFailedMode = false;

  const respond = async (request: Request) => {
    const u = new URL(request.url);
    if (u.pathname === "/api/v1/webhooks/wh_test") return Response.json({ code: "ok", data: scopedWebhook });
    if (u.pathname === "/api/v1/webhooks") return Response.json({ code: "ok", data: { items: [scopedWebhook] } });
    if (u.pathname === "/api/v1/webhooks/wh_test/drops") return Response.json({ code: "ok", data: { items: [] } });
    if (u.pathname === "/api/v1/events/types" || u.pathname === "/api/v1/channels" || u.pathname === "/api/v1/bots" || u.pathname === "/api/v1/automations") {
      return Response.json({ code: "ok", data: { items: [], pagination: {} } });
    }
    if (u.pathname === "/api/v1/webhooks/wh_test/calls") {
      const status = u.searchParams.get("status");
      requestedStatuses.push(status);
      if (status === "failed") {
        if (emptyFailedMode) {
          return Response.json({ code: "ok", data: { items: [], pagination: {} } });
        }
        return new Response(
          `{"code":"ok","data":{"items":[{"id":"whc_fail_1","attemptNo":1,"webhookID":"wh_test","eventID":"evt_fail_old","eventType":"message.created","url":"${url}","status":"failed","statusCode":503,"responseBody":"err","responseTruncated":false,"error":"HTTP 503","durationMs":18,"startedAt":"2026-12-25T05:00:00Z","finishedAt":"2026-12-25T05:00:00.018Z","event":{"type":"message.created","data":{}}}],"pagination":{}}}`,
          { headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response(
        `{"code":"ok","data":{"items":[{"id":"whc_ok_60","attemptNo":1,"webhookID":"wh_test","eventID":"evt_ok_60","eventType":"message.created","url":"${url}","status":"succeeded","statusCode":200,"responseBody":"ok","responseTruncated":false,"durationMs":9,"startedAt":"2026-12-25T06:30:00Z","finishedAt":"2026-12-25T06:30:00.009Z","event":{"type":"message.created","data":{}}}],"pagination":{"has_more_before":true,"before_cursor":"whc_ok_60"}}}`,
        { headers: { "Content-Type": "application/json" } },
      );
    }
    return unexpectedRequest("GET", u.pathname);
  };
  vi.spyOn(client, "GET").mockImplementation(((path: string, options?: Record<string, unknown>) =>
    client.request("get", path as never, { ...(options ?? {}), baseUrl: "http://127.0.0.1", fetch: respond } as never)) as never);

  openWebhook();
  expect(await screen.findByText(/2026 Q4 核心客户交付群/)).toBeTruthy();
  expect(screen.queryByText(/room_team_alpha/)).toBeNull();
  expect(await screen.findByText("200")).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: webhooksText.filterFailed }));
  await waitFor(() => expect(requestedStatuses).toContain("failed"));
  expect(await screen.findByText("503")).toBeTruthy();
  expect(screen.queryByText(webhooksText.noFailedDeliveries)).toBeNull();

  emptyFailedMode = true;
  fireEvent.click(screen.getByRole("button", { name: webhooksText.refresh }));
  expect(await screen.findByText(webhooksText.noFailedDeliveries)).toBeTruthy();
  expect(screen.getByRole("button", { name: webhooksText.filterAll })).toBeTruthy();

  cleanup();
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app" });
  const list = createRoute({ getParentRoute: () => app, path: "/webhooks", component: WebhooksPage });
  const router = createRouter({
    routeTree: root.addChildren([app.addChildren([list])]),
    history: createMemoryHistory({ initialEntries: ["/webhooks"] }),
  });
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  expect(await screen.findByText(/2026 Q4 核心客户交付群/)).toBeTruthy();
  expect(screen.queryByText(/room_team_alpha/)).toBeNull();
});

it("Final R2: redelivering while on Failed filter invalidates all-calls cache and immediately shows new #2 delivery", async () => {
  let redelivered = false;
  let allFetchCount = 0;
  let failedFetchCount = 0;

  const respond = async (request: Request) => {
    const u = new URL(request.url);
    if (u.pathname === "/api/v1/webhooks/wh_test") return Response.json({ code: "ok", data: webhook });
    if (u.pathname === "/api/v1/webhooks/wh_test/drops") return Response.json({ code: "ok", data: { items: [] } });
    if (u.pathname === "/api/v1/events/types" || u.pathname === "/api/v1/channels" || u.pathname === "/api/v1/bots" || u.pathname === "/api/v1/automations") {
      return Response.json({ code: "ok", data: { items: [], pagination: {} } });
    }
    if (u.pathname === "/api/v1/webhooks/wh_test/calls") {
      const status = u.searchParams.get("status");
      if (status === "failed") {
        failedFetchCount += 1;
        return new Response(
          `{"code":"ok","data":{"items":[{"id":"whc_fail_1","attemptNo":1,"webhookID":"wh_test","eventID":"evt_r2_1","eventType":"message.created","url":"${url}","status":"failed","statusCode":503,"responseBody":"err","responseTruncated":false,"error":"HTTP 503","durationMs":15,"startedAt":"2026-12-25T06:00:00Z","finishedAt":"2026-12-25T06:00:00.015Z","event":{"type":"message.created","data":{}}}],"pagination":{}}}`,
          { headers: { "Content-Type": "application/json" } },
        );
      }
      allFetchCount += 1;
      const items = redelivered
        ? `[{"id":"whc_fail_1","attemptNo":1,"webhookID":"wh_test","eventID":"evt_r2_1","eventType":"message.created","url":"${url}","status":"failed","statusCode":503,"responseBody":"err","responseTruncated":false,"error":"HTTP 503","durationMs":15,"startedAt":"2026-12-25T06:00:00Z","finishedAt":"2026-12-25T06:00:00.015Z","event":{"type":"message.created","data":{}}},{"id":"whc_ok_2","attemptNo":2,"webhookID":"wh_test","eventID":"evt_r2_1","eventType":"message.created","url":"${url}","status":"succeeded","statusCode":200,"responseBody":"ok","responseTruncated":false,"durationMs":8,"startedAt":"2026-12-25T06:05:00Z","finishedAt":"2026-12-25T06:05:00.008Z","event":{"type":"message.created","data":{}}}]`
        : `[{"id":"whc_fail_1","attemptNo":1,"webhookID":"wh_test","eventID":"evt_r2_1","eventType":"message.created","url":"${url}","status":"failed","statusCode":503,"responseBody":"err","responseTruncated":false,"error":"HTTP 503","durationMs":15,"startedAt":"2026-12-25T06:00:00Z","finishedAt":"2026-12-25T06:00:00.015Z","event":{"type":"message.created","data":{}}}]`;
      return new Response(
        `{"code":"ok","data":{"items":${items},"pagination":{}}}`,
        { headers: { "Content-Type": "application/json" } },
      );
    }
    return unexpectedRequest("GET", u.pathname);
  };
  vi.spyOn(client, "GET").mockImplementation(((path: string, options?: Record<string, unknown>) =>
    client.request("get", path as never, { ...(options ?? {}), baseUrl: "http://127.0.0.1", fetch: respond } as never)) as never);
  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/webhooks/{webhookID}/calls/{callID}/redeliver") {
      redelivered = true;
      return ok({ id: "whc_ok_2", attemptNo: 2, status: "succeeded", statusCode: 200 });
    }
    return unexpectedRequest("POST", path);
  }) as never);

  openWebhook();
  expect(await screen.findByText("503")).toBeTruthy();
  const initialAllFetches = allFetchCount;

  fireEvent.click(screen.getByRole("button", { name: webhooksText.filterFailed }));
  await waitFor(() => expect(failedFetchCount).toBe(1));
  const redeliverBtn = await screen.findByRole("button", { name: webhooksText.redeliver });
  fireEvent.click(redeliverBtn);
  const dialog = await screen.findByRole("dialog", { name: webhooksText.redeliver });
  fireEvent.click(within(dialog).getByRole("button", { name: webhooksText.redeliver }));

  await waitFor(() => expect(allFetchCount).toBeGreaterThan(initialAllFetches));
  expect(await screen.findByText("#2")).toBeTruthy();
  expect(screen.getByText("200")).toBeTruthy();
});
