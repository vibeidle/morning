// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { PluginWidgetCard } from "@/components/dashboard/plugin-widget-card";
import { RecordDetailPluginPanels } from "@/components/table/record-detail-plugin-panels";
import { client, type Principal } from "@/lib/api";
import { meKey } from "@/lib/auth";
import { events, type CloudEvent } from "@/lib/events";
import { chooseLocale } from "@/locales/locale-state";
import { pt } from "@/locales/plugins";
import { createAppRouter } from "@/router";

const SHA_WS = "1".repeat(64);
const SHA_ADMIN = "2".repeat(64);

const ok = <T,>(data: T) => ({
  data: { code: "ok", data },
  response: new Response(null, { status: 200 }),
});

const workspaceReader: Principal = {
  kind: "apikey",
  apiKeyID: "key_ws_reader",
  admin: false,
  allChannels: false,
  allChannelsReadOnly: true,
  channelAccess: false,
  morningAccess: false,
  workspaceRead: true,
  channelPermissions: [],
};

const noAccessReader: Principal = {
  kind: "apikey",
  apiKeyID: "key_none",
  admin: false,
  allChannels: false,
  allChannelsReadOnly: true,
  channelAccess: false,
  morningAccess: false,
  workspaceRead: false,
  channelPermissions: [],
};

const mixedCatalogItems = [
  {
    name: "weekly-report",
    description: "Workspace report",
    version: "1.0.0",
    execution: "sandboxed-ui",
    visibility: "workspace",
    acceptedMounts: {
      panels: [
        { panelID: "kpi", slot: "dashboard.widget" },
        { panelID: "rec", slot: "record.detail" },
      ],
    },
    ui: {
      digest: SHA_WS,
      pages: [{ id: "main", title: "Weekly Report" }],
      panels: [
        { id: "kpi", title: "Weekly KPI", slot: "dashboard.widget" },
        { id: "rec", title: "Record Summary", slot: "record.detail" },
      ],
    },
  },
  {
    name: "admin-tool",
    description: "Admin-only automation plugin",
    version: "1.0.0",
    execution: "privileged",
    visibility: "admin",
    ui: {
      digest: SHA_ADMIN,
      pages: [{ id: "console", title: "Admin Console" }],
      panels: [
        { id: "admin_kpi", title: "Admin Secret KPI", slot: "dashboard.widget" },
        { id: "admin_rec", title: "Admin Secret Record", slot: "record.detail" },
      ],
    },
  },
];

function makeQC(principal: Principal) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  qc.setQueryData(meKey, principal);
  return qc;
}

beforeEach(() => {
  chooseLocale("zh-Hans");
});

afterEach(() => {
  cleanup();
  chooseLocale("");
  vi.restoreAllMocks();
});

