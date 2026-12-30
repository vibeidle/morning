// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { settingsLeaf } from "@/components/settings/settings-context";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { webhooksText } from "@/locales/webhooks";
import WebhookDetailPage from "./webhook-detail";
import WebhookEditPage from "./webhook-edit";
import WebhookNewPage from "./webhook-new";
import WebhooksPage from "./webhooks";

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = (() => ({
    matches: false,
    addEventListener() {},
    removeEventListener() {},
  })) as never;
});

const sampleWebhook = {
  id: "wh_1",
  name: "工单系统同步",
  url: "https://erp.example.com/hooks/morning",
  secret: "whsec_testsecret1234567890",
  events: ["message.created"],
  scope: {},
  status: "enabled",
  metadata: {},
  delivered24h: 0,
  delivered24hCapped: false,
  failed24h: 0,
  failed24hCapped: false,
  unackedDrops: 0,
  drops: [],
  createdAt: "2026-12-20T00:00:00Z",
  updatedAt: "2026-12-25T00:00:00Z",
};

function mountWebhookRoutes(initialEntry: string) {
  const root = createRootRoute({ component: () => <Outlet /> });
  const app = createRoute({ getParentRoute: () => root, id: "app", component: () => <Outlet /> });
  const settings = createRoute({ getParentRoute: () => app, id: "settings", component: () => <Outlet /> });
  const listRoute = createRoute({ getParentRoute: () => settings, path: "/webhooks", component: WebhooksPage });
  const newRoute = createRoute({ getParentRoute: () => settings, path: "/webhooks/new", component: WebhookNewPage });
  const detailRoute = createRoute({ getParentRoute: () => settings, path: "/webhooks/$webhookID", component: WebhookDetailPage });
  const editRoute = createRoute({ getParentRoute: () => settings, path: "/webhooks/$webhookID/edit", component: WebhookEditPage });

  const history = createMemoryHistory({ initialEntries: [initialEntry] });
  const router = createRouter({
    routeTree: root.addChildren([app.addChildren([settings.addChildren([listRoute, newRoute, detailRoute, editRoute])])]),
    history,
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return { ...view, router, history };
}

describe("Webhooks full-page routes", () => {
  beforeEach(() => {
    chooseLocale("zh-Hans");
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/webhooks") return ok({ items: [sampleWebhook] });
      if (path === "/api/v1/webhooks/{webhookID}") return ok(sampleWebhook);
      if (path === "/api/v1/webhooks/{webhookID}/calls") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/webhooks/{webhookID}/drops") return ok({ items: [] });
      if (path === "/api/v1/events/types") {
        return ok({
          items: [
            { type: "message.created", builtin: true, domain: "channel", durable: true, webhookEligible: true },
          ],
        });
      }
      if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      return ok({ items: [], pagination: {} });
    }) as never);
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("maps /webhooks/new and /webhooks/$id/edit to settingsLeaf 'webhooks'", () => {
    expect(settingsLeaf("/webhooks")).toBe("webhooks");
    expect(settingsLeaf("/webhooks/new")).toBe("webhooks");
    expect(settingsLeaf("/webhooks/wh_1")).toBe("webhooks");
    expect(settingsLeaf("/webhooks/wh_1/edit")).toBe("webhooks");
  });

  it("navigates from /webhooks list to /webhooks/new, enforces dirty leave guard, and creates webhook to detail page", async () => {
    const createdBodies: unknown[] = [];
    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      if (path === "/api/v1/webhooks") {
        createdBodies.push(opts?.body);
        return ok({ ...sampleWebhook, id: "wh_created", name: "新工单回调" });
      }
      return ok({});
    }) as never);

    const { history } = mountWebhookRoutes("/webhooks");

    const newLink = await screen.findByRole("link", { name: webhooksText.newWebhook });
    fireEvent.click(newLink);

    await waitFor(() => expect(history.location.pathname).toBe("/webhooks/new"));
    expect(await screen.findByRole("heading", { level: 1, name: webhooksText.newWebhook })).toBeTruthy();

    const header = screen.getByRole("region", { name: /页头|Page header/i });
    expect(within(header).queryByRole("button", { name: webhooksText.createBtn })).toBeNull();
    expect(within(header).queryByRole("button", { name: webhooksText.saveBtn })).toBeNull();

    fireEvent.change(screen.getByLabelText(webhooksText.nameLabel), { target: { value: "新工单回调" } });
    fireEvent.change(screen.getByLabelText(new RegExp(webhooksText.targetUrl)), {
      target: { value: "https://erp.example.com/hooks/new" },
    });

    fireEvent.click(screen.getByRole("button", { name: webhooksText.cancel }));
    const guardDialog = await screen.findByRole("alertdialog");
    expect(within(guardDialog).getByText(webhooksText.discardConfirm)).toBeTruthy();
    fireEvent.click(within(guardDialog).getByRole("button", { name: webhooksText.continueEditing }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(history.location.pathname).toBe("/webhooks/new");

    fireEvent.click(screen.getByRole("button", { name: webhooksText.createBtn }));
    await waitFor(() => expect(createdBodies).toHaveLength(1));
    await waitFor(() => expect(history.location.pathname).toBe("/webhooks/wh_created"));
  });

  it("navigates from detail page Edit link to /webhooks/$id/edit with full breadcrumb and saves back to detail", async () => {
    const updatedBodies: unknown[] = [];
    vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      if (path === "/api/v1/webhooks/{webhookID}") {
        updatedBodies.push(opts?.body);
        return ok({ ...sampleWebhook, name: "工单系统同步 v2" });
      }
      return ok({});
    }) as never);

    const { history } = mountWebhookRoutes("/webhooks/wh_1");

    const editLink = await screen.findByRole("link", { name: webhooksText.edit });
    fireEvent.click(editLink);

    await waitFor(() => expect(history.location.pathname).toBe("/webhooks/wh_1/edit"));
    expect(await screen.findByRole("heading", { level: 1, name: webhooksText.edit })).toBeTruthy();

    const breadcrumb = screen.getByRole("navigation", { name: /面包屑|Breadcrumb/i });
    expect(within(breadcrumb).getByRole("link", { name: webhooksText.webhooks })).toBeTruthy();
    expect(within(breadcrumb).getByRole("link", { name: "工单系统同步" })).toBeTruthy();

    const nameInput = await screen.findByLabelText(webhooksText.nameLabel);
    fireEvent.change(nameInput, { target: { value: "工单系统同步 v2" } });
    fireEvent.click(screen.getByRole("button", { name: webhooksText.saveBtn }));

    await waitFor(() => expect(updatedBodies).toHaveLength(1));
    await waitFor(() => expect(history.location.pathname).toBe("/webhooks/wh_1"));
  });
});
