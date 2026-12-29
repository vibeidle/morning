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
import { DetailVersionsTab } from "@/components/plugins/detail/detail-versions-tab";
import { PluginArchiveUpdateDialog } from "@/components/plugins/plugin-dialogs";
import PluginsInstalledView from "@/components/plugins/plugins-installed-view";
import { client, type Schemas } from "@/lib/api";
import { usesDirectSourceUpdate } from "@/lib/plugin-helpers";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { pluginsChinese } from "@/locales/plugins";
import PluginDetailPage from "@/pages/plugin-detail";

vi.mock("@/lib/auth", () => ({
  useSession: () => ({
    user: { subject: "admin", admin: true, kind: "local_admin" },
    isAdmin: true,
    loading: false,
  }),
}));

vi.mock("@/lib/events", () => ({
  useEvents: () => {},
}));

const ok = <T,>(data: T) => ({
  data: { code: "ok", data },
  response: new Response(JSON.stringify({ code: "ok", data }), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  }),
});

function makeQueryClient() {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

const OLD_DIGEST = "1".repeat(64);
const NEW_DIGEST = "deadbeef" + "2".repeat(56);

function makeLocalDouyinDetail(
  overrides: Partial<Schemas["http.PluginDetailResp"]> = {},
): Schemas["http.PluginDetailResp"] {
  return {
    name: "local-douyin",
    title: "Local Douyin",
    description: "Local directory plugin",
    version: "0.0.1",
    epoch: "ep-1",
    digest: OLD_DIGEST,
    origin: "installed",
    enabled: true,
    builtin: false,
    configurable: false,
    documents: [],
    permissions: ["exec"],
    riskLevel: "elevated",
    visibility: "admin",
    source: {
      spec: "/tmp/local-douyin",
      revision: OLD_DIGEST,
      installedAt: "2026-12-20T09:00:00Z",
    },
    update: {
      state: "available",
      current: OLD_DIGEST,
      revision: NEW_DIGEST,
      candidateDigest: NEW_DIGEST,
      approvalRequired: true,
    },
    tools: [],
    hooks: [],
    skills: [],
    automationGroups: [],
    standaloneRules: [],
    scanFindings: [],
    ...overrides,
  };
}

function renderDetailRoute(initialPath: string, queryClient = makeQueryClient()) {
  const root = createRootRoute({ component: () => <Outlet /> });
  const installed = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins",
    component: PluginsInstalledView,
  });
  const detail = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins/installed/$name",
    validateSearch: (s: Record<string, unknown>) => ({
      tab: typeof s.tab === "string" ? s.tab : undefined,
      at: typeof s.at === "string" ? s.at : undefined,
    }),
    component: PluginDetailPage,
  });
  const router = createRouter({
    routeTree: root.addChildren([installed, detail]),
    history: createMemoryHistory({ initialEntries: [initialPath] }),
  });
  return render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

