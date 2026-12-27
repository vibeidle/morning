// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { client, type Schemas } from "@/lib/api";
import { events, type CloudEvent } from "@/lib/events";
import { usePluginEvents } from "@/lib/plugins";
import { chooseLocale } from "@/locales/locale-state";
import { pt } from "@/locales/plugins";
import PluginDetailPage from "@/pages/plugin-detail";
import PluginsInstalledPage from "@/pages/plugins-installed";

vi.mock("@/lib/auth", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/auth")>();
  return {
    ...actual,
    useOptionalAdmin: () => true,
  };
});

const ok = <T,>(data: T) => ({ data: { code: "ok", data }, response: new Response(null) });

function makeQC() {
  return new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
}

function makeDetail(name: string): Schemas["http.PluginDetailResp"] {
  return {
    name,
    title: "Bridge Plugin",
    description: "Runs a supervised local bridge service.",
    version: "1.0.0",
    epoch: "ep-1",
    digest: "a".repeat(64),
    origin: "local",
    enabled: true,
    builtin: false,
    permissions: ["exec"],
    riskLevel: "elevated",
    visibility: "admin",
    documents: [],
    tools: [],
    skills: [],
    automationGroups: [],
    standaloneRules: [],
    hooks: [],
    inUse: {
      activeAutomations: 0,
      activeBots: 0,
      referencingRules: 0,
      referencingChats: 0,
      pinnedPages: 0,
      acceptedMounts: 0,
      ownTables: 0,
    },
  };
}

