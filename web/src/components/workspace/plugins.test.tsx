import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { afterEach, expect, it, vi } from "vitest";
import { client, type Schemas } from "@/lib/api";
import PluginDetailPage from "@/pages/plugin-detail";
import PluginsInstalledPage from "@/pages/plugins-installed";
import { wt } from "@/locales/workspace";

vi.mock("@/components/layout/page", () => ({
  Page: ({ children }: { children: React.ReactNode }) => <>{children}</>,
  PageHeader: ({ title }: { title: string }) => <h1>{title}</h1>,
}));

const result = <T,>(data: T) => ({ data: { code: "ok", data }, response: new Response(null) });

const basePkg: Schemas["http.PluginResp"] = {
  name: "local.allowed",
  description: "Allowed package description",
  version: "1.2.0",
  origin: "local",
  enabled: true,
  builtin: false,
  documents: ["guide.md"],
  tools: [{ name: "read", description: "Read items", inputSchema: { type: "object" } }],
};

function renderAt(initialPath: string) {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  const root = createRootRoute({ component: () => <Outlet /> });
  const listRoute = createRoute({ getParentRoute: () => root, path: "/settings/plugins", component: PluginsInstalledPage });
  const detailRoute = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins/installed/$name",
    validateSearch: (s: Record<string, unknown>): { tab?: string; doc?: string } => ({
      tab: typeof s.tab === "string" ? s.tab : undefined,
      doc: typeof s.doc === "string" ? s.doc : undefined,
    }),
    component: PluginDetailPage,
  });
  const router = createRouter({
    routeTree: root.addChildren([listRoute, detailRoute]),
    history: createMemoryHistory({ initialEntries: [initialPath] }),
  });
  return {
    router,
    ...render(
      <QueryClientProvider client={query}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    ),
  };
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it("lists installed plugin metadata and opens standalone detail with rendered Markdown docs", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/plugins") return result({ items: [basePkg] });
    if (path === "/api/v1/plugins/jobs") return result({ items: [] });
    if (path === "/api/v1/plugins/{name}") {
      return result({ ...basePkg, automationGroups: [], standaloneRules: [], skills: [] });
    }
    if (path === "/api/v1/plugins/{name}/docs") {
      return result({
        name: "local.allowed",
        documents: [{ package: "local.allowed", name: "guide.md", path: "guide.md", content: "# Guide Heading\n\nDeclared guide text" }],
      });
    }
    return result({});
  });

  renderAt("/settings/plugins");
  expect(await screen.findByRole("button", { name: "local.allowed" })).toBeTruthy();
  expect(screen.getByText("1.2.0")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "local.allowed" }));
  expect(await screen.findByRole("heading", { name: "Guide Heading" })).toBeTruthy();
  expect(screen.getByText("Declared guide text")).toBeTruthy();
});

it("shows retryable error state when plugin list fails and recovers on retry", async () => {
  let fail = true;
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/plugins/jobs") return result({ items: [] });
    if (path === "/api/v1/plugins" && fail) throw new Error("Catalog unavailable");
    return result({ items: [basePkg] });
  });

  renderAt("/settings/plugins");
  expect(await screen.findByRole("alert")).toBeTruthy();
  fail = false;
  fireEvent.click(screen.getByRole("button", { name: wt("Retry") }));
  expect(await screen.findByRole("button", { name: "local.allowed" })).toBeTruthy();
});

it("keeps disabled rows manageable and toggles lifecycle + uninstall", async () => {
  let enabled = true;
  let removed = false;
  const calls: string[] = [];
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/plugins/jobs") return result({ items: [] });
    if (path === "/api/v1/plugin-services") return result({ items: [] });
    if (path === "/api/v1/plugins/{name}") {
      return result({ ...basePkg, enabled, automationGroups: [], standaloneRules: [], skills: [] });
    }
    if (path === "/api/v1/plugins/{name}/docs") return result({ name: "local.allowed", documents: [] });
    if (path === "/api/v1/plugins/{name}/in-use") {
      return result({ acceptedMounts: 0, activeAutomations: 0, ownTables: 0, pinnedPages: 0 });
    }
    return result({ items: removed ? [] : [{ ...basePkg, enabled }] });
  });
  vi.spyOn(client, "POST").mockImplementation((async (_path: string, options?: { body?: { name?: string; args?: { op?: string } } }) => {
    const op = options?.body?.args?.op ?? "";
    calls.push(op);
    if (op === "disable") enabled = false;
    if (op === "enable") enabled = true;
    return result({ output: "{}" });
  }) as never);
  vi.spyOn(client, "DELETE").mockImplementation((async () => {
    removed = true;
    calls.push("uninstall");
    return result({ name: "local.allowed", uninstalled: true });
  }) as never);

  renderAt("/settings/plugins");
  const toggle = await screen.findByRole("switch", { name: /启用 local\.allowed|Enable local\.allowed/i });
  fireEvent.click(toggle);
  await waitFor(() => expect(calls).toEqual(["disable"]));
  fireEvent.click(screen.getByRole("switch", { name: /启用 local\.allowed|Enable local\.allowed/i }));
  await waitFor(() => expect(calls).toEqual(["disable", "enable"]));

  fireEvent.click(screen.getByRole("button", { name: /设置|Settings/i }));
  fireEvent.keyDown(await screen.findByRole("button", { name: /更多操作|More actions/i }), { key: "ArrowDown" });
  fireEvent.click(within(await screen.findByRole("menu")).getByRole("menuitem", { name: /卸载|Uninstall/i }));
  fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: /卸载|Uninstall/i }));
  await waitFor(() => expect(calls).toEqual(["disable", "enable", "uninstall"]));
});
