// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router";
import { cleanup, render, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { meKey } from "@/lib/auth";
import { events } from "@/lib/events";
import { createAppRouter } from "@/router";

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

describe("workbench v2 routes & legacy deep-link redirects (SPEC §5.2)", () => {
  beforeEach(() => {
    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/me") return ok({ kind: "admin", admin: true });
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/outbox") return ok({ items: [], total: 0, pagination: {} });
      if (path === "/api/v1/outbox/{outboxID}") return ok({ id: "ob_1", status: "draft", targets: [], candidates: [] });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/bots/{botID}") return ok({ id: "bot_1", slug: "ops", name: "Ops", enabled: true, soulPath: "/bots/ops/SOUL", createdAt: "", updatedAt: "" });
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/automations/{automationID}") {
        return ok({
          id: "auto_1",
          name: "Daily",
          enabled: true,
          trigger: "manual",
          permissionMode: "standard",
          action: { kind: "agent", prompt: "hi" },
          sessionRules: [],
          messageFilters: [],
          senders: {},
          createdAt: "",
          updatedAt: "",
        });
      }
      if (path === "/api/v1/runs") return ok({ items: [], runs: [], queued: [], unrecordedTerminals: [], runsTotal: 0, pagination: {} });
      return ok({ items: [], pagination: {} });
    }) as never);
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  async function mountAt(initialUrl: string) {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    queryClient.setQueryData(meKey, { kind: "admin", admin: true });
    const history = createMemoryHistory({ initialEntries: [initialUrl] });
    const router = createAppRouter(queryClient, history);
    render(
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );
    return { router, history };
  }

  it("redirects /attention?itemID=...&outboxID=... to /attention/$itemID with replace:true (itemID wins)", async () => {
    const { router, history } = await mountAt("/attention?bucket=action&itemID=act_42&outboxID=ob_99");
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/attention/act_42");
    });
    expect(router.state.location.search).toMatchObject({ bucket: "action" });
    expect(router.state.location.search).not.toHaveProperty("itemID");
    expect(router.state.location.search).not.toHaveProperty("outboxID");
    expect(history.length).toBe(1);
  });

  it("redirects /attention?outboxID=... (without itemID) to /outbox/$outboxID with replace:true", async () => {
    const { router, history } = await mountAt("/attention?outboxID=ob_77");
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/outbox/ob_77");
    });
    expect(history.length).toBe(1);
  });

  it("redirects /outbox?outboxID=... to /outbox/$outboxID preserving list filters with replace:true", async () => {
    const { router, history } = await mountAt("/outbox?status=draft&botID=bot_1&outboxID=ob_55");
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/outbox/ob_55");
    });
    expect(router.state.location.search).toMatchObject({ status: "draft", botID: "bot_1" });
    expect(router.state.location.search).not.toHaveProperty("outboxID");
    expect(history.length).toBe(1);
  });

  it("redirects /bots?botID=... to /bots/$botID with replace:true", async () => {
    const { router, history } = await mountAt("/bots?filter=enabled&botID=bot_1");
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/bots/bot_1");
    });
    expect(router.state.location.search).toMatchObject({ filter: "enabled" });
    expect(router.state.location.search).not.toHaveProperty("botID");
    expect(history.length).toBe(1);
  });

  it("redirects /automations?automationID=... to /automations/$automationID with replace:true", async () => {
    const { router, history } = await mountAt("/automations?filter=scheduled&automationID=auto_1");
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/automations/auto_1");
    });
    expect(router.state.location.search).toMatchObject({ filter: "scheduled" });
    expect(router.state.location.search).not.toHaveProperty("automationID");
    expect(history.length).toBe(1);
  });

  it("matches static /outbox/new before /outbox/$outboxID", async () => {
    const { router } = await mountAt("/outbox/new?channelID=ch_1&sessionID=s_1");
    await waitFor(() => {
      expect(router.state.matches.some((m) => m.routeId === "/app/outbox/new")).toBe(true);
    });
    expect(router.state.location.search).toMatchObject({ channelID: "ch_1", sessionID: "s_1" });
  });
});