function renderDetail(qc: QueryClient, initialUrl: string) {
  function Shell() {
    usePluginEvents(true);
    return <Outlet />;
  }
  const root = createRootRoute({ component: Shell });
  const installedRoute = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins",
    component: () => <div>Installed list</div>,
  });
  const detailRoute = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins/installed/$name",
    validateSearch: (s: Record<string, unknown>) => ({
      tab: typeof s.tab === "string" ? s.tab : undefined,
      view: typeof s.view === "string" ? s.view : undefined,
    }),
    component: PluginDetailPage,
  });
  const router = createRouter({
    routeTree: root.addChildren([installedRoute, detailRoute]),
    history: createMemoryHistory({ initialEntries: [initialUrl] }),
  });
  return render(
    <QueryClientProvider client={qc}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  chooseLocale("en");
  if (typeof ResizeObserver === "undefined") {
    vi.stubGlobal("ResizeObserver", class {
      observe() {}
      disconnect() {}
    });
  }
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Plugin Managed Services UI", () => {
  it("renders Services subview, failure diagnostic, digestMismatch warning, stop/restart controls, disable/uninstall impacts, and SSE refresh", async () => {
    const pkg = "tg-bridge";
    const listeners = new Set<(event: CloudEvent) => void>();
    vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      listeners.add(fn);
      return () => {
        listeners.delete(fn);
      };
    });
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});

    let services: Schemas["http.PluginServiceResp"][] = [
      {
        package: pkg,
        name: "daemon",
        argv: ["/usr/local/bin/tg-bridge", "--serve"],
        cwd: "bin",
        desiredState: "running",
        phase: "failed",
        failure: "E_AUTH: session expired",
        restartCount: 5,
        updatedAt: "2026-12-27T06:00:00Z",
        digestMismatch: true,
      },
      {
        package: pkg,
        name: "worker",
        argv: ["/usr/local/bin/worker"],
        desiredState: "running",
        phase: "running",
        restartCount: 0,
        startedAt: "2026-12-27T05:55:00Z",
        updatedAt: "2026-12-27T05:55:00Z",
      },
      {
        package: "other-plugin",
        name: "foreign-svc",
        argv: ["/bin/sleep", "60"],
        desiredState: "running",
        phase: "running",
        restartCount: 0,
        startedAt: "2026-12-27T05:50:00Z",
        updatedAt: "2026-12-27T05:50:00Z",
      },
    ];

    let servicesFetchCount = 0;
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true });
      if (path === "/api/v1/plugins/{name}") return ok(makeDetail(pkg));
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugin-services") {
        servicesFetchCount += 1;
        return ok({ items: services });
      }
      if (path === "/api/v1/plugins/{name}/logs") return ok({ name: pkg, items: [] });
      if (path === "/api/v1/plugins/{name}/runtime") return ok({ events: [], http: [], kv: [] });
      if (path === "/api/v1/plugins/{name}/in-use") return ok(makeDetail(pkg).inUse);
      return ok({});
    }) as never);

    const postCalls: Array<{ path: string; params?: unknown }> = [];
    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { params?: unknown }) => {
      postCalls.push({ path, params: opts?.params });
      if (path === "/api/v1/plugins/{name}/services/{service}/restart") {
        services = services.map((s) =>
          s.package === pkg && s.name === "daemon"
            ? { ...s, phase: "running", failure: undefined, digestMismatch: false, restartCount: 0, startedAt: "2026-12-27T06:05:00Z" }
            : s,
        );
        return ok(services[0]);
      }
      if (path === "/api/v1/plugins/{name}/services/{service}/stop") {
        services = services.map((s) =>
          s.package === pkg && s.name === "worker"
            ? { ...s, phase: "stopped", desiredState: "stopped", startedAt: undefined }
            : s,
        );
        return ok(services[1]);
      }
      return ok({});
    }) as never);

    const qc = makeQC();
    qc.setQueryData(["me"], { kind: "apikey", admin: true });
    renderDetail(qc, `/settings/plugins/installed/${pkg}?tab=activity&view=services`);

    expect(await screen.findByText("daemon")).toBeTruthy();
    expect(screen.getByText("/usr/local/bin/tg-bridge --serve")).toBeTruthy();
    expect(screen.getByText("cwd: bin")).toBeTruthy();
    expect(screen.getByText("E_AUTH: session expired")).toBeTruthy();
    expect(screen.getByText(pt("ServiceDigestMismatch"))).toBeTruthy();
    expect(screen.getByText("worker")).toBeTruthy();
    expect(screen.queryByText("foreign-svc")).toBeNull();

    const activityTab = screen.getByRole("tab", { name: pt("TabActivity") });
    expect(activityTab.querySelector(`[title="${pt("ServiceErrorsDot")}"]`)).not.toBeNull();

    const daemonSection = screen.getByText("daemon").closest("section")!;
    fireEvent.click(within(daemonSection).getByRole("button", { name: pt("RestartService") }));
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/{name}/services/{service}/restart",
        params: { path: { name: pkg, service: "daemon" } },
      }),
    );
    await waitFor(() => expect(screen.queryByText("E_AUTH: session expired")).toBeNull());

    const workerSection = screen.getByText("worker").closest("section")!;
    fireEvent.click(within(workerSection).getByRole("button", { name: pt("StopService") }));
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/{name}/services/{service}/stop",
        params: { path: { name: pkg, service: "worker" } },
      }),
    );

    const countBeforeEvent = servicesFetchCount;
    act(() => {
      for (const fn of listeners) {
        fn({
          type: "plugin.changed",
          source: `/plugins/${pkg}`,
          data: { name: pkg, enabled: true },
        } as CloudEvent);
      }
    });
    await waitFor(() => expect(servicesFetchCount).toBeGreaterThan(countBeforeEvent));

    const toggle = screen.getByRole("switch", { name: `Enable ${pkg}` });
    fireEvent.click(toggle);
    const disableDialog = await screen.findByRole("dialog");
    expect(within(disableDialog).getByText("1 active managed service(s) will be stopped")).toBeTruthy();
    fireEvent.click(within(disableDialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    fireEvent.keyDown(screen.getByRole("button", { name: pt("MoreActions") }), { key: "ArrowDown" });
    fireEvent.click(await screen.findByRole("menuitem", { name: pt("Uninstall") }));
    const uninstallDialog = await screen.findByRole("dialog");
    expect(within(uninstallDialog).getByText("2 managed service(s) will be stopped and removed")).toBeTruthy();
  });

  it("opens disable and uninstall confirmation dialogs on installed plugins list when a plugin only has running services", async () => {
    const pkg: Schemas["http.PluginResp"] = {
      name: "sample-connector",
      digest: "d".repeat(64),
      description: "Sample connector",
      version: "1.0.0",
      riskLevel: "elevated",
      permissions: ["exec"],
      visibility: "admin",
      origin: "local",
      enabled: true,
      builtin: false,
      documents: [],
      tools: [],
      inUse: {
        activeAutomations: 0,
        activeBots: 0,
        referencingRules: 0,
        referencingChats: 0,
        pinnedPages: 0,
        acceptedMounts: 0,
        ownTables: 0,
      },
    };
    const services: Schemas["http.PluginServiceResp"][] = [
      {
        package: pkg.name,
        name: "daemon",
        argv: ["/usr/local/bin/sample-daemon"],
        desiredState: "running",
        phase: "running",
        restartCount: 0,
        startedAt: "2026-12-27T06:00:00Z",
        updatedAt: "2026-12-27T06:00:00Z",
      },
    ];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") return ok({ items: [pkg] });
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugin-services") return ok({ items: services });
      if (path === "/api/v1/plugins/{name}/in-use") return ok(pkg.inUse);
      return ok({});
    }) as never);

    const postCalls: string[] = [];
    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      postCalls.push(path);
      return ok({});
    }) as never);

    const root = createRootRoute({ component: () => <Outlet /> });
    const installedRoute = createRoute({
      getParentRoute: () => root,
      path: "/settings/plugins",
      component: PluginsInstalledPage,
    });
    const router = createRouter({
      routeTree: root.addChildren([installedRoute]),
      history: createMemoryHistory({ initialEntries: ["/settings/plugins"] }),
    });

    const qc = makeQC();
    qc.setQueryData(["me"], { kind: "apikey", admin: true });
    render(
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    const enableSwitch = await screen.findByRole("switch", { name: `Enable ${pkg.name}` });
    await waitFor(() => expect(qc.getQueryData(["plugin-services"])).toEqual(services));
    fireEvent.click(enableSwitch);

    const disableDialog = await screen.findByRole("dialog");
    expect(within(disableDialog).getByText("1 active managed service(s) will be stopped")).toBeTruthy();
    expect(postCalls).toEqual([]);
    fireEvent.click(within(disableDialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    fireEvent.keyDown(screen.getByRole("button", { name: `More actions for ${pkg.name}` }), { key: "ArrowDown" });
    fireEvent.click(await screen.findByRole("menuitem", { name: pt("Uninstall") }));
    const uninstallDialog = await screen.findByRole("dialog");
    expect(within(uninstallDialog).getByText("1 managed service(s) will be stopped and removed")).toBeTruthy();
  });

  it("opens disable confirmation dialog on plugin detail when only a failed desired-running service exists", async () => {
    const pkg = "failed-svc-plugin";
    const services: Schemas["http.PluginServiceResp"][] = [
      {
        package: pkg,
        name: "daemon",
        argv: ["/usr/local/bin/failing-daemon"],
        desiredState: "running",
        phase: "failed",
        failure: "E_CRASH: crashed 5 times",
        restartCount: 5,
        updatedAt: "2026-12-27T06:00:00Z",
        digestMismatch: false,
      },
    ];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true });
      if (path === "/api/v1/plugins/{name}") return ok(makeDetail(pkg));
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugin-services") return ok({ items: services });
      if (path === "/api/v1/plugins/{name}/logs") return ok({ name: pkg, items: [] });
      if (path === "/api/v1/plugins/{name}/runtime") return ok({ events: [], http: [], kv: [] });
      if (path === "/api/v1/plugins/{name}/in-use") return ok(makeDetail(pkg).inUse);
      return ok({});
    }) as never);

    const postCalls: string[] = [];
    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      postCalls.push(path);
      return ok({});
    }) as never);

    const qc = makeQC();
    qc.setQueryData(["me"], { kind: "apikey", admin: true });
    renderDetail(qc, `/settings/plugins/installed/${pkg}?tab=activity&view=services`);

    expect(await screen.findByText("daemon")).toBeTruthy();
    const toggle = screen.getByRole("switch", { name: `Enable ${pkg}` });
    fireEvent.click(toggle);

    const disableDialog = await screen.findByRole("dialog");
    expect(within(disableDialog).getByText("1 failed managed service(s) will be set to stopped")).toBeTruthy();
    expect(postCalls).toEqual([]);
  });

  it("blocks silent disable on installed plugins list while plugin-services query is pending", async () => {
    const pkg: Schemas["http.PluginResp"] = {
      name: "pending-connector",
      digest: "d".repeat(64),
      description: "Pending service check",
      version: "1.0.0",
      riskLevel: "elevated",
      permissions: ["exec"],
      visibility: "admin",
      origin: "local",
      enabled: true,
      builtin: false,
      documents: [],
      tools: [],
      inUse: {
        activeAutomations: 0,
        activeBots: 0,
        referencingRules: 0,
        referencingChats: 0,
        pinnedPages: 0,
        acceptedMounts: 0,
        ownTables: 0,
      },
    };
    const services: Schemas["http.PluginServiceResp"][] = [
      {
        package: pkg.name,
        name: "daemon",
        argv: ["/usr/local/bin/sample-daemon"],
        desiredState: "running",
        phase: "running",
        restartCount: 0,
        startedAt: "2026-12-27T06:00:00Z",
        updatedAt: "2026-12-27T06:00:00Z",
      },
    ];

    let releaseServices!: () => void;
    const servicesPromise = new Promise<ReturnType<typeof ok<{ items: Schemas["http.PluginServiceResp"][] }>>>((resolve) => {
      releaseServices = () => resolve(ok({ items: services }));
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") return ok({ items: [pkg] });
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugin-services") return servicesPromise;
      return ok({});
    }) as never);

    const postCalls: string[] = [];
    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      postCalls.push(path);
      return ok({});
    }) as never);

    const root = createRootRoute({ component: () => <Outlet /> });
    const installedRoute = createRoute({
      getParentRoute: () => root,
      path: "/settings/plugins",
      component: PluginsInstalledPage,
    });
    const router = createRouter({
      routeTree: root.addChildren([installedRoute]),
      history: createMemoryHistory({ initialEntries: ["/settings/plugins"] }),
    });

    const qc = makeQC();
    qc.setQueryData(["me"], { kind: "apikey", admin: true });
    render(
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    const enableSwitch = await screen.findByRole("switch", { name: `Enable ${pkg.name}` });
    expect((enableSwitch as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(enableSwitch);
    expect(postCalls).toEqual([]);
    expect(screen.queryByRole("dialog")).toBeNull();

    act(() => {
      releaseServices();
    });
    await waitFor(() => expect((enableSwitch as HTMLButtonElement).disabled).toBe(false));

    fireEvent.click(enableSwitch);
    const disableDialog = await screen.findByRole("dialog");
    expect(within(disableDialog).getByText("1 active managed service(s) will be stopped")).toBeTruthy();
    expect(postCalls).toEqual([]);
  });

  it("blocks silent disable on plugin detail while plugin-services query is pending", async () => {
    const pkg = "pending-detail-plugin";
    const services: Schemas["http.PluginServiceResp"][] = [
      {
        package: pkg,
        name: "daemon",
        argv: ["/usr/local/bin/failing-daemon"],
        desiredState: "running",
        phase: "failed",
        failure: "E_CRASH: crashed 5 times",
        restartCount: 5,
        updatedAt: "2026-12-27T06:00:00Z",
        digestMismatch: false,
      },
    ];

    let releaseServices!: () => void;
    const servicesPromise = new Promise<ReturnType<typeof ok<{ items: Schemas["http.PluginServiceResp"][] }>>>((resolve) => {
      releaseServices = () => resolve(ok({ items: services }));
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true });
      if (path === "/api/v1/plugins/{name}") return ok(makeDetail(pkg));
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugin-services") return servicesPromise;
      if (path === "/api/v1/plugins/{name}/logs") return ok({ name: pkg, items: [] });
      if (path === "/api/v1/plugins/{name}/runtime") return ok({ events: [], http: [], kv: [] });
      if (path === "/api/v1/plugins/{name}/in-use") return ok(makeDetail(pkg).inUse);
      return ok({});
    }) as never);

    const postCalls: string[] = [];
    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      postCalls.push(path);
      return ok({});
    }) as never);

    const qc = makeQC();
    qc.setQueryData(["me"], { kind: "apikey", admin: true });
    renderDetail(qc, `/settings/plugins/installed/${pkg}`);

    const toggle = await screen.findByRole("switch", { name: `Enable ${pkg}` });
    expect((toggle as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(toggle);
    expect(postCalls).toEqual([]);
    expect(screen.queryByRole("dialog")).toBeNull();

    act(() => {
      releaseServices();
    });
    await waitFor(() => expect((toggle as HTMLButtonElement).disabled).toBe(false));

    fireEvent.click(toggle);
    const disableDialog = await screen.findByRole("dialog");
    expect(within(disableDialog).getByText("1 failed managed service(s) will be set to stopped")).toBeTruthy();
    expect(postCalls).toEqual([]);
  });
});