describe("local-source plugin direct update", () => {
  beforeEach(() => {
    chooseLocale("zh-Hans");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("classifies tracked local and archive sources as direct-update while preserving npm/github/https version switching", () => {
    expect(
      usesDirectSourceUpdate({
        origin: "installed",
        builtin: false,
        source: { spec: "/tmp/local-douyin", revision: OLD_DIGEST, installedAt: "2026-12-20T00:00:00Z" },
      }),
    ).toBe(true);
    expect(
      usesDirectSourceUpdate({
        origin: "local",
        builtin: false,
        source: { spec: "~/plugins/local-douyin", revision: OLD_DIGEST, installedAt: "2026-12-20T00:00:00Z" },
      }),
    ).toBe(true);
    expect(usesDirectSourceUpdate({ origin: "local", builtin: false })).toBe(false);
    expect(usesDirectSourceUpdate({ origin: "dev", builtin: false })).toBe(false);
    expect(usesDirectSourceUpdate({ origin: "builtin", builtin: true })).toBe(false);
    expect(
      usesDirectSourceUpdate({
        origin: "installed",
        builtin: false,
        source: { spec: "https://cdn.example/pkg.zip", revision: "1.0.0", installedAt: "2026-12-20T00:00:00Z" },
      }),
    ).toBe(true);
    expect(
      usesDirectSourceUpdate({
        origin: "installed",
        builtin: false,
        source: { spec: "https://cdn.example/download/42", revision: "1.0.0", installedAt: "2026-12-20T00:00:00Z" },
        update: { state: "available", current: "1.0.0", revision: "1.1.0", directArchive: true },
      }),
    ).toBe(true);
    expect(
      usesDirectSourceUpdate(
        {
          origin: "installed",
          builtin: false,
          source: { spec: "https://cdn.example/download/42", revision: "1.0.0", installedAt: "2026-12-20T00:00:00Z" },
        },
        { supportsVersions: false, directArchive: false },
      ),
    ).toBe(true);
    expect(
      usesDirectSourceUpdate({
        origin: "installed",
        builtin: false,
        source: { spec: "npm:@acme/plugin", revision: "1.0.0", installedAt: "2026-12-20T00:00:00Z" },
      }),
    ).toBe(false);
    expect(
      usesDirectSourceUpdate({
        origin: "installed",
        builtin: false,
        source: { spec: "github:acme/plugin", revision: "a".repeat(40), installedAt: "2026-12-20T00:00:00Z" },
      }),
    ).toBe(false);
    expect(
      usesDirectSourceUpdate({
        origin: "installed",
        builtin: false,
        source: {
          spec: "https://plugins.example.com/demo/manifest.json",
          revision: "1.0.0",
          installedAt: "2026-12-20T00:00:00Z",
        },
      }),
    ).toBe(false);
  });

  it("1. PluginDetailPage updates local plugin without opening Versions tab via /validate + /update and never calls /switch-version", async () => {
    const pkg = makeLocalDouyinDetail();
    const getPaths: string[] = [];
    const postCalls: Array<{ path: string; body: unknown }> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      getPaths.push(path);
      if (path === "/api/v1/plugins/{name}") return ok(pkg);
      if (path === "/api/v1/plugins") return ok({ items: [pkg] });
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/services") return ok({ items: [] });
      if (path === "/api/v1/plugins/{name}/docs") return ok({ name: "local-douyin", documents: [] });
      if (path === "/api/v1/plugin-settings") {
        return ok({
          checkUpdatesEnabled: true,
          defaultAutoUpdate: "manual",
          pinNewPagesDefault: false,
          sidebarOrder: [],
          replacementOrder: {},
        });
      }
      return ok({});
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      postCalls.push({ path, body: opts?.body });
      if (path === "/api/v1/plugins/validate") {
        return ok({
          name: "local-douyin",
          version: "0.0.2",
          digest: NEW_DIGEST,
          permissions: ["exec"],
          execWarning: true,
          findings: [],
        });
      }
      if (path === "/api/v1/plugins/update") return ok({ updated: ["local-douyin"] });
      return ok({});
    }) as never);

    renderDetailRoute("/settings/plugins/installed/local-douyin");
    fireEvent.click(await screen.findByRole("button", { name: pluginsChinese.ReviewAndUpdate }));

    const dlg = await screen.findByRole("dialog");
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/validate",
        body: { source: "/tmp/local-douyin", pluginName: "local-douyin" },
      }),
    );

    expect(await within(dlg).findByText("0.0.2")).toBeTruthy();
    expect(within(dlg).getByText(pluginsChinese.OriginLocal)).toBeTruthy();
    expect(within(dlg).queryByText(pluginsChinese.TrackArchive)).toBeNull();
    expect(within(dlg).queryByText(NEW_DIGEST, { selector: "span" })).toBeNull();

    const confirmBtn = within(dlg).getByRole("button", { name: pluginsChinese.Update }) as HTMLButtonElement;
    expect(confirmBtn.disabled).toBe(true);
    fireEvent.click(within(dlg).getByRole("checkbox"));
    expect(confirmBtn.disabled).toBe(false);
    fireEvent.click(confirmBtn);

    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/update",
        body: { names: ["local-douyin"], approvedDigests: { "local-douyin": NEW_DIGEST } },
      }),
    );
    expect(postCalls.some((c) => c.path === "/api/v1/plugins/{name}/switch-version")).toBe(false);
    expect(getPaths).not.toContain("/api/v1/plugins/{name}/versions");
  });

  it("2. PluginsInstalledView row Update updates local plugin via /validate + /update with zero /switch-version calls", async () => {
    const pkg = makeLocalDouyinDetail();
    const postCalls: Array<{ path: string; body: unknown }> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") return ok({ items: [pkg] });
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/services") return ok({ items: [] });
      return ok({});
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      postCalls.push({ path, body: opts?.body });
      if (path === "/api/v1/plugins/validate") {
        return ok({
          name: "local-douyin",
          version: "0.0.2",
          digest: NEW_DIGEST,
          permissions: ["exec"],
          execWarning: true,
          findings: [],
        });
      }
      if (path === "/api/v1/plugins/update") return ok({ updated: ["local-douyin"] });
      return ok({});
    }) as never);

    renderDetailRoute("/settings/plugins");
    fireEvent.click(await screen.findByRole("button", { name: pluginsChinese.ReviewAndUpdate }));

    const dlg = await screen.findByRole("dialog");
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/validate",
        body: { source: "/tmp/local-douyin", pluginName: "local-douyin" },
      }),
    );
    expect(within(dlg).getByText(pluginsChinese.OriginLocal)).toBeTruthy();

    fireEvent.click(await within(dlg).findByRole("checkbox"));
    fireEvent.click(within(dlg).getByRole("button", { name: pluginsChinese.Update }));

    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/update",
        body: { names: ["local-douyin"], approvedDigests: { "local-douyin": NEW_DIGEST } },
      }),
    );
    expect(postCalls.some((c) => c.path === "/api/v1/plugins/{name}/switch-version")).toBe(false);
  });

  it("3. PluginsInstalledView batch Update opens direct update dialog for gated local plugin with zero /switch-version calls", async () => {
    const pkg = makeLocalDouyinDetail();
    const postCalls: Array<{ path: string; body: unknown }> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") return ok({ items: [pkg] });
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/services") return ok({ items: [] });
      return ok({});
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      postCalls.push({ path, body: opts?.body });
      if (path === "/api/v1/plugins/validate") {
        return ok({
          name: "local-douyin",
          version: "0.0.2",
          digest: NEW_DIGEST,
          permissions: ["exec"],
          execWarning: true,
          findings: [],
        });
      }
      if (path === "/api/v1/plugins/update") return ok({ updated: ["local-douyin"] });
      return ok({});
    }) as never);

    renderDetailRoute("/settings/plugins");
    const batchBtn = await screen.findByRole("button", {
      name: formatMessage(pluginsChinese.UpdateCount, { count: 1 }),
    });
    fireEvent.click(batchBtn);

    const dlg = await screen.findByRole("dialog");
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/validate",
        body: { source: "/tmp/local-douyin", pluginName: "local-douyin" },
      }),
    );
    expect(within(dlg).getByText(pluginsChinese.OriginLocal)).toBeTruthy();

    fireEvent.click(await within(dlg).findByRole("checkbox"));
    fireEvent.click(within(dlg).getByRole("button", { name: pluginsChinese.Update }));

    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/update",
        body: { names: ["local-douyin"], approvedDigests: { "local-douyin": NEW_DIGEST } },
      }),
    );
    expect(postCalls.some((c) => c.path === "/api/v1/plugins/{name}/switch-version")).toBe(false);
  });

  it("4. DetailVersionsTab skips /versions for local plugins, renders local copy/badge, and triggers onRequestArchiveUpdate", () => {
    const getSpy = vi.spyOn(client, "GET");
    const onArchiveUpdate = vi.fn();
    const pkg = makeLocalDouyinDetail();

    render(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailVersionsTab detail={pkg} onRequestSwitch={vi.fn()} onRequestArchiveUpdate={onArchiveUpdate} />
      </QueryClientProvider>,
    );

    expect(getSpy).not.toHaveBeenCalled();
    expect(screen.getByText(pluginsChinese.OriginLocal)).toBeTruthy();
    expect(screen.queryByText(pluginsChinese.TrackArchive)).toBeNull();
    expect(screen.queryByText(pluginsChinese.VersionsArchiveNote)).toBeNull();
    expect(screen.getByText("/tmp/local-douyin")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.ReviewAndUpdate }));
    expect(onArchiveUpdate).toHaveBeenCalledTimes(1);
  });

  it("displays short digest cleanly in PluginArchiveUpdateDialog when version is unchanged on local update", async () => {
    const pkg = makeLocalDouyinDetail();
    const onUpdated = vi.fn();

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/validate") {
        return ok({
          name: "local-douyin",
          version: "0.0.1",
          digest: NEW_DIGEST,
          permissions: ["exec"],
          execWarning: true,
          findings: [],
        });
      }
      if (path === "/api/v1/plugins/update") return ok({ updated: ["local-douyin"] });
      return ok({});
    }) as never);

    render(
      <QueryClientProvider client={makeQueryClient()}>
        <PluginArchiveUpdateDialog pkg={pkg} onClose={vi.fn()} onUpdated={onUpdated} />
      </QueryClientProvider>,
    );

    const dlg = await screen.findByRole("dialog");
    expect(await within(dlg).findByText("0.0.1 (deadbeef)")).toBeTruthy();
    expect(within(dlg).queryByText(NEW_DIGEST, { selector: "span" })).toBeNull();

    fireEvent.click(within(dlg).getByRole("checkbox"));
    fireEvent.click(within(dlg).getByRole("button", { name: pluginsChinese.Update }));

    await waitFor(() => expect(onUpdated).toHaveBeenCalledWith("local-douyin", "0.0.1 (deadbeef)"));
  });

  it("binds approval checkbox to preview digest so cached approval cannot approve a newer refetched digest", async () => {
    const digestA = "a".repeat(64);
    const digestB = "c".repeat(64);
    const pkg = makeLocalDouyinDetail();
    const postCalls: Array<{ path: string; body: unknown }> = [];
    let validateCount = 0;
    let resolveSecondValidate!: (value: ReturnType<typeof ok>) => void;

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") return ok({ items: [pkg] });
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/services") return ok({ items: [] });
      return ok({});
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      postCalls.push({ path, body: opts?.body });
      if (path === "/api/v1/plugins/validate") {
        validateCount += 1;
        if (validateCount === 1) {
          return ok({
            name: "local-douyin",
            version: "0.0.2",
            digest: digestA,
            permissions: ["exec"],
            execWarning: true,
            findings: [],
          });
        }
        return new Promise((resolve) => {
          resolveSecondValidate = resolve;
        });
      }
      if (path === "/api/v1/plugins/update") return ok({ updated: ["local-douyin"] });
      return ok({});
    }) as never);

    const qc = makeQueryClient();
    renderDetailRoute("/settings/plugins", qc);

    fireEvent.click(await screen.findByRole("button", { name: pluginsChinese.ReviewAndUpdate }));
    const firstDlg = await screen.findByRole("dialog");
    expect(await within(firstDlg).findByText(digestA)).toBeTruthy();
    fireEvent.click(within(firstDlg).getByRole("button", { name: "取消" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.ReviewAndUpdate }));
    const reopenedDlg = await screen.findByRole("dialog");
    await waitFor(() => expect(validateCount).toBe(2));
    expect(within(reopenedDlg).getByText(digestA)).toBeTruthy();

    const checkbox = within(reopenedDlg).getByRole("checkbox");
    fireEvent.click(checkbox);
    const submitBtn = within(reopenedDlg).getByRole("button", { name: pluginsChinese.Update }) as HTMLButtonElement;
    expect(submitBtn.disabled).toBe(true);

    resolveSecondValidate(
      ok({
        name: "local-douyin",
        version: "0.0.2",
        digest: digestB,
        permissions: ["exec"],
        execWarning: true,
        findings: [],
      }),
    );

    expect(await within(reopenedDlg).findByText(digestB)).toBeTruthy();
    await waitFor(() => expect(checkbox.getAttribute("aria-checked")).toBe("false"));
    expect(submitBtn.disabled).toBe(true);
    expect(postCalls.some((c) => c.path === "/api/v1/plugins/update")).toBe(false);

    fireEvent.click(checkbox);
    expect(checkbox.getAttribute("aria-checked")).toBe("true");
    expect(submitBtn.disabled).toBe(false);
    fireEvent.click(submitBtn);

    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/update",
        body: { names: ["local-douyin"], approvedDigests: { "local-douyin": digestB } },
      }),
    );
    expect(postCalls.some((c) => c.path === "/api/v1/plugins/{name}/switch-version")).toBe(false);
  });
});
