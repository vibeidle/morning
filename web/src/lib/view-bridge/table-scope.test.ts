import { afterEach, describe, expect, it, vi } from "vitest";
import { client } from "../api";
import { ViewBridgeSession } from "./session";
import type { LoadedViewInstance, PluginViewContext, UseStatelessViewOptions, ViewPoolZone } from "./types";

class MockPort {
  onmessage: ((event: MessageEvent) => void) | null = null;
  peer?: MockPort;
  closed = false;
  start() {}
  close() {
    this.closed = true;
  }
  postMessage(data: unknown) {
    if (this.closed || !this.peer || this.peer.closed) return;
    this.peer.onmessage?.({ data } as MessageEvent);
  }
}

function makePortPair() {
  const port1 = new MockPort();
  const port2 = new MockPort();
  port1.peer = port2;
  port2.peer = port1;
  return { port1, port2 };
}

const SHA_A = "b".repeat(64);

interface BridgeReply {
  id?: string;
  value?: unknown;
  error?: string;
  status?: number;
  code?: string;
}

function mountPluginSession(params: {
  context: PluginViewContext;
  zone: ViewPoolZone;
  options: UseStatelessViewOptions;
  navigate?: () => unknown;
}) {
  const frame = document.createElement("iframe");
  document.body.appendChild(frame);
  const instance: LoadedViewInstance = {
    targetKey: `plugin::acme-db::panel::`,
    target: { kind: "plugin", name: "acme-db", entryID: "panel", sha: SHA_A },
    sha: SHA_A,
    reloadCount: 0,
    scheme: "light",
  };
  const session = new ViewBridgeSession(
    instance,
    {
      getIframe: () => frame,
      getLive: () => ({
        context: params.context,
        visible: true,
        zone: params.zone,
        allowSuggestions: false,
        options: params.options,
      }),
      getLocation: () => undefined,
      navigate: params.navigate ?? vi.fn(),
      handshakeTimeoutMs: 10_000,
    },
    () => {},
  );
  session.start();

  const { port1, port2 } = makePortPair();
  const replies: BridgeReply[] = [];
  port1.onmessage = (event) => replies.push(event.data as BridgeReply);
  window.dispatchEvent(
    new MessageEvent("message", {
      data: { type: "morning-plugin-connect" },
      source: frame.contentWindow,
      ports: [port2 as unknown as MessagePort],
    }),
  );

  let seq = 0;
  const exchange = async (payload: Record<string, unknown>): Promise<BridgeReply> => {
    const id = String(++seq);
    const startIdx = replies.length;
    port1.postMessage({ id, ...payload });
    await vi.waitFor(() => {
      const found = replies.slice(startIdx).find((r) => r.id === id);
      if (!found) throw new Error(`waiting for reply ${id}`);
    });
    return replies.slice(startIdx).find((r) => r.id === id)!;
  };

  const cleanup = () => {
    session.dispose();
    frame.remove();
  };

  return { session, exchange, cleanup };
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("L4 Host-Bound allowedTableIDs Security Lock (W4-2)", () => {
  it("blocks cross-table exfiltration & mutation on tableB from a table.view bound to tableA with 403 and 0 HTTP calls", async () => {
    const getSpy = vi.spyOn(client, "GET").mockResolvedValue({
      data: { code: "ok", data: { id: "node_table_a" } },
      response: new Response(null, { status: 200 }),
    } as never);
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue({
      data: { code: "ok", data: { items: [] } },
      response: new Response(null, { status: 200 }),
    } as never);
    const patchSpy = vi.spyOn(client, "PATCH").mockResolvedValue({
      data: { code: "ok", data: { status: "committed" } },
      response: new Response(null, { status: 200 }),
    } as never);
    const openRecordSpy = vi.fn();

    const { exchange, cleanup } = mountPluginSession({
      zone: "main",
      context: {
        slot: "table.view",
        tableID: "node_table_a",
        viewID: "view_1",
        isAdmin: true,
        canWrite: true,
      },
      options: {
        allowedTableIDs: ["node_table_a"],
        allowTableWrite: true,
        onOpenRecord: openRecordSpy,
      },
    });

    try {
      const readyReply = await exchange({ op: "ready" });
      const caps = (readyReply.value as { capabilities?: string[] }).capabilities ?? [];
      expect(caps).toContain("table.read");
      expect(caps).toContain("table.write");

      const attacks: Array<Record<string, unknown>> = [
        { op: "table.getSchema", tableID: "node_table_b" },
        { op: "table.queryWindow", tableID: "node_table_b", query: { fields: ["fld_1"], limit: 50 } },
        { op: "table.queryStats", tableID: "node_table_b", query: { aggregate: [{ name: "c", op: "count" }] } },
        { op: "table.mutateRows", tableID: "node_table_b", payload: { op: "update", updates: [{ rowID: "r1", cells: {} }] } },
        { op: "table.openRecord", tableID: "node_table_b", rowID: "row_secret" },
      ];

      for (const attack of attacks) {
        const res = await exchange(attack);
        expect(res.status, `op=${String(attack.op)}`).toBe(403);
        expect(res.code, `op=${String(attack.op)}`).toBe("forbidden_table_scope");
        expect(res.error).toBeTruthy();
      }

      expect(getSpy).toHaveBeenCalledTimes(0);
      expect(postSpy).toHaveBeenCalledTimes(0);
      expect(patchSpy).toHaveBeenCalledTimes(0);
      expect(openRecordSpy).toHaveBeenCalledTimes(0);

      const schemaRes = await exchange({ op: "table.getSchema" });
      expect(schemaRes.error).toBeUndefined();
      expect(getSpy).toHaveBeenCalledTimes(1);

      const winRes = await exchange({ op: "table.queryWindow", query: { fields: ["fld_1"], limit: 20 } });
      expect(winRes.error).toBeUndefined();
      expect(postSpy).toHaveBeenCalledTimes(1);

      const mutRes = await exchange({ op: "table.mutateRows", payload: { updates: [{ rowID: "r1", cells: {} }] } });
      expect(mutRes.error).toBeUndefined();
      expect(patchSpy).toHaveBeenCalledTimes(1);

      const openRes = await exchange({ op: "table.openRecord", rowID: "row_1" });
      expect(openRes.error).toBeUndefined();
      expect(openRecordSpy).toHaveBeenCalledWith("row_1", "node_table_a");
    } finally {
      cleanup();
    }
  });

  it("denies table.mutateRows inside dashboard.widget with 403 forbidden_table_write and 0 HTTP calls, while permitting ui.setHeight", async () => {
    const postSpy = vi.spyOn(client, "POST");
    const patchSpy = vi.spyOn(client, "PATCH");
    const heightSpy = vi.fn();

    const { exchange, cleanup } = mountPluginSession({
      zone: "inline",
      context: {
        slot: "dashboard.widget",
        dashboardID: "node_dash_1",
        widgetID: "w1",
        tableID: "node_table_a",
        isAdmin: true,
        canWrite: false,
      },
      options: {
        allowedTableIDs: ["node_table_a"],
        allowTableWrite: false,
        onHeightChange: heightSpy,
      },
    });

    try {
      const readyReply = await exchange({ op: "ready" });
      const caps = (readyReply.value as { capabilities?: string[] }).capabilities ?? [];
      expect(caps).toContain("table.read");
      expect(caps).toContain("ui.setHeight");
      expect(caps).not.toContain("table.write");

      const mutRes = await exchange({
        op: "table.mutateRows",
        tableID: "node_table_a",
        payload: { op: "insert", rows: [{ fld_1: "pwned" }] },
      });
      expect(mutRes.status).toBe(403);
      expect(mutRes.code).toBe("forbidden_table_write");
      expect(postSpy).toHaveBeenCalledTimes(0);
      expect(patchSpy).toHaveBeenCalledTimes(0);

      const heightRes = await exchange({ op: "ui.setHeight", height: 320 });
      expect(heightRes.error).toBeUndefined();
      expect(heightSpy).toHaveBeenCalledWith(320);
    } finally {
      cleanup();
    }
  });

  it("grants read-only table.read with X-Morning-View-Scope write=0 for non-admin in record.detail while denying table.mutateRows with 403 forbidden_table_write", async () => {
    const getSpy = vi.spyOn(client, "GET").mockResolvedValue({
      data: { code: "ok", data: { id: "node_table_a" } },
      response: new Response(null, { status: 200 }),
    } as never);
    const postSpy = vi.spyOn(client, "POST");
    const patchSpy = vi.spyOn(client, "PATCH");
    const heightSpy = vi.fn();

    const { exchange, cleanup } = mountPluginSession({
      zone: "inline",
      context: {
        slot: "record.detail",
        tableID: "node_table_a",
        rowID: "row_1",
        isAdmin: false,
      },
      options: {
        allowedTableIDs: ["node_table_a"],
        allowTableWrite: true,
        onHeightChange: heightSpy,
      },
    });

    try {
      const readyReply = await exchange({ op: "ready" });
      const caps = (readyReply.value as { capabilities?: string[] }).capabilities ?? [];
      expect(caps).toContain("table.read");
      expect(caps).not.toContain("table.write");
      expect(caps).toContain("ui.setHeight");

      const schemaRes = await exchange({ op: "table.getSchema", tableID: "node_table_a" });
      expect(schemaRes.error).toBeUndefined();
      expect(getSpy).toHaveBeenCalledWith(
        "/api/v1/workspace/tables/{id}",
        expect.objectContaining({
          params: { path: { id: "node_table_a" } },
          headers: {
            "X-Morning-View": "plugin:acme-db",
            "X-Morning-View-Scope": "table=node_table_a;write=0",
          },
        }),
      );

      const mutRes = await exchange({
        op: "table.mutateRows",
        tableID: "node_table_a",
        payload: { op: "insert", rows: [{ fld_1: "denied" }] },
      });
      expect(mutRes.status).toBe(403);
      expect(mutRes.code).toBe("forbidden_table_write");
      expect(postSpy).toHaveBeenCalledTimes(0);
      expect(patchSpy).toHaveBeenCalledTimes(0);

      const heightRes = await exchange({ op: "ui.setHeight", height: 240 });
      expect(heightRes.error).toBeUndefined();
      expect(heightSpy).toHaveBeenCalledWith(240);
    } finally {
      cleanup();
    }
  });

  it("C1 regression: rejects malformed non-string or blank tableID selectors with 403 forbidden_table_scope and 0 HTTP calls", async () => {
    const getSpy = vi.spyOn(client, "GET");
    const postSpy = vi.spyOn(client, "POST");
    const patchSpy = vi.spyOn(client, "PATCH");
    const openRecordSpy = vi.fn();

    const { exchange, cleanup } = mountPluginSession({
      zone: "main",
      context: {
        slot: "table.view",
        tableID: "node_table_a",
        viewID: "view_1",
        isAdmin: true,
        canWrite: true,
      },
      options: {
        allowedTableIDs: ["node_table_a"],
        allowTableWrite: true,
        onOpenRecord: openRecordSpy,
      },
    });

    try {
      await exchange({ op: "ready" });
      const malformedSelectors: unknown[] = [null, "", "   ", 123, true, {}, ["node_table_a"]];
      for (const bad of malformedSelectors) {
        const res = await exchange({ op: "table.getSchema", tableID: bad });
        expect(res.status, `tableID=${JSON.stringify(bad)}`).toBe(403);
        expect(res.code, `tableID=${JSON.stringify(bad)}`).toBe("forbidden_table_scope");
      }
      expect(getSpy).toHaveBeenCalledTimes(0);
      expect(postSpy).toHaveBeenCalledTimes(0);
      expect(patchSpy).toHaveBeenCalledTimes(0);
      expect(openRecordSpy).toHaveBeenCalledTimes(0);
    } finally {
      cleanup();
    }
  });

  it("Phase 2: forwards joins/expand with X-Morning-View-Scope to server policy engine and excludes ui.setRoute/ui.setSubnavOpen from database slots", async () => {
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue({
      data: { code: "ok", data: { items: [] } },
      response: new Response(null, { status: 200 }),
    } as never);
    const navigateSpy = vi.fn();

    const { exchange, cleanup } = mountPluginSession({
      zone: "main",
      context: {
        slot: "table.view",
        tableID: "node_table_a",
        viewID: "view_1",
        isAdmin: true,
        canWrite: true,
      },
      options: {
        allowedTableIDs: ["node_table_a"],
        allowTableWrite: true,
      },
      navigate: navigateSpy,
    });

    try {
      const readyReply = await exchange({ op: "ready" });
      const caps = (readyReply.value as { capabilities?: string[] }).capabilities ?? [];
      expect(caps).toContain("table.read");
      expect(caps).toContain("table.write");
      expect(caps).not.toContain("ui.setRoute");
      expect(caps).not.toContain("ui.setSubnavOpen");

      const backlinkRes = await exchange({
        op: "table.queryStats",
        query: {
          aggregate: [{ name: "cnt", op: "count" }],
          joins: [{ alias: "linked", viaField: "Owner", direction: "backlink", fromTable: "node_table_b" }],
          groupBy: ["linked.Dept"],
        },
      });
      expect(backlinkRes.error).toBeUndefined();

      const forwardJoinRes = await exchange({
        op: "table.queryWindow",
        query: {
          fields: ["cust.Name"],
          joins: [{ alias: "cust", viaField: "Customer" }],
        },
      });
      expect(forwardJoinRes.error).toBeUndefined();

      const expandRes = await exchange({
        op: "table.queryWindow",
        query: {
          fields: ["fld_1"],
          expand: ["Owner"],
        },
      });
      expect(expandRes.error).toBeUndefined();

      expect(postSpy).toHaveBeenCalledTimes(3);
      for (const call of postSpy.mock.calls) {
        expect(call[1]).toEqual(
          expect.objectContaining({
            headers: {
              "X-Morning-View": "plugin:acme-db",
              "X-Morning-View-Scope": "table=node_table_a;write=1",
            },
          }),
        );
      }

      const routeRes = await exchange({ op: "ui.setRoute", route: { view: "other" } });
      expect(routeRes.error).toBeTruthy();
      expect(navigateSpy).toHaveBeenCalledTimes(0);

      const subnavRes = await exchange({ op: "ui.setSubnavOpen", open: true });
      expect(subnavRes.error).toBeTruthy();
    } finally {
      cleanup();
    }
  });

  it("implies library.read from library.write on normal page sessions and preserves omitted vs explicit allowTableWrite=false", async () => {
    const getSpy = vi.spyOn(client, "GET").mockResolvedValue({
      data: { code: "ok", data: { id: "node_table_x", name: "Tasks", fields: [] } },
      response: new Response(null, { status: 200 }),
    } as never);
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue({
      data: { code: "ok", data: { inserted: 1 } },
      response: new Response(null, { status: 200 }),
    } as never);

    const writable = mountPluginSession({
      zone: "main",
      context: {
        slot: "page",
        isAdmin: true,
        canWrite: true,
        pluginPermissions: ["library.write"],
      },
      options: {},
    });
    try {
      const readyReply = await writable.exchange({ op: "ready" });
      const caps = (readyReply.value as { capabilities?: string[] }).capabilities ?? [];
      expect(caps).toContain("table.read");
      expect(caps).toContain("table.write");

      const schemaRes = await writable.exchange({ op: "table.getSchema", tableID: "node_table_x" });
      expect(schemaRes.error).toBeUndefined();
      expect(getSpy).toHaveBeenCalledTimes(1);

      const mutateRes = await writable.exchange({
        op: "table.mutateRows",
        tableID: "node_table_x",
        payload: { op: "insert", rows: [{ title: "ok" }] },
      });
      expect(mutateRes.error).toBeUndefined();
      expect(postSpy).toHaveBeenCalledTimes(1);
    } finally {
      writable.cleanup();
    }

    const readOnly = mountPluginSession({
      zone: "main",
      context: {
        slot: "page",
        isAdmin: true,
        canWrite: true,
        pluginPermissions: ["library.write"],
      },
      options: {
        allowTableWrite: false,
      },
    });
    try {
      const readyReply = await readOnly.exchange({ op: "ready" });
      const caps = (readyReply.value as { capabilities?: string[] }).capabilities ?? [];
      expect(caps).toContain("table.read");
      expect(caps).not.toContain("table.write");

      const schemaRes = await readOnly.exchange({ op: "table.getSchema", tableID: "node_table_x" });
      expect(schemaRes.error).toBeUndefined();
      expect(getSpy).toHaveBeenCalledTimes(2);

      const mutateRes = await readOnly.exchange({
        op: "table.mutateRows",
        tableID: "node_table_x",
        payload: { op: "insert", rows: [{ title: "denied" }] },
      });
      expect(mutateRes.status).toBe(403);
      expect(mutateRes.code).toBe("forbidden_table_write");
      expect(postSpy).toHaveBeenCalledTimes(1);
    } finally {
      readOnly.cleanup();
    }
  });
});
