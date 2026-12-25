// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { shared } from "@/locales/shared";

// Keep @/components/markdown suspended so we can assert the Suspense fallback wrapping classes (Sol #1).
const neverResolves = new Promise<never>(() => {});
vi.mock("@/components/markdown", () => ({
  default: () => {
    throw neverResolves;
  },
}));

import RunDetailPage from "./run-detail";

beforeEach(() => {
  chooseLocale("zh-Hans");
});

afterEach(() => {
  cleanup();
  chooseLocale("");
  vi.restoreAllMocks();
});

function setup(runID: string) {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "/app" });
  const route = createRoute({ getParentRoute: () => app, path: "/runs/$runID", component: RunDetailPage });
  const attention = createRoute({ getParentRoute: () => app, path: "/attention", component: () => <div /> });
  const outbox = createRoute({ getParentRoute: () => app, path: "/outbox", component: () => <div /> });
  const outboxDetail = createRoute({ getParentRoute: () => app, path: "/outbox/$outboxID", component: () => <div /> });
  const attentionDetail = createRoute({ getParentRoute: () => app, path: "/attention/$itemID", component: () => <div /> });
  const bots = createRoute({ getParentRoute: () => app, path: "/bots", component: () => <div /> });
  const botDetail = createRoute({ getParentRoute: () => app, path: "/bots/$botID", component: () => <div /> });
  const workspace = createRoute({ getParentRoute: () => app, path: "/workspace", component: () => <div /> });
  const router = createRouter({
    routeTree: root.addChildren([app.addChildren([route, attention, attentionDetail, outbox, outboxDetail, bots, botDetail, workspace])]),
    history: createMemoryHistory({ initialEntries: [`/runs/${runID}`] }),
  });
  render(
    <QueryClientProvider client={query}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return router;
}

it("Sol #1 & #2: wraps long unbroken identifiers in ReportMarkdown Suspense fallback and localizes approval_required chip + attention outbox link", async () => {
  const longIdentifier = "a".repeat(172);
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/runs/{runID}") {
      const body = JSON.stringify({
        code: "ok",
        data: {
          id: "run_sol_1",
          automationID: "",
          channelID: "",
          sessionID: "",
          originKind: "schedule",
          status: "succeeded",
          stage: "completed",
          completedSteps: 1,
          totalSteps: 1,
          error: "",
          title: "本周群聊周报汇总",
          summary: "已生成周报",
          config: {},
          steps: [],
          stepsPagination: { has_more_before: false, has_more_after: false },
          producedAttention: [
            { kind: "outbox", id: "obx_draft_1", title: "approval_required", status: "draft", bucket: "outbox" },
            { kind: "outbox", id: "obx_att_1", title: "未知结果发件", status: "failed", bucket: "attention" },
          ],
        },
      });
      return { data: body, response: new Response(body, { status: 200, headers: { "Content-Type": "application/json" } }) };
    }
    if (path === "/api/v1/runs/{runID}/trace") {
      return {
        data: {
          code: "ok",
          data: {
            run: { id: "run_sol_1", status: "succeeded", originKind: "schedule", title: "本周群聊周报汇总" },
            timeline: [],
            artifacts: [
              {
                kind: "document",
                name: "weekly",
                path: "/reports/weekly.md",
                nodeID: "nod_1",
                isPrimary: true,
                content: `# 周报\n\n${longIdentifier}`,
              },
            ],
            gaps: [],
          },
        },
        response: new Response(null),
      };
    }
    return { data: { code: "ok", data: { items: [] } }, response: new Response(null) };
  }) as never);

  setup("run_sol_1");

  const fallbackEl = await screen.findByText((content) => content.includes(longIdentifier));
  expect(fallbackEl.className).toContain("min-w-0");
  expect(fallbackEl.className).toContain("max-w-full");
  expect(fallbackEl.className).toMatch(/wrap-anywhere|\[overflow-wrap:anywhere\]/);

  await waitFor(() => expect(document.querySelector('[data-run-attention-link="outbox:obx_draft_1"]')).not.toBeNull());
  const draftLink = document.querySelector<HTMLAnchorElement>('[data-run-attention-link="outbox:obx_draft_1"]')!;
  expect(draftLink.textContent).toContain(shared.holdApproval);
  expect(draftLink.textContent).not.toContain("approval_required");

  const attLink = document.querySelector<HTMLAnchorElement>('[data-run-attention-link="outbox:obx_att_1"]')!;
  expect(attLink.getAttribute("href")).toBe("/outbox/obx_att_1");
});