describe("Phase 2 Non-Admin plugin routes, /api/v1/views/plugins catalog, and missing-config readonly prompt", () => {
  it("allows workspaceRead non-admin to open visibility='workspace' plugin page via router while hiding 'admin-tool' admin plugin", async () => {
    const getSpy = vi.spyOn(client, "GET").mockImplementation((async (url: string) => {
      if (url === "/api/v1/me") return ok(workspaceReader);
      if (url === "/api/v1/views/plugins") return ok({ items: mixedCatalogItems });
      if (url === "/api/v1/views/plugin/{name}/config") return ok({ name: "weekly-report", config: { goal: 20 } });
      if (url === "/api/v1/channels") return ok({ items: [] });
      if (url === "/api/v1/plugins") throw new Error("Non-admin must never call /api/v1/plugins");
      return ok({});
    }) as never);

    const qc = makeQC(workspaceReader);
    const router = createAppRouter(qc, createMemoryHistory({ initialEntries: ["/plugins/weekly-report/main"] }));
    const { unmount } = render(
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      const iframe = document.querySelector<HTMLIFrameElement>("iframe");
      expect(iframe).not.toBeNull();
      expect(iframe?.getAttribute("src")).toContain(`/api/v1/views/plugin/weekly-report/main/${SHA_WS}`);
    });
    expect(getSpy).toHaveBeenCalledWith("/api/v1/views/plugins");
    expect(screen.queryByText("Admin Console")).toBeNull();
    unmount();

    const qc2 = makeQC(workspaceReader);
    const router2 = createAppRouter(qc2, createMemoryHistory({ initialEntries: ["/plugins/admin-tool/console"] }));
    const { unmount: unmount2 } = render(
      <QueryClientProvider client={qc2}>
        <RouterProvider router={router2} />
      </QueryClientProvider>,
    );
    await waitFor(() => {
      expect(screen.getByRole("alert").textContent).toContain(pt("ViewUnavailable"));
    });
    expect(document.querySelector("iframe")).toBeNull();
    unmount2();

    const qc3 = makeQC(noAccessReader);
    const router3 = createAppRouter(qc3, createMemoryHistory({ initialEntries: ["/plugins/weekly-report/main"] }));
    render(
      <QueryClientProvider client={qc3}>
        <RouterProvider router={router3} />
      </QueryClientProvider>,
    );
    await waitFor(() => {
      expect(router3.state.location.pathname).toBe("/channels");
    });
  });

  it("shows friendly readonly '请联系管理员完成配置' prompt (no form) when non-admin opens a plugin whose real /config returns needsConfig: true", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (url: string) => {
      if (url === "/api/v1/me") return ok(workspaceReader);
      if (url === "/api/v1/views/plugins") return ok({ items: mixedCatalogItems });
      if (url === "/api/v1/views/plugin/{name}/config") {
        return ok({ name: "weekly-report", config: {}, needsConfig: true });
      }
      if (url === "/api/v1/channels") return ok({ items: [] });
      return ok({});
    }) as never);

    const qc = makeQC(workspaceReader);
    const router = createAppRouter(qc, createMemoryHistory({ initialEntries: ["/plugins/weekly-report/main"] }));
    render(
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByText("请联系管理员完成配置")).toBeTruthy();
    });
    expect(document.querySelector("form")).toBeNull();
    expect(document.querySelector("iframe")).toBeNull();
  });

  it("subscribes workspaceRead-only non-admin users to real-time events and delivers private :u:<viewerKey> KV updates to mounted views", async () => {
    const subscribers = new Set<(event: CloudEvent) => void>();
    const subscribeSpy = vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      subscribers.add(fn);
      return () => {
        subscribers.delete(fn);
      };
    });
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(events, "onGap").mockImplementation(() => () => {});

    vi.spyOn(client, "GET").mockImplementation((async (url: string) => {
      if (url === "/api/v1/me") return ok(workspaceReader);
      if (url === "/api/v1/views/plugins") return ok({ items: mixedCatalogItems });
      if (url === "/api/v1/views/plugin/{name}/config") {
        return ok({ name: "weekly-report", config: { goal: 20 }, needsConfig: false });
      }
      if (url === "/api/v1/channels") return ok({ items: [] });
      return ok({});
    }) as never);

    const qc = makeQC(workspaceReader);
    const router = createAppRouter(qc, createMemoryHistory({ initialEntries: ["/plugins/weekly-report/main"] }));
    render(
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    let iframe: HTMLIFrameElement | null = null;
    await waitFor(() => {
      iframe = document.querySelector<HTMLIFrameElement>("iframe");
      expect(iframe).not.toBeNull();
    });
    expect(subscribeSpy).toHaveBeenCalled();

    const received: Array<{ id?: string; event?: string; value?: unknown }> = [];
    const { port1, port2 } = new MessageChannel();
    port1.onmessage = (e) => received.push(e.data as never);
    window.dispatchEvent(
      new MessageEvent("message", {
        data: { type: "morning-plugin-connect" },
        source: iframe!.contentWindow,
        ports: [port2],
      }),
    );
    port1.postMessage({ id: "r1", op: "lifecycle", action: "ready" });
    await waitFor(() => expect(received.some((m) => m.id === "r1")).toBe(true));

    for (const fn of subscribers) {
      fn({
        id: "ev_ws_kv_1",
        source: "/views/kv",
        type: "view.kv_changed",
        time: "2026-12-23T12:00:00Z",
        data: { scope: "plugin:weekly-report:u:key_ws_reader", key: "pin", revision: 4 },
      });
    }

    await waitFor(() => {
      expect(received).toContainEqual({
        type: "morning-plugin",
        event: "channel.event",
        value: {
          id: "ev_ws_kv_1",
          type: "morning.kv.changed",
          time: "2026-12-23T12:00:00Z",
          data: { key: "pin", revision: 4 },
        },
      });
    });
    port1.close();
  });

  it("renders workspace-visible PluginWidgetCard and RecordDetailPluginPanels for non-admin while hiding admin-only plugins", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (url: string) => {
      if (url === "/api/v1/me") return ok(workspaceReader);
      if (url === "/api/v1/views/plugins") return ok({ items: mixedCatalogItems });
      if (url === "/api/v1/plugins") throw new Error("Non-admin must never call /api/v1/plugins");
      return ok({});
    }) as never);

    const qc = makeQC(workspaceReader);
    render(
      <QueryClientProvider client={qc}>
        <PluginWidgetCard
          dashboardID="dash_1"
          widget={{
            id: "w_ws",
            type: "plugin",
            title: "Weekly KPI",
            span: 6,
            tableID: "node_t1",
            pluginPackage: "weekly-report",
            pluginPanelID: "kpi",
          }}
        />
        <PluginWidgetCard
          dashboardID="dash_1"
          widget={{
            id: "w_admin",
            type: "plugin",
            title: "Admin Secret KPI",
            span: 6,
            tableID: "node_t1",
            pluginPackage: "admin-tool",
            pluginPanelID: "admin_kpi",
          }}
        />
        <RecordDetailPluginPanels tableID="node_t1" rowID="row_1" readOnly={false} />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(document.querySelector('[data-plugin-widget-frame="weekly-report/kpi"] iframe')).not.toBeNull();
      expect(document.querySelector('[data-record-detail-frame-container="weekly-report:rec"] iframe')).not.toBeNull();
    });
    expect(document.querySelector('[data-plugin-widget-frame="admin-tool/admin_kpi"]')).toBeNull();
    expect(document.querySelector('[data-plugin-widget-placeholder="admin-only"]')).not.toBeNull();
    expect(document.querySelector('[data-record-detail-panel="admin-tool:admin_rec"]')).toBeNull();
  });
});
